/*************************************************************************
 * Copyright 2025 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IBM/sarama"
	"github.com/gravwell/gravwell/v4/ingest"
	"github.com/gravwell/gravwell/v4/ingest/entry"
	"github.com/gravwell/gravwell/v4/ingest/log"
	"github.com/gravwell/gravwell/v4/ingest/processors"
	"github.com/gravwell/gravwell/v4/ingest/processors/tags"
)

const (
	ipv4Len          = 4
	ipv6Len          = 16
	currKafkaVersion = `2.1.1`
	minTLSVersion    = tls.VersionTLS12

	defaultRetryMin    = 5 * time.Second  // delay before the first retry of a failed consumer
	defaultRetryMax    = time.Minute      // retry delay ceiling
	repeatErrorLogFreq = 10 * time.Minute // how often to repeat an unchanged consumer error
	defaultCloseWait   = 10 * time.Second // how long a closing consumer may take to commit offsets and leave its group
)

type closer interface {
	Close() error
}

type closers struct {
	mtx sync.Mutex
	wg  sync.WaitGroup
	set []closer
}

func newClosers() *closers {
	return &closers{}
}

func (c *closers) add(v closer) (wg *sync.WaitGroup) {
	if v == nil {
		return nil
	}
	c.mtx.Lock()
	c.set = append(c.set, v)
	wg = &c.wg
	c.mtx.Unlock()
	return
}

func (c *closers) Close() (err error) {
	c.mtx.Lock()
	for _, v := range c.set {
		err = appendError(err, v.Close())
	}
	c.wg.Wait()
	c.set = nil
	c.mtx.Unlock()
	return
}

func appendError(base, next error) error {
	if next == nil {
		return base
	} else if base == nil {
		return next
	}
	return fmt.Errorf("%v %v", base, next)
}

type kafkaConsumer struct {
	kafkaConsumerConfig
	mtx       sync.Mutex
	started   bool
	ctx       context.Context
	cf        context.CancelFunc
	count     uint
	size      uint
	memberId  string
	src       net.IP
	retryMin  time.Duration
	retryMax  time.Duration
	closeWait time.Duration
	joined    atomic.Bool // set by Setup when a group session starts, cleared before each Consume

	// claimMtx is read locked by every running ConsumeClaim. Taking the write lock after ctx is cancelled
	// waits for the running claims, and any claim that starts later sees the cancelled ctx and exits.
	claimMtx sync.RWMutex
}

type kafkaConsumerConfig struct {
	consumerCfg
	name       string // name of the consumer as defined in the config
	defaultTag entry.EntryTag
	igst       *ingest.IngestMuxer
	lg         *log.Logger
	pproc      *processors.ProcessorSet
	tgr        *tags.Tagger
}

func newKafkaConsumer(cfg kafkaConsumerConfig) (kc *kafkaConsumer, err error) {
	if cfg.igst == nil {
		err = errors.New("nil ingest connection")
	} else if cfg.lg == nil {
		err = errors.New("nil logger")
	} else {
		kc = &kafkaConsumer{
			kafkaConsumerConfig: cfg,
			retryMin:            defaultRetryMin,
			retryMax:            defaultRetryMax,
			closeWait:           defaultCloseWait,
		}
		kc.ctx, kc.cf = context.WithCancel(context.Background())
	}
	return
}

func (kc *kafkaConsumer) Start(wg *sync.WaitGroup) (err error) {
	kc.mtx.Lock()
	defer kc.mtx.Unlock()
	if kc.started {
		err = errors.New("already started")
	} else if kc.ctx == nil || kc.cf == nil {
		err = errors.New("closer context is nil, already closed")
	} else {
		cfg := sarama.NewConfig()
		if cfg.Version, err = sarama.ParseKafkaVersion(currKafkaVersion); err != nil {
			return
		}
		cfg.Consumer.Group.Rebalance.GroupStrategies = kc.strats
		cfg.Consumer.Offsets.Initial = sarama.OffsetOldest
		if kc.fetchDefault > 0 {
			cfg.Consumer.Fetch.Default = kc.fetchDefault
		}
		if kc.fetchMax > 0 {
			cfg.Consumer.Fetch.Max = kc.fetchMax
		}
		// surface partition errors, such as messages skipped for exceeding Fetch-Max
		cfg.Consumer.Return.Errors = true

		if kc.useTLS {
			cfg.Net.TLS.Enable = true
			cfg.Net.TLS.Config = &tls.Config{
				MinVersion: minTLSVersion,
			}
			if kc.skipVerify {
				cfg.Net.TLS.Config.InsecureSkipVerify = true
			}
		}
		if err = kc.auth.SetAuth(cfg); err != nil {
			return
		}

		var clnt sarama.ConsumerGroup
		if clnt, err = sarama.NewConsumerGroup(kc.leader, kc.group, cfg); err != nil {
			return
		}
		wg.Add(1)
		kc.started = true
		go kc.routine(clnt, wg)
		go kc.logErrors(clnt.Errors())
	}
	return
}

// close the connection
func (kc *kafkaConsumer) Close() (err error) {
	if kc == nil {
		err = errors.New("nil consumer")
	} else {
		kc.mtx.Lock()
		if kc.cf == nil {
			err = errors.New("nil closer conn, routine closed")
		} else {
			kc.cf()
			kc.cf = nil
		}
		kc.mtx.Unlock()
	}
	return
}

// routine runs the consumer until it is closed. Sarama does not check our context while it talks to brokers,
// so with unreachable brokers both Consume and Close can block for minutes. Once we are closed we give them
// closeWait to finish, then abandon them so that the rest of the ingester can shut down cleanly.
//
// Claims are never abandoned. They write to the preprocessors, which are closed after we return, and giving up on
// a write that is waiting on an indexer means its offsets are not committed and Kafka delivers it again.
func (kc *kafkaConsumer) routine(client sarama.ConsumerGroup, wg *sync.WaitGroup) {
	defer wg.Done()
	done := make(chan struct{})
	go func() {
		defer close(done)
		kc.consume(client)
		if err := client.Close(); err != nil {
			kc.lg.Warn("failed to close consumer group", log.KV("consumer", kc.name), log.KVErr(err))
		}
	}()

	select {
	case <-done:
		return
	case <-kc.ctx.Done():
	}
	// let in-flight writes finish before starting the clock, so they do not eat into the time to commit offsets
	kc.claimMtx.Lock()
	kc.claimMtx.Unlock() // nothing to protect, we only need to wait for the claims
	select {
	case <-done:
	case <-time.After(kc.closeWait):
		kc.lg.Warn("consumer did not stop in time, abandoning it",
			log.KV("consumer", kc.name),
			log.KV("topic", kc.topic),
			log.KV("group", kc.group),
			log.KV("waited", kc.closeWait))
	}
}

// consume reads from the topic until the consumer is closed. Consume fails if the topic does not exist, the
// brokers are unavailable, or a rebalance fails; all of those can resolve later, so errors are retried with a backoff.
func (kc *kafkaConsumer) consume(client sarama.ConsumerGroup) {
	var lastErr string
	var lastLog time.Time
	delay := kc.retryMin
	for i := 1; ; i++ {
		if lastErr == `` {
			kc.lg.Info("consumer start", log.KV("consumer", kc.name), log.KV("attempt", i))
		}
		kc.joined.Store(false)
		err := client.Consume(kc.ctx, []string{kc.topic}, kc)
		if kc.ctx.Err() != nil {
			return
		} else if err == nil {
			// session ended normally, usually a rebalance, go right back to consuming
			delay = kc.retryMin
			lastErr = ``
			continue
		} else if errors.Is(err, sarama.ErrClosedConsumerGroup) {
			kc.lg.Error("consumer group closed", log.KV("consumer", kc.name), log.KVErr(err))
			return
		}

		if kc.joined.Load() {
			// we had a working session before failing, treat this as a new problem
			// do not use elapsed time for this, unreachable brokers can take minutes to time out
			delay = kc.retryMin
			lastErr = ``
		}
		// a topic may be missing for days, so do not log every identical failure
		if msg := err.Error(); msg != lastErr || time.Since(lastLog) >= repeatErrorLogFreq {
			kc.lg.Error("consumer error, will keep retrying",
				log.KV("consumer", kc.name),
				log.KV("topic", kc.topic),
				log.KV("group", kc.group),
				log.KV("attempt", i),
				log.KVErr(err))
			lastErr = msg
			lastLog = time.Now()
		}
		select {
		case <-time.After(delay):
		case <-kc.ctx.Done():
			return
		}
		delay = min(delay*2, kc.retryMax)
	}
}

// logErrors drains the consumer group error channel until it closes or the consumer is closed
func (kc *kafkaConsumer) logErrors(errs <-chan error) {
	for {
		select {
		case err, ok := <-errs:
			if !ok {
				return
			}
			kc.lg.Error("consumer error", log.KV("consumer", kc.name), log.KVErr(err))
		case <-kc.ctx.Done():
			return
		}
	}
}

// Setup can handle setup and gets a chance to fire up internal state prior to starting
func (kc *kafkaConsumer) Setup(cgs sarama.ConsumerGroupSession) (err error) {
	kc.joined.Store(true)
	kc.lg.Info("Kafka consumer starting", log.KV("consumer", cgs.MemberID()))
	//update our member id and reset the count
	//also get a local handle on the ingest muxer and wait for a hot connection
	kc.mtx.Lock()
	kc.memberId = cgs.MemberID()
	kc.count = 0
	kc.size = 0
	igst := kc.igst
	kc.mtx.Unlock()
	kc.lg.Info("Kafka consumer waiting for hot ingester", log.KV("consumer", cgs.MemberID()))
	if err = igst.WaitForHotContext(kc.ctx, 0); err == nil {
		if ip, err := igst.SourceIP(); err == nil {
			kc.src = ip
		} else {
			kc.src = nil
		}
		kc.lg.Info("kafka consumer getting source", log.KV("consumer", cgs.MemberID()), log.KV("source", kc.src))
	}
	return
}

// Cleanup executes at the end of a session, this a chance to clean up and sync our ingester
func (kc *kafkaConsumer) Cleanup(cgs sarama.ConsumerGroupSession) (err error) {
	mid := cgs.MemberID()
	kc.lg.Info("kafka consumer cleaning up", log.KV("consumer", mid))
	//get a local handle on the ingest muxer
	kc.mtx.Lock()
	igst := kc.igst
	kc.mtx.Unlock()

	if igst != nil {
		igst.Info("kafka consumer stats",
			log.KV("consumer", kc.name),
			log.KV("group", kc.group),
			log.KV("member", kc.memberId),
			log.KV("count", kc.count),
			log.KV("size", kc.size))
		if err = igst.SyncContext(kc.ctx, 0); err != nil {
			kc.lg.Info("consumer cleanup sync failed", log.KV("consumer", kc.name), log.KVErr(err))
			//failing to sync should not return an error
			// the sarama library treats an error coming off of Cleanup as fatal and won't restart the worker
			// as a result any network bump that coincides with Kafka telling us to GTFO will cause an error here
			// which we don't want.  Older versions of kafka (2.X line) seem to boot clients when new clients in the same
			// consumer group connect as some sort of rebalance strategy or something.  So we need to basically always complete
			// cleanup with no error or the consumer won't reconnect
			err = nil
		} else {
			kc.lg.Info("Consumer cleanup complete", log.KV("consumer", kc.name))
		}
	}
	return
}

// ConsumeClaim actually eats entries from the session and writes them into our ingester
func (kc *kafkaConsumer) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) (err error) {
	//README the ConsumeClaim function is running in a go routine
	//it is entirely possible for multiple of these routines to be running at a time

	kc.claimMtx.RLock()
	defer kc.claimMtx.RUnlock()

	if claim.Topic() != kc.topic {
		return errors.New("Claim routine got the wrong topic")
	}

	tckr := time.NewTicker(time.Second)
	defer tckr.Stop()
	rch := claim.Messages()

	var currTS int64
	batch := make([]*sarama.ConsumerMessage, 0, kc.batchSize)

	kc.lg.Info("consumer started", log.KV("consumer", kc.name), log.KV("group", kc.group))
	var reason string
loop:
	for {
		// check this first, select picks at random and there may be many messages ready
		if kc.ctx.Err() != nil {
			reason = `consumer closed`
			break loop
		}
		select {
		case <-kc.ctx.Done():
			// sarama may be slow to close the claim if the brokers are unreachable, do not wait for it
			// anything still in the batch is not committed, so it will be delivered again
			continue
		case msg, ok := <-rch:
			if !ok {
				reason = `consumer group claim closed`
				break loop
			} else if msg == nil {
				continue
			}
			ts := msg.Timestamp.Unix()
			if currTS != ts && len(batch) > 0 {
				//flush the existing batch
				if err = kc.flush(session, batch); err != nil {
					kc.lg.Error("failed to write entries", log.KV("consumer", kc.name), log.KV("count", len(batch)), log.KVErr(err))
					reason = `consumer write failed on timestamp transition`
					break loop
				}
				batch = batch[0:0]
			}
			batch = append(batch, msg)
			currTS = ts
			//check if we hit capacity
			if len(batch) == cap(batch) {
				//flush the existing batch
				if err = kc.flush(session, batch); err != nil {
					kc.lg.Error("failed to write entries", log.KV("consumer", kc.name), log.KV("count", len(batch)), log.KVErr(err))
					reason = `consumer write failed on max-capacity write`
					break loop
				}
				currTS = 0
				batch = batch[0:0]
			}
		case <-tckr.C:
			if len(batch) > 0 {
				//flush the existing batch
				if err = kc.flush(session, batch); err != nil {
					kc.lg.Error("failed to write entries", log.KV("consumer", kc.name), log.KV("count", len(batch)), log.KVErr(err))
					reason = `consumer write failed on ticker`
					break loop
				}
				currTS = 0
				batch = batch[0:0]
			}
		}
	}
	//add the reason for exiting and an error if there is one, typically its just context cancelled but... maybe its something else
	if err != nil {
		kc.lg.Info("consumer exited with error",
			log.KV("consumer", kc.name),
			log.KV("group", kc.group),
			log.KV("exit-reason", reason),
			log.KVErr(err),
		)
	} else {
		kc.lg.Info("consumer exited",
			log.KV("consumer", kc.name),
			log.KV("group", kc.group),
			log.KV("exit-reason", reason),
		)
	}
	return
}

func (kc *kafkaConsumer) resolveTag(tn string) (tag entry.EntryTag, ok bool, err error) {
	if tag, err = kc.tgr.Negotiate(tn); err != nil {
		return
	}
	//don't have it, so check if its ok
	ok = kc.tgr.Allowed(tag)
	return
}

func (kc *kafkaConsumer) flush(session sarama.ConsumerGroupSession, msgs []*sarama.ConsumerMessage) (err error) {
	var sz uint
	var cnt uint
	for _, m := range msgs {
		// optionally override the timestamp, if no window is set, this does nothing
		ts := kc.timeWindow.Override(m.Timestamp)
		ent := &entry.Entry{
			TS:   entry.FromStandard(ts),
			Data: m.Value,
		}
		if kc.ignoreTS {
			ent.TS = entry.Now()
		} else if kc.extractTS && kc.tg != nil {
			var hts time.Time
			var ok bool
			// no need to do any override with the window, that is already all plugged into the time grinder
			if hts, ok, err = kc.tg.Extract(ent.Data); err != nil {
				kc.lg.Warn("catastrophic timegrinder error", log.KVErr(err))
			} else if ok {
				ent.TS = entry.FromStandard(hts)
			}
			// if not ok, we'll just use the timestamp
		}
		if ent.Tag, ent.SRC, err = kc.resolveSourceAndTag(m); err != nil {
			return
		}
		if err = kc.pproc.ProcessContext(ent, kc.ctx); err != nil {
			return
		}
		sz += uint(ent.Size())
		cnt++
	}
	if kc.sync {
		if err = kc.igst.SyncContext(kc.ctx, 0); err != nil {
			return
		}
	}
	//commit the messages
	for i := range msgs {
		session.MarkMessage(msgs[i], ``)
	}
	kc.count += cnt
	kc.size += sz
	return
}

func (kc *kafkaConsumer) resolveSourceAndTag(m *sarama.ConsumerMessage) (tag entry.EntryTag, ip net.IP, err error) {
	//short circuit out
	if m == nil {
		ip = kc.src
		tag = kc.defaultTag
		return
	}
	var tagHit bool

	for _, rh := range m.Headers {
		if string(rh.Key) == kc.srcKey {
			ip = kc.extractSrc(rh.Value)
		} else if string(rh.Key) == kc.tagKey {
			if tag, tagHit, err = kc.resolveTag(string(rh.Value)); err != nil {
				return
			}
		}
	}
	//if if we still missed, just use the src
	if ip == nil {
		ip = kc.src
	}
	if !tagHit {
		tag = kc.defaultTag
	}
	return
}

func (kc *kafkaConsumer) extractSrc(v []byte) (ip net.IP) {
	if kc.srcBin && (len(v) == ipv4Len || len(v) == ipv6Len) {
		ip = net.IP(v)
	} else {
		ip = net.ParseIP(string(v))
	}
	return
}
