/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package ingest

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/gravwell/gravwell/v4/ingest/entry"
	"github.com/klauspost/compress/snappy"
)

const (
	ACK_SIZE int = 12 //ackmagic + entrySendID
	//READ_ENTRY_HEADER_SIZE should be 46 bytes
	//34 + 4 + 4 + 8 (magic, data len, entry ID)
	READ_ENTRY_HEADER_SIZE int = entry.ENTRY_HEADER_SIZE + 12
	MAX_ENTRY_SIZE         int = int(entry.MaxDataSize)
	//TODO: We should make this configurable by configuration
	WRITE_BUFFER_SIZE           int           = 1024 * 1024
	MAX_WRITE_ERROR             int           = 4
	BUFFERED_ACK_READER_SIZE    int           = ACK_SIZE * MAX_UNCONFIRMED_COUNT
	CLOSING_SERVICE_ACK_TIMEOUT time.Duration = 3 * time.Second

	MAX_UNCONFIRMED_COUNT int = 1024 * 4

	MINIMUM_TAG_RENEGOTIATE_VERSION uint16 = 0x2 // minimum server version to renegotiate tags
	MINIMUM_ID_VERSION              uint16 = 0x3 // minimum server version to send ID info
	MINIMUM_INGEST_OK_VERSION       uint16 = 0x4 // minimum server version to ask
	MINIMUM_DYN_CONFIG_VERSION      uint16 = 0x5 // minimum server version to send dynamic config block
	MINIMUM_INGEST_STATE_VERSION    uint16 = 0x6 // minimum server version to send detailed ingester state messages
	MINIMUM_INGEST_EV_VERSION       uint16 = 0x8 // minimum server version to send enumerated values attached to entries
	MINIMUM_DITTO_VERSION           uint16 = 0x9 // minimum server version to send ditto blocks

	maxThrottleDur time.Duration = 5 * time.Second

	// defaultFlushTimeout is the per-block write deadline fullSpeed.Write/
	// throttleConn.Write reset before every defaultWriteBlockSize chunk (see
	// throttle.go), not a deadline over an entire flush/entry.
	defaultFlushTimeout time.Duration = 30 * time.Second
)

const (
	// commandResponseTimeout bounds how long readCommandsUntil will wait for
	// the indexer to answer a command.  The indexer keepalive (PONG_MAGIC)
	// arrives every second which is faster than the per read deadline, so
	// without an overall budget a wedged but alive indexer can keep a client
	// spinning forever.  The clock resets on any substantive response
	// (entry confirmations and throttle requests), only keepalives count
	// against it.
	commandResponseTimeout time.Duration = 10 * time.Second
)

const (
	//ingester commands
	INVALID_MAGIC                IngestCommand = 0x00000000
	NEW_ENTRY_MAGIC              IngestCommand = 0xC7C95ACB
	DITTO_BLOCK_MAGIC            IngestCommand = 0xDDCCBBAA
	FORCE_ACK_MAGIC              IngestCommand = 0x1ADF7350
	CONFIRM_ENTRY_MAGIC          IngestCommand = 0xF6E0307E
	THROTTLE_MAGIC               IngestCommand = 0xBDEACC1E
	PING_MAGIC                   IngestCommand = 0x88770001
	PONG_MAGIC                   IngestCommand = 0x88770008
	TAG_MAGIC                    IngestCommand = 0x18675300
	CONFIRM_TAG_MAGIC            IngestCommand = 0x18675301
	ERROR_TAG_MAGIC              IngestCommand = 0x18675302
	ID_MAGIC                     IngestCommand = 0x22793400
	CONFIRM_ID_MAGIC             IngestCommand = 0x22793401
	API_VER_MAGIC                IngestCommand = 0x22334400
	CONFIRM_API_VER_MAGIC        IngestCommand = 0x22334401
	INGEST_OK_MAGIC              IngestCommand = 0x33445500
	CONFIRM_INGEST_OK_MAGIC      IngestCommand = 0x33445501
	INGESTER_STATE_MAGIC         IngestCommand = 0x44556600
	CONFIRM_INGESTER_STATE_MAGIC IngestCommand = 0x44556601
	CONFIRM_DITTO_BLOCK_MAGIC    IngestCommand = 0x55667788
)

var (
	ErrInvalidDuration = errors.New("invalid duration")
)

type IngestCommand uint32
type entrySendID uint64

type flusher interface {
	Flush() error
	Close() error
}

type EntryWriter struct {
	conn           conn
	flshr          flusher
	bIO            *bufio.Writer
	bAckReader     *bufio.Reader
	mtx            *sync.Mutex
	ecb            entryConfBuffer
	hot            bool
	buff           []byte
	id             entrySendID
	ackTimeout     time.Duration
	flushTimeout   time.Duration
	writeBlockSize int
	serverVersion  uint16
	ctx            context.Context
}

func NewEntryWriter(conn net.Conn) (*EntryWriter, error) {
	//NewEntryWriterEx allows for passing in a good context
	return newEntryWriterCtx(conn, context.Background())
}

func newEntryWriterCtx(conn net.Conn, ctx context.Context) (*EntryWriter, error) {
	if err := setReadBuffer(conn, ACK_WRITER_BUFFER_SIZE); err != nil {
		return nil, err
	}

	ewc := EntryReaderWriterConfig{
		Conn:                  conn,
		OutstandingEntryCount: MAX_UNCONFIRMED_COUNT,
		BufferSize:            WRITE_BUFFER_SIZE,
		Timeout:               CLOSING_SERVICE_ACK_TIMEOUT,
		CTX:                   ctx,
	}
	if err := ewc.validate(); err != nil {
		return nil, err
	}
	return NewEntryWriterEx(ewc)
}

type EntryReaderWriterConfig struct {
	Conn                  net.Conn
	OutstandingEntryCount int
	BufferSize            int
	Timeout               time.Duration
	TagMan                TagManager
	CTX                   context.Context
	// FlushTimeout/WriteBlockSize are writer-only, meaning that
	// NewEntryReaderEx will ignore them. They configure EntryWriter's
	// own flush() deadline and, further down, fullSpeed's per-block
	// write deadline (see throttle.go). EntryWriter also holds onto them
	// (see flushTimeout/writeBlockSize fields) so a later switch to a
	// rate-limited throttleConn -- ex: muxer.go's mid-stream newThrottleConn
	// call once a THROTTLE command arrives -- carries the same configured
	// values forward instead of silently reverting to package defaults.
	// If left zeroed out, validate() will populate them with the same
	// defaults production has always used before these were made
	// configurable. Mainly so tests can shrink them without waiting out
	// the real values.
	FlushTimeout   time.Duration
	WriteBlockSize int
}

func NewEntryWriterEx(cfg EntryReaderWriterConfig) (*EntryWriter, error) {
	ecb, err := newEntryConfirmationBuffer(cfg.OutstandingEntryCount)
	if err != nil {
		return nil, err
	}
	utc := newUnthrottledConn(cfg.Conn, cfg.FlushTimeout, cfg.WriteBlockSize)
	if cfg.CTX == nil {
		cfg.CTX = context.Background()
	}

	return &EntryWriter{
		conn:       utc,
		bIO:        bufio.NewWriterSize(utc, cfg.BufferSize),
		bAckReader: bufio.NewReaderSize(utc, cfg.OutstandingEntryCount*ACK_SIZE),
		mtx:        &sync.Mutex{},
		ecb:        ecb,
		hot:        true,
		buff:       make([]byte, READ_ENTRY_HEADER_SIZE),
		id:         1,
		ackTimeout: cfg.Timeout,
		ctx:        cfg.CTX,
		// take the normalized values back off the conn rather than the raw
		// config. NewEntryWriterEx is exported and does NOT run validate().
		// cfg may still hold zero values that newUnthrottledConn just defaulted.
		flushTimeout:   utc.writeTimeout,
		writeBlockSize: utc.blockSize,
	}, nil
}

func (ew *EntryWriter) OverrideAckTimeout(t time.Duration) error {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if t <= 0 {
		return ErrInvalidDuration
	}
	ew.ackTimeout = t

	return nil
}

// OverrideFlushTimeout lets a caller (namely tests) shrink the deadline
// EntryWriter.flush() sets before flushing, instead of constructing a whole
// new EntryWriter just to change it.
func (ew *EntryWriter) OverrideFlushTimeout(ft time.Duration) error {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if ft <= 0 {
		return ErrInvalidDuration
	}
	ew.flushTimeout = ft

	// ew.flushTimeout alone only governs flush()'s own deadline.
	// The conn's Write() loop resets the deadline from its own copy
	// before every block, so that copy has to be updated too or the
	// override is a no-op.
	ew.conn.SetFlushTimeout(ft)

	return nil
}

// clampFlushTimeout temporarily lowers the per-block write deadline to dur and
// returns a func that restores the previous value. Callers working against a
// bounded budget need this. flush() and the conn's own Write loop re-arm the
// deadline from flushTimeout before every block, which otherwise blows straight
// through any shorter budget the caller was given. The caller MUST hold the lock.
func (ew *EntryWriter) clampFlushTimeout(dur time.Duration) func() {
	prev := ew.flushTimeout
	if dur <= 0 || (prev > 0 && prev <= dur) {
		// There's nothing to clamp.
		return func() {}
	}

	ew.flushTimeout = dur
	ew.conn.SetFlushTimeout(dur)

	return func() {
		ew.flushTimeout = prev
		ew.conn.SetFlushTimeout(prev)
	}
}

// wrapConn passes in a function that can wrap a reader/writer
// when called we reset the write buffer, caller should make sure there isn't anything buffered
func (ew *EntryWriter) setConn(c conn) {
	ew.mtx.Lock()
	ew.conn = c
	ew.bIO.Reset(c)
	// A conn built elsewhere does not know about an override.
	// Tell it before anything can be written through it.
	c.SetFlushTimeout(ew.flushTimeout)
	ew.mtx.Unlock()
}

func (ew *EntryWriter) Close() (err error) {
	return ew.closeTimeout(closeTimeout)
}

func (ew *EntryWriter) closeTimeout(to time.Duration) (err error) {
	if to <= 0 {
		to = closeTimeout
	}
	ew.mtx.Lock()
	defer ew.mtx.Unlock()
	//try to set a deadline on the connection, we are exiting so everything BETTER wrap up within our closeTimeout
	deadline := time.Now().Add(to)
	ew.conn.SetDeadline(deadline)
	defer ew.conn.SetDeadline(nilTime)

	// A connection deadline alone is not enough. Every flush below re-arms the
	// write deadline from flushTimeout (30s by default), which is longer than
	// the close budget and lets a stalled peer hold shutdown open for a full
	// flushTimeout instead of honoring `to`.
	defer ew.clampFlushTimeout(to)()

	ctx, cf := context.WithTimeout(ew.ctx, to)
	defer cf()
	if err = ew.forceAckNoLock(ctx); err == nil {
		if err = ew.conn.SetReadTimeout(ew.ackTimeout); err != nil {
			err = ew.conn.Close()
			ew.hot = false
			return
		}
		//read acks is a liberal implementation which will pull any available
		//acks from the read buffer. We don't care if we get an error here
		//because this is largely used when trying to refire a connection
		err = ew.readAcks(true, ctx)
	}

	ew.hot = false

	// forceAckNoLock above flushes at least once (throwAckSync), and
	// flush()/the conn's own Write() always clear the write deadline on their
	// way out, success or not. That erases the deadline set at the top of this
	// function, so reinstate it before the close path.
	//
	// This is belt and suspenders for a caller-supplied net.Conn whose Close()
	// writes straight to the wire, bypassing our per-block Write loop. Neither
	// conn we build ourselves needs it: snappy's Close() is just Flush() with
	// no trailer, and it latches its error so it is a no-op after a failed
	// flush; and crypto/tls overwrites this deadline with its own 5s one inside
	// closeNotify(). What actually keeps this function inside `to` is the
	// clampFlushTimeout above.
	ew.conn.SetDeadline(deadline)
	if ew.flshr != nil {
		ew.flshr.Close() // close our flusher if we need to
	}
	ew.conn.Close()
	return
}

func (ew *EntryWriter) ForceAck() error {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()
	return ew.forceAckNoLock(ew.ctx)
}

// forceAckCtx is just like ForceAck but lets us provide a different context
// this is almost always for managing timeouts and shutdowns
func (ew *EntryWriter) forceAckCtx(ctx context.Context) error {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	// forceAckNoLock only consults ctx between ack service rounds. The flush it
	// leads with is bounded by the write deadline instead. Hand the caller's
	// budget to the write path too, otherwise IngestMuxer.syncAndCloseConnection
	// asks for connectionShutdownSyncTimeout and then waits a full flushTimeout
	// against a stalled indexer.
	if dl, ok := ctx.Deadline(); ok {
		defer ew.clampFlushTimeout(time.Until(dl))()
	}

	return ew.forceAckNoLock(ctx)
}

// ejectOutstandingEntries is almost identical to outstandingEntries, but it also resets the confirmation buffer
func (ew *EntryWriter) ejectOutstandingEntries() []*entry.Entry {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()
	return ew.ecb.ejectAll()
}

func (ew *EntryWriter) throwAckSync() error {
	//send the buffer and force it out
	if err := ew.writeAll(FORCE_ACK_MAGIC.Buff()); err != nil {
		return err
	}
	return ew.flush()
}

// Ping is essentially a force ack, we send a PING command, which will cause
// the server to flush all acks and a PONG command.  We read until we get the PONG
func (ew *EntryWriter) Ping() (err error) {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()
	//send the buffer and force it out
	if err = ew.writeAll(PING_MAGIC.Buff()); err != nil {
		return
	}
	if err = ew.flush(); err != nil {
		return
	}
	//start servicing responses until we get an ACK
	_, err = ew.readCommandsUntil(PONG_MAGIC)
	return
}

// forceAckNoLock sends a signal to the ingester that we want to force out
// and ACK of all outstanding entries.  This is primarily used when
// closing the connection to ensure that all the entries actually
// made it to the ingester. The caller MUST hold the lock
func (ew *EntryWriter) forceAckNoLock(ctx context.Context) error {
	if err := ew.throwAckSync(); err != nil {
		return err
	}
	//begin servicing acks with blocking and a read deadline
	for ew.ecb.Count() > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := ew.serviceAcks(true, ctx); err != nil {
			ew.conn.ClearReadTimeout()
			return err
		}
	}
	if ew.ecb.Count() > 0 {
		return fmt.Errorf("Failed to confirm %d entries", ew.ecb.Count())
	}
	return ctx.Err() //if everything is fine this will return nil
}

// Write expects to have exclusive control over the entry and all
// its buffers from the period of write and forever after.
// This is because it needs to be able to resend the entry if it
// fails to confirm.  If a buffer is re-used and the entry fails
// to confirm we will send the new modified buffer which may not
// have the original data.
func (ew *EntryWriter) Write(ent *entry.Entry) error {
	return ew.writeFlush(ent, false)
}

func (ew *EntryWriter) WriteSync(ent *entry.Entry) error {
	return ew.writeFlush(ent, true)
}

func (ew *EntryWriter) writeFlush(ent *entry.Entry, flush bool) (err error) {
	var blocking bool

	ew.mtx.Lock()
	if ew.ecb.Full() {
		blocking = true
	} else {
		blocking = false
	}

	//check if any acks can be serviced
	if err = ew.serviceAcks(blocking, ew.ctx); err == nil {
		_, err = ew.writeEntry(ent, flush)
	}

	ew.mtx.Unlock()
	return
}

// OpenSlots informs the caller how many slots are available before
// we must service acks.  This is used for mostly in a multiplexing
// system where we want to know how much we can write before we need
// to service acks and move on.
func (ew *EntryWriter) OpenSlots(ent *entry.Entry) int {
	ew.mtx.Lock()
	r := ew.ecb.Free()
	ew.mtx.Unlock()
	return r
}

// WriteWithHint behaves exactly like Write but also returns a bool
// which indicates whether or not the flush was required.  This
// function method is primarily used when muxing across multiple
// indexers, so the muxer knows when to transition to the next indexer
func (ew *EntryWriter) WriteWithHint(ent *entry.Entry) (bool, error) {
	var err error
	var blocking bool

	ew.mtx.Lock()
	defer ew.mtx.Unlock()
	if ew.ecb.Full() {
		blocking = true
	} else {
		blocking = false
	}

	//check if any acks can be serviced
	if err = ew.serviceAcks(blocking, ew.ctx); err != nil {
		return false, err
	}
	return ew.writeEntry(ent, true)
}

// WriteBatch takes a slice of entries and writes them,
// this function is useful in multithreaded environments where
// we want to lessen the impact of hits on a channel by threads
func (ew *EntryWriter) WriteBatch(ents [](*entry.Entry)) (int, error) {
	var err error

	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	for i := range ents {
		if _, err = ew.writeEntry(ents[i], false); err != nil {
			return i, err
		}
	}

	return len(ents), nil
}

func (ew *EntryWriter) writeEntry(ent *entry.Entry, flush bool) (bool, error) {
	//if our conf buffer is full force an ack service
	if ew.ecb.Full() {
		if err := ew.flush(); err != nil {
			return false, err
		}
		if err := ew.serviceAcks(true, ew.ctx); err != nil {
			return false, err
		}
	}

	flushed, ackId, err := ew.encodeAndSendEntry(ent, flush)
	if err != nil {
		return false, err
	}

	if err := ew.ecb.Add(&entryConfirmation{ackId, ent}); err != nil {
		return false, err
	}
	return flushed, nil
}

func (ew *EntryWriter) encodeAndSendEntry(ent *entry.Entry, flush bool) (flushed bool, ackid entrySendID, err error) {
	var hasEvs bool
	//check that we aren't attempting to write an entry that is too large
	if len(ent.Data) > MAX_ENTRY_SIZE {
		err = ErrOversizedEntry
		return
	}

	// if the server is too old stip Evs from theentry
	if ew.serverVersion < MINIMUM_INGEST_EV_VERSION {
		//make a new local entry with no EVs
		ent = &entry.Entry{
			TS:   ent.TS,
			Tag:  ent.Tag,
			SRC:  ent.SRC,
			Data: ent.Data,
		}
	}

	//throw the magic
	binary.LittleEndian.PutUint32(ew.buff, uint32(NEW_ENTRY_MAGIC))

	//build out the header with size
	if hasEvs, err = ent.EncodeHeader(ew.buff[4 : entry.ENTRY_HEADER_SIZE+4]); err != nil {
		return
	}
	ackid = ew.id
	binary.LittleEndian.PutUint64(ew.buff[entry.ENTRY_HEADER_SIZE+4:], uint64(ackid))
	//throw it and flush it
	if err = ew.writeAll(ew.buff); err != nil {
		return
	}
	//only flush if we need to
	if len(ent.Data) > ew.bIO.Available() {
		flushed = true
		if err = ew.flush(); err != nil {
			return
		}
	}
	//throw the actual data portion and flush it
	if err = ew.writeAll(ent.Data); err != nil {
		return
	}

	//check if we need to send enumerated values too
	if hasEvs {
		//check if we need to flush
		if evsz := ent.EVSize(); evsz > ew.bIO.Available() {
			flushed = true
			if err = ew.flush(); err != nil {
				return
			}
		}
		if _, err = ent.EVEncodeWriter(ew.bIO); err != nil {
			return
		}
	}

	if flush {
		flushed = flush
		if err = ew.flush(); err != nil {
			return
		}
	}
	ew.id++
	return
}

func (ew *EntryWriter) writeAll(b []byte) error {
	var (
		err   error
		n     int
		total int
		tgt   = len(b)
	)
	total = 0
	for total < tgt {
		n, err = ew.bIO.Write(b[total:tgt])
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("Failed to write bytes")
		}
		total += n
		if total == tgt {
			break
		}
		//if only a partial write occurred that means we need to flush
		if err = ew.flush(); err != nil {
			return err
		}
	}
	return nil
}

func (ew *EntryWriter) WriteDittoBlock(ents []entry.Entry) error {
	var err error

	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if ew.serverVersion < MINIMUM_DITTO_VERSION {
		// Too old
		err = fmt.Errorf("server version %d is too old to handle ditto (version %v required)", ew.serverVersion, MINIMUM_DITTO_VERSION)
		return err
	}

	// First tell them a block is coming, and how many entries it will contain
	buf := make([]byte, 12)
	binary.LittleEndian.PutUint32(buf, uint32(DITTO_BLOCK_MAGIC))
	binary.LittleEndian.PutUint64(buf[4:], uint64(len(ents)))
	if err = ew.writeAll(buf); err != nil {
		return err
	}

	// Now just throw every entry
	for i := range ents {
		if _, _, err = ew.encodeAndSendEntry(&ents[i], false); err != nil {
			return err
		}
	}

	ew.flush()

	// And wait for the confirmation
	ac, err := ew.readCommandsUntil(CONFIRM_DITTO_BLOCK_MAGIC)
	if err != nil {
		return err
	}
	if ac.val != 0 {
		return errors.New("Indexer returned error for ditto block")
	}
	return nil
}

// flush attempts to push our buffer to the wire with a timeout
// if the timeout expires we attempt to service acks and go back to attempting to flush
func (ew *EntryWriter) flush() (err error) {
	//set the write timeout
	if err = ew.conn.SetWriteTimeout(ew.flushTimeout); err != nil {
		return
	}

	// Clear it unconditionally on the way out, not just on success.
	// It sticks with the connection otherwise, even past the point
	// this flush is done or has failed.
	defer ew.conn.ClearWriteTimeout()

	//issue the flush with timeout
	if err = ew.bIO.Flush(); err != nil {
		return
	}
	//check if we can cast to a flusher and flush
	if ew.flshr != nil {
		if err = ew.flshr.Flush(); err != nil {
			return
		}
	}

	return
}

// ConfigureStream takes a StreamConfiguration structure and prepares the entrywriter connection
// This is often used for configuring transport compression, and I/O rate limiting.
func (ew *EntryWriter) ConfigureStream(c StreamConfiguration) (err error) {
	var resp StreamConfiguration
	if err = c.validate(); err != nil {
		return
	}
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if ew.serverVersion < MINIMUM_DYN_CONFIG_VERSION {
		//just return quietly, its ok
		return
	}
	//set our timeouts and perform the exchange
	if err = c.Write(ew.bIO); err != nil {
		err = fmt.Errorf("failed to write StreamConfiguration %w", err)
		return
	} else if err = ew.bIO.Flush(); err != nil {
		err = fmt.Errorf("failed to flush StreamConfiguration %w", err)
		return
	} else if err = ew.conn.SetReadTimeout(time.Second); err != nil {
		return
	} else if err = resp.Read(ew.bAckReader); err != nil {
		err = fmt.Errorf("failed to read ACK on StreamConfiguration %w", err)
		return
	} else if err = ew.conn.ClearReadTimeout(); err != nil {
		return
	}

	//we are in good shape, configure the stream
	if resp.Compression != CompressNone {
		if err = ew.startCompression(resp.Compression); err != nil {
			err = fmt.Errorf("failed to startCompression %w", err)
			return
		}
	}
	return
}

// SendIngesterState sends a whole lot of information to the indexer about the
// state of the ingester.
func (ew *EntryWriter) SendIngesterState(state IngesterState) (err error) {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if ew.serverVersion < MINIMUM_INGEST_STATE_VERSION {
		//just return quietly, its ok
		return
	}

	// First attempt to sync
	err = ew.forceAckNoLock(ew.ctx)
	if err != nil {
		return
	}

	//update the last seen
	state.LastSeen = time.Now()

	// write the header
	if err = ew.writeAll(INGESTER_STATE_MAGIC.Buff()); err != nil {
		return
	}
	// write the message itself
	if err = state.Write(ew.bIO); err != nil {
		return
	}

	if err = ew.flush(); err != nil {
		return
	}

	// Wait for the confirmation
	_, err = ew.readCommandsUntil(CONFIRM_INGESTER_STATE_MAGIC)

	if err == nil {
		err = ew.conn.ClearReadTimeout()
	} else {
		ew.conn.ClearReadTimeout()
	}

	return
}

// startCompression gets the entryReader/Writer ready to work with a compressed connection
// caller MUST HOLD THE LOCK
func (ew *EntryWriter) startCompression(ct CompressionType) (err error) {
	switch ct {
	case CompressNone: //do nothing
	case CompressSnappy:
		//get a reader rolling
		ew.bAckReader.Reset(snappy.NewReader(ew.conn))
		//get a writer rolling
		wtr := snappy.NewBufferedWriter(ew.conn)
		ew.flshr = wtr
		ew.bIO.Reset(newSnappyFlushWriter(wtr))
	default:
		err = fmt.Errorf("Unknown compression id %x", ct)
	}
	return
}

func (ew *EntryWriter) IngestOK() (ok bool, err error) {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if ew.serverVersion < MINIMUM_INGEST_OK_VERSION {
		// Return quietly, it's not a big deal
		ok = true
		return
	}

	// Send Ingest OK magic
	if err = ew.writeAll(INGEST_OK_MAGIC.Buff()); err != nil {
		return
	}

	// flush
	if err = ew.flush(); err != nil {
		return
	}

	// read back the ack
	var ac ackCommand
	ac, err = ew.readCommandsUntil(CONFIRM_INGEST_OK_MAGIC)
	if err == nil {
		ok = ac.val != 0
	}
	return
}

func (ew *EntryWriter) SendIngesterAPIVersion() (err error) {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if ew.serverVersion < MINIMUM_INGEST_OK_VERSION {
		// Return quietly, it's not a big deal
		return
	}

	// First attempt to sync
	err = ew.forceAckNoLock(ew.ctx)
	if err != nil {
		return
	}

	// Send ID magic
	// send the buffer and force it out
	if err = ew.writeAll(API_VER_MAGIC.Buff()); err != nil {
		return
	}

	// Send name
	b := make([]byte, 2)
	binary.LittleEndian.PutUint16(b, VERSION)
	if err = ew.writeAll(b); err != nil {
		return
	}

	// flush
	if err = ew.flush(); err != nil {
		return
	}

	// read back the ack, readCommandsUntil bounds the exchange so an indexer
	// that keepalives but never answers cannot pin us here
	_, err = ew.readCommandsUntil(CONFIRM_API_VER_MAGIC)
	return
}

// checkIdentity returns ErrOversizedIdentity if any of the ingester ID strings is
// longer than EntryReader.SetupConnection will accept.
func checkIdentity(name, version, id string) error {
	for _, v := range []string{name, version, id} {
		if len(v) > int(maxIngesterInfoSize) {
			return ErrOversizedIdentity
		}
	}
	return nil
}

func (ew *EntryWriter) IdentifyIngester(name string, version string, id string) (err error) {
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if ew.serverVersion < MINIMUM_ID_VERSION {
		// Return quietly, it's not a big deal
		return
	}
	if err = checkIdentity(name, version, id); err != nil {
		return
	}

	// First attempt to sync
	err = ew.forceAckNoLock(ew.ctx)
	if err != nil {
		return
	}

	// Send ID magic
	// send the buffer and force it out
	if err = ew.writeAll(ID_MAGIC.Buff()); err != nil {
		return
	}

	// Send name
	b := make([]byte, 4+len(name))
	binary.LittleEndian.PutUint32(b, uint32(len(name)))
	copy(b[4:], name)
	if err = ew.writeAll(b); err != nil {
		return
	}

	// Send version
	b = make([]byte, 4+len(version))
	binary.LittleEndian.PutUint32(b, uint32(len(version)))
	copy(b[4:], version)
	if err = ew.writeAll(b); err != nil {
		return
	}

	// Send UUID
	b = make([]byte, 4+len(id))
	binary.LittleEndian.PutUint32(b, uint32(len(id)))
	copy(b[4:], id)
	if err = ew.writeAll(b); err != nil {
		return
	}

	// flush
	if err = ew.flush(); err != nil {
		return
	}

	// read back the ack
	_, err = ew.readCommandsUntil(CONFIRM_ID_MAGIC)
	if err == nil {
		err = ew.conn.ClearReadTimeout()
	} else {
		ew.conn.ClearReadTimeout()
	}

	return
}

func (ew *EntryWriter) NegotiateTag(name string) (tg entry.EntryTag, err error) {
	if err = CheckTag(name); err != nil {
		return
	}
	ew.mtx.Lock()
	defer ew.mtx.Unlock()

	if ew.serverVersion < MINIMUM_TAG_RENEGOTIATE_VERSION {
		err = fmt.Errorf("Server version %v does not meet minimum version %v", ew.serverVersion, MINIMUM_TAG_RENEGOTIATE_VERSION)
		return
	}

	// First attempt to sync
	err = ew.forceAckNoLock(ew.ctx)
	if err != nil {
		return
	}

	// Send tag magic
	//send the buffer and force it out
	if err = ew.writeAll(TAG_MAGIC.Buff()); err != nil {
		return
	}

	// Send length of string + string
	b := make([]byte, 4+len(name))
	binary.LittleEndian.PutUint32(b, uint32(len(name)))
	copy(b[4:], name)
	if err = ew.writeAll(b); err != nil {
		return
	}

	if err = ew.flush(); err != nil {
		return
	}

	// two answers are possible here, let the shared loop wait for either
	var ac ackCommand
	if ac, err = ew.readCommandsUntilAny(CONFIRM_TAG_MAGIC, ERROR_TAG_MAGIC); err != nil {
		return
	}
	if ac.cmd == ERROR_TAG_MAGIC {
		err = errors.New("Failed to negotiate tag")
		return
	}
	tg = entry.EntryTag(ac.val)
	return
}

// Ack will block waiting for at least one ack to free up a slot for sending
func (ew *EntryWriter) Ack() error {
	ew.mtx.Lock()
	//ensure there are outstanding acks
	if ew.ecb.Count() == 0 {
		ew.mtx.Unlock()
		return nil
	}
	err := ew.serviceAcks(true, ew.ctx)
	ew.mtx.Unlock()
	return err
}

// serviceAcks MUST be called with the parent holding the mutex
func (ew *EntryWriter) serviceAcks(blocking bool, ctx context.Context) error {
	//only flush if we are blocking
	if blocking && ew.bIO.Buffered() > 0 {
		if err := ew.flush(); err != nil {
			return err
		}
	}
	//attempt to read acks
	if err := ew.readAcks(blocking, ctx); err != nil {
		if blocking && isTimeout(err) {
			//if we attempted to read and we are full, force a sync, something is wrong
			if err := ew.throwAckSync(); err != nil {
				return err
			}
			return ew.readAcks(true, ctx)
		}
		return err
	}
	if ew.ecb.Full() {
		//if we attempted to read and we are full, force a sync, something is wrong
		if err := ew.throwAckSync(); err != nil {
			return err
		}
		return ew.readAcks(true, ctx)
	}
	return nil
}

// readAcks pulls out all of the acks in the ackBuffer and services them
func (ew *EntryWriter) readAcks(blocking bool, ctx context.Context) (err error) {
	var ac ackCommand
	var ok bool
	var dur time.Duration
	var cnt int
	origBlock := blocking

loop:
	for ew.ecb.Count() > 0 {
		if err = ew.conn.SetReadTimeout(ew.ackTimeout); err != nil {
			break
		}
		if ok, err = ac.decode(ew.bAckReader, blocking); err != nil || !ok {
			if isTimeout(err) && cnt > 0 {
				//if the error is a timeout but we DID get some acks
				//clear it and continue
				err = nil
			}
			break
		}
		blocking = false

		switch ac.cmd {
		case CONFIRM_ENTRY_MAGIC:
			//check if the ID is the head, if not pop the head and resend
			//TODO: if we get an ID we don't know about we just ignore it
			//      is this the best course of action?
			if err = ew.ecb.Confirm(entrySendID(ac.val)); err != nil {
				if err != errEntryNotFound {
					break loop
				}
				err = nil
			}
			cnt++
		case THROTTLE_MAGIC:
			if dur = time.Duration(ac.val); dur > maxThrottleDur || dur < 0 {
				dur = maxThrottleDur
			}
			if err = ew.throttle(dur); err != nil {
				break loop
			}
			blocking = origBlock
			//check on our context, always let at least one cycle go through
			if err = ctx.Err(); err != nil {
				break loop
			}
		case PONG_MAGIC:
			// try again
			blocking = origBlock
			//check on our context, always let at least one cycle go through
			if err = ctx.Err(); err != nil {
				break loop
			}
		}
	}
	if err == nil {
		err = ew.conn.ClearReadTimeout()
	} else {
		ew.conn.ClearReadTimeout()
	}
	return
}

// isStrayConfirm reports whether an entry confirmation failed only because we
// have nothing matching it: either the ID is unknown or nothing is outstanding
// at all.  The command loops ignore those, a confirmation for an entry we are
// not waiting on cannot be acted on, and it is not an answer to the command
// either so it does not count as progress.
func isStrayConfirm(err error) bool {
	return err == errEntryNotFound || err == errEmptyConfBuff
}

// readCommandsUntil pulls out all of the responses and services them,
// we block until we hit the command we want.
//
// The per read deadline only guarantees the indexer is alive, the indexer
// keepalive fires faster than the deadline so it can never trip on a
// connection that is up.  The exchange as a whole is bounded by
// commandResponseTimeout measured from the last substantive response, and we
// also leave if our context is cancelled so that a muxer shutdown can pull a
// connection out of setup rather than wait on a socket read forever.
func (ew *EntryWriter) readCommandsUntil(cmd IngestCommand) (ackCommand, error) {
	return ew.readCommandsUntilAny(cmd)
}

// readCommandsUntilAny is readCommandsUntil for an exchange with more than one
// possible answer, it returns on the first command in cmds to arrive.
func (ew *EntryWriter) readCommandsUntilAny(cmds ...IngestCommand) (ac ackCommand, err error) {
	var ok bool
	var dur time.Duration
	defer ew.conn.ClearReadTimeout()
	last := time.Now() //last substantive response from the indexer
	for {
		if err = ew.ctx.Err(); err != nil {
			return
		}
		// the budget is checked here rather than on any one command so that
		// whatever filler the indexer sends, keepalives or confirms for
		// entries we never sent, counts against it
		if time.Since(last) > commandResponseTimeout {
			err = fmt.Errorf("indexer did not respond to %v within %v: %w", cmds, commandResponseTimeout, ErrTimeout)
			return
		}
		if err = ew.conn.SetReadTimeout(2 * time.Second); err != nil {
			return
		}

		if ok, err = ac.decode(ew.bAckReader, true); err != nil {
			return
		} else if !ok {
			err = errFailedToReadCommand
			return
		}
		if slices.Contains(cmds, ac.cmd) {
			return
		}
		switch ac.cmd {
		case CONFIRM_ENTRY_MAGIC:
			//check if the ID is the head, if not pop the head and resend
			//TODO: if we get an ID we don't know about we just ignore it
			//      is this the best course of action?
			if err = ew.ecb.Confirm(entrySendID(ac.val)); err != nil {
				if !isStrayConfirm(err) {
					return
				}
				err = nil
			} else {
				last = time.Now()
			}
		case THROTTLE_MAGIC:
			if dur = time.Duration(ac.val); dur > maxThrottleDur || dur < 0 {
				dur = maxThrottleDur
			}
			if err = ew.throttle(dur); err != nil {
				return
			}
			last = time.Now()
		case PONG_MAGIC:
			// unsolicited keepalive, it proves the connection is up but it is
			// not an answer, so it does not reset the budget
		default:
			// anything else means the stream is out of step, fail now rather
			// than wait out the budget and blame a timeout
			err = fmt.Errorf("unexpected response %v while waiting for %v", ac.cmd, cmds)
			return
		}
	}
}

func (ew *EntryWriter) throttle(dur time.Duration) (err error) {
	//check if we were asked to throttle
	if dur > 0 {
		//set the read deadline, and wait for a byte
		if err = ew.conn.SetReadTimeout(dur); err != nil {
			return
		}
		if _, err = ew.bAckReader.ReadByte(); err == nil {
			err = ew.bAckReader.UnreadByte()
		}
	}
	if isTimeout(err) {
		err = nil
	}
	if err == nil {
		err = ew.conn.ClearReadTimeout()
	} else {
		ew.conn.ClearReadTimeout()
	}
	return
}

func (ew EntryWriter) OptimalBatchWriteSize() int {
	return ew.ecb.Size()
}

func (ic IngestCommand) String() string {
	switch ic {
	case NEW_ENTRY_MAGIC:
		return `NEW`
	case DITTO_BLOCK_MAGIC:
		return `DITTO_BLOCK`
	case FORCE_ACK_MAGIC:
		return `FORCE ACK`
	case CONFIRM_ENTRY_MAGIC:
		return `CONFIRM ENTRY`
	case THROTTLE_MAGIC:
		return `THROTTLE`
	case INVALID_MAGIC:
		return `INVALID`
	case PING_MAGIC:
		return `PING`
	case PONG_MAGIC:
		return `PONG`
	case TAG_MAGIC:
		return `TAG`
	case ERROR_TAG_MAGIC:
		return `TAG_ERROR`
	case CONFIRM_TAG_MAGIC:
		return `TAG_CONFIRM`
	case ID_MAGIC:
		return `ID`
	case CONFIRM_ID_MAGIC:
		return `ID_CONFIRM`
	case API_VER_MAGIC:
		return `API_VER`
	case CONFIRM_API_VER_MAGIC:
		return `API_VER_CONFIRM`
	case INGEST_OK_MAGIC:
		return `INGEST_OK`
	case CONFIRM_INGEST_OK_MAGIC:
		return `INGEST_OK_CONFIRM`
	case INGESTER_STATE_MAGIC:
		return `INGESTER_STATE`
	case CONFIRM_INGESTER_STATE_MAGIC:
		return `INGESTER_STATE_CONFIRM`
	case CONFIRM_DITTO_BLOCK_MAGIC:
		return `DITTO_BLOCK_CONFIRM`
	}
	return `UNKNOWN`
}

func (ic IngestCommand) Buff() (b []byte) {
	b = make([]byte, 4)
	binary.LittleEndian.PutUint32(b, uint32(ic))
	return
}

func getCommand(b []byte) IngestCommand {
	if len(b) < 4 { //less than uint32
		return INVALID_MAGIC
	}
	return IngestCommand(binary.LittleEndian.Uint32(b))
}

func (erwc *EntryReaderWriterConfig) validate() error {
	if erwc.Conn == nil {
		return errors.New("nil connection")
	}
	if erwc.Timeout <= 0 {
		erwc.Timeout = defaultReaderTimeout
	}
	if erwc.BufferSize <= 0 {
		erwc.BufferSize = READ_BUFFER_SIZE
	} else if erwc.BufferSize < minBufferSize {
		erwc.BufferSize = minBufferSize
	}

	if erwc.OutstandingEntryCount <= 0 {
		erwc.OutstandingEntryCount = MAX_UNCONFIRMED_COUNT
	}

	if erwc.FlushTimeout <= 0 {
		erwc.FlushTimeout = defaultFlushTimeout
	}
	if erwc.WriteBlockSize <= 0 {
		erwc.WriteBlockSize = defaultWriteBlockSize
	}

	return nil
}
