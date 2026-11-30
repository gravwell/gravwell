/*************************************************************************
 * Copyright 2023 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewjam/rfc5424"
	"github.com/gravwell/gravwell/v3/ingest"
	"github.com/gravwell/gravwell/v3/ingest/entry"
	"github.com/gravwell/gravwell/v3/ingest/log"
	"github.com/gravwell/gravwell/v3/ingesters/utils"
	"github.com/gravwell/gravwell/v3/ingesters/utils/clientip"
	"github.com/gravwell/gravwell/v3/timegrinder"
)

const (
	defaultMaxHECEventSize uint = 512 * 1024 //splunk defaults to 10k characters, but thats weak

	parameterTag        = `tag`
	parameterSourcetype = `sourcetype`
)

var (
	respSuccess = ack{Text: "Success"}
)

type hecHandler struct {
	hecHealth
	auth           *hecAuthHandler
	name           string
	ackLock        sync.Mutex
	ackIds         map[string]uint64
	tagRouter      map[string]entry.EntryTag
	tokenRouter    map[string]entry.EntryTag
	rawLineBreaker string
	maxSize        uint
	timeWindow     timegrinder.TimestampWindow
	bounds         tsBounds // how far from now a provided timestamp may be, see newTSBounds
}

type hecEvent struct {
	Event      piaObj                 `json:"event"`
	Fields     map[string]interface{} `json:"fields,omitempty"`
	TS         custTime               `json:"time"`
	Host       string                 `json:"host,omitempty"`
	Source     string                 `json:"source,omitempty"`
	Sourcetype string                 `json:"sourcetype,omitempty"`
	Index      string                 `json:"index,omitempty"`
}

// custTime is the "time" field of a HEC event.
// raw is the provided value, orig is set to it when the value was not used and ts was set to NOW.
type custTime struct {
	ts   time.Time
	raw  string
	orig string
}

const (
	// hecOriginalTimestampEV is the enumerated value that holds the provided "time" value when we did not use it.
	hecOriginalTimestampEV = `original_timestamp`
	// hecMaxOriginalTimestamp is the most we will keep of a provided "time" value, a real timestamp is far shorter.
	hecMaxOriginalTimestamp = 64
)

// The time field parser uses NOW for anything at or before hecMinTime or after hecMaxParsed.
// The handler then holds what it parsed to tsBounds, which move with the current time.
var (
	hecMinTime   = time.Unix(0, 0).UTC()
	hecMaxParsed = time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)
)

const (
	// hecMaxFuture is how far past now a provided timestamp may be, unless the timestamp window allows more.
	hecMaxFuture = 24 * time.Hour
	// hecMaxPast is how far before now a provided timestamp may be, unless the timestamp window says otherwise.
	hecMaxPast = 365 * 24 * time.Hour
)

func hecFutureLimit(w timegrinder.TimestampWindow) time.Duration {
	return max(hecMaxFuture, w.MaxFutureDelta)
}

func hecPastLimit(w timegrinder.TimestampWindow) time.Duration {
	if w.MaxPastDelta != 0 {
		return w.MaxPastDelta
	}
	return hecMaxPast
}

// tsBounds is how far from now a timestamp we were handed may be, the zero value allows anything.
type tsBounds struct {
	maxPast    time.Duration // 0 is no limit
	maxFuture  time.Duration // 0 is no limit
	epochFloor bool          // nothing at or before the unix epoch, whatever maxPast allows
}

// newTSBounds is the bounds for HEC and Firehose timestamps under the timestamp window w.
func newTSBounds(w timegrinder.TimestampWindow) tsBounds {
	return tsBounds{maxPast: hecPastLimit(w), maxFuture: hecFutureLimit(w), epochFloor: true}
}

// configTSBounds is newTSBounds for the configured deltas, a delta set explicitly to 0 turns that limit off.
func configTSBounds(past, future string, w timegrinder.TimestampWindow) tsBounds {
	b := newTSBounds(w)
	if explicitZero(past) {
		b.maxPast = 0
	}
	if explicitZero(future) {
		b.maxFuture = 0
	}
	return b
}

func explicitZero(v string) bool {
	if v = strings.TrimSpace(v); v == `` {
		return false
	}
	d, err := time.ParseDuration(v)
	return err == nil && d == 0
}

// grinderWindow is the window for a route timegrinder, the bounds narrowed by w, so that the grinder skips over
// timestamps the bounds would reject and can find a later one in the same data.
func (b tsBounds) grinderWindow(w timegrinder.TimestampWindow) timegrinder.TimestampWindow {
	g := timegrinder.TimestampWindow{MaxPastDelta: b.maxPast, MaxFutureDelta: b.maxFuture}
	if w.MaxPastDelta != 0 && (g.MaxPastDelta == 0 || w.MaxPastDelta < g.MaxPastDelta) {
		g.MaxPastDelta = w.MaxPastDelta
	}
	if w.MaxFutureDelta != 0 && (g.MaxFutureDelta == 0 || w.MaxFutureDelta < g.MaxFutureDelta) {
		g.MaxFutureDelta = w.MaxFutureDelta
	}
	return g
}

// tsRejectLog warns at most once a minute that a listener replaced timestamps with the arrival time.
type tsRejectLog struct {
	sync.Mutex
	listener string
	last     time.Time
	count    uint64
}

// note counts a replaced timestamp, orig is the value we were handed.
func (l *tsRejectLog) note(lg *log.Logger, orig string) {
	if l == nil || lg == nil {
		return
	}
	l.Lock()
	l.count++
	if time.Since(l.last) < time.Minute {
		l.Unlock()
		return
	}
	n := l.count
	l.count, l.last = 0, time.Now()
	l.Unlock()
	lg.Warn("replaced timestamps outside of the allowed range with the arrival time",
		log.KV("listener", l.listener), log.KV("count", n), log.KV("last-original", orig))
}

func (b tsBounds) valid(ts time.Time) bool {
	now := time.Now()
	return (!b.epochFloor || ts.After(hecMinTime)) &&
		(b.maxPast == 0 || !ts.Before(now.Add(-b.maxPast))) &&
		(b.maxFuture == 0 || !ts.After(now.Add(b.maxFuture)))
}

// override sets the timestamp to NOW and keeps the value that we were handed.
func (c *custTime) override() {
	c.ts, c.orig = time.Now(), c.raw
}

func (c *custTime) UnmarshalJSON(v []byte) (err error) {
	raw := bytes.Trim(v, `" `)
	//trim quotes if they are there
	if len(raw) == 0 {
		return //missing, so just bail
	}
	c.raw = string(raw[:min(len(raw), hecMaxOriginalTimestamp)])
	//attempt to parse as a float for the default type
	//a value too large for a float64 comes back as an infinity with a range error, treat it like any other number
	if f, perr := strconv.ParseFloat(string(raw), 64); perr == nil || errors.Is(perr, strconv.ErrRange) {
		if f > 1e16 { //nanoseconds
			// under 1e18 (2001-09-09) it could as well be microseconds far in the future, neither is believable
			if f < 1e18 {
				c.override()
				return
			}
			f = f / float64(1000000000)
		} else if f > 1e13 { //microseconds
			//did some asshole ship microseconds?
			f = f / float64(1000000)
		} else if f > 1e10 { //milliseconds
			//assume its in milliseconds
			f = f / float64(1000)
		}
		// zero, negative, some other dumb low value, or too far out to even convert: just use NOW
		// sources do throw zero, which is almost never what people want
		// negated so that NaN, which compares false against everything, lands here too
		if !(f >= 1000.0 && f <= float64(hecMaxParsed.Unix())) {
			c.override()
			return
		}
		//all good, create our timestamp
		sec, dec := math.Modf(f)
		c.ts = time.Unix(int64(sec), int64(dec*(1e9)))
		return
	}

	//couldn't parse as a float, try the standard JSON timestamp format
	var ts time.Time
	if err = ts.UnmarshalJSON(v); err != nil || ts.IsZero() {
		return //either it is garbage or nothing is set, which we treat as missing
	}
	if !ts.After(hecMinTime) || ts.After(hecMaxParsed) {
		// at or before the unix epoch is not a real event time, use NOW
		c.override()
		return
	}
	c.ts = ts
	return
}

type tagOverride struct {
	param string
	value string
}

func (to tagOverride) hot() bool {
	return to.param != ``
}

func (to tagOverride) LogKV() rfc5424.SDParam {
	return log.KV(to.param, to.value)
}

func (hh *hecHandler) getDefaultTag(h *handler, r *http.Request, ll *log.KVLogger) (tg entry.EntryTag, override tagOverride, ok bool, err error) {
	var ntg entry.EntryTag
	tg, override, ok = hh.auth.checkRoutedTag(r) // this just initializes it
	if v := r.URL.Query(); len(v) > 0 {
		if val := v.Get(parameterTag); val != `` {
			//check if the tag is allowed
			if err = ingest.CheckTag(val); err != nil {
				ll.Error("invalid tag in parameter",
					log.KV("tag", val),
					log.KVErr(err))
				return
			} else if ntg, err = h.igst.NegotiateTag(val); err != nil {
				ll.Error("failed to negotiate tag",
					log.KV("tag", val), log.KVErr(err))
				return
			} else {
				ok = true
				tg = ntg
				override = tagOverride{
					param: parameterTag,
					value: val,
				}
			}
		} else if val = v.Get(parameterSourcetype); val != `` && len(hh.tagRouter) > 0 {
			var pok bool // get a new ok going so that we don't blow up a token based route
			if ntg, pok = hh.tagRouter[val]; pok {
				ok = pok
				tg = ntg
				override = tagOverride{
					param: parameterSourcetype,
					value: val,
				}
			}
		}
	}
	return
}

func (hh *hecHandler) handle(h *handler, cfg routeHandler, w http.ResponseWriter, r *http.Request, rdr io.Reader) {
	ip := requestIP(r)
	defaultTag := cfg.tag
	var tgo tagOverride
	resp := respSuccess
	var counter int

	// get a local logger up that will always add some more info
	ll := log.NewLoggerWithKV(h.lgr,
		log.KV("HEC-Listener", hh.name),
		log.KV("url", redactedRequestURI(r)),
	)
	ll.AddKV(clientip.KVs("src", requestClient(r))...)

	if cfg.debugPosts {
		now := time.Now()
		defer func() {
			//Log how many bytes and entries were on this config
			kvs := append(requestKV(w, r),
				log.KV("HEC-Listener", hh.name),
				log.KV("entries", counter),
				log.KV("ms", time.Since(now).Milliseconds()),
			)
			if tgo.hot() {
				kvs = append(kvs, tgo.LogKV())
			}
			h.igst.Info("HEC request", kvs...)
		}()
	}

	//check if the query url has a tag or sourcetype parameter
	if tg, override, ok, err := hh.getDefaultTag(h, r, ll); err != nil {
		hh.respInvalidDataFormat(w, 0)
		return
	} else if ok {
		tgo = override
		defaultTag = tg
	}

	dec, err := utils.NewJsonLimitedDecoder(rdr, int64(maxBody+256)) //give some slack for the extra splunk garbage
	if err != nil {
		ll.Error("failed to create limited decoder", log.KVErr(err))
		hh.respInternalServerError(w)
		return
	}

loop:
	for ; ; counter++ {
		var ts entry.Timestamp
		var hev hecEvent
		tag := defaultTag

		//try to decode the damn thing
		if err = dec.Decode(&hev); err != nil {
			// check if limited reader is exhausted so that we can throw a better error
			if errors.Is(err, utils.ErrOversizedObject) {
				ll.Error("oversized json object", log.KV("max-size", hh.maxSize))
			} else if errors.Is(err, io.EOF) {
				//no error
				break loop
			} else {
				//just a plain old error
				ll.Error("invalid json object", log.KV("max-size", hh.maxSize), log.KVErr(err))
			}
			hh.respInvalidDataFormat(w, counter)
			return // we pretty much have to just hang up
		}
		if hev.empty() {
			continue
		}
		//handle timestamps, orig is a provided timestamp that we did not use
		var orig string
		if cfg.ignoreTs {
			ts = entry.Now()
		} else {
			//try to deal with missing timestamps and other garbage
			if hev.TS.ts.IsZero() {
				//attempt to derive out of the payload if there is one
				extracted, ok, rejected, err := cfg.extractTS(hev.Event.Bytes())
				if err != nil || !ok {
					ts = entry.Now()
				} else {
					ts = entry.FromStandard(extracted)
				}
				orig = rejected
			} else {
				if !hh.bounds.valid(hev.TS.ts) || !hh.timeWindow.Valid(hev.TS.ts) {
					hev.TS.override() //too far from now, or outside of the timestamp window
				}
				ts = entry.FromStandard(hev.TS.ts)
				orig = hev.TS.orig
			}
		}

		if len(hev.Sourcetype) > 0 && len(hh.tagRouter) > 0 {
			if lt, ok := hh.tagRouter[hev.Sourcetype]; ok {
				tag = lt
			}
		}

		e := entry.Entry{
			TS:   ts,
			SRC:  ip,
			Tag:  tag,
			Data: hev.Event.Bytes(),
		}
		cfg.paramAttacher.attach(&e)

		if orig != `` {
			//we were handed a timestamp that we could not use, keep what it was on the entry
			e.AddEnumeratedValueEx(hecOriginalTimestampEV, orig)
			cfg.rejects.note(h.lgr, orig)
		}
		if hev.Host != `` {
			e.AddEnumeratedValueEx(`host`, hev.Host)
		}
		if hev.Source != `` {
			e.AddEnumeratedValueEx(`source`, hev.Source)
		}
		if hev.Fields != nil {
			//add Evs
			for k, v := range hev.Fields {
				if ed, err := entry.InferEnumeratedData(v); err == nil {
					e.AddEnumeratedValue(entry.EnumeratedValue{Name: k, Value: ed})
				} else if err == entry.ErrUnknownType {
					//try again making it a string
					if ed, err = entry.InferEnumeratedData(fmt.Sprintf("%v", v)); err == nil {
						e.AddEnumeratedValue(entry.EnumeratedValue{Name: k, Value: ed})
					}
				}
			}
		}
		debugout("Sending entry %+v\n", e)
		if err = h.handleEntryEx(cfg, &e); err != nil {
			//cfg.pproc.ProcessContext(&e, exitCtx); err != nil {
			ll.Error("failed to send entry", log.KVErr(err))
			hh.respInternalServerError(w)
			return
		}
	}

	if counter == 0 {
		// no entries? Send a 400 / "No data"
		hh.respNoData(w)
		return
	}
	if doAck, ch := ackRequested(r); doAck {
		hh.setAck(ch, resp)
	}

	hh.writeResponse(w, resp)
}

func (hh *hecHandler) setAck(channel string, resp ack) {
	hh.ackLock.Lock()
	if _, ok := hh.ackIds[channel]; !ok {
		hh.ackIds[channel] = 0
	}
	val := hh.ackIds[channel] + 1
	hh.ackIds[channel] = val
	hh.ackLock.Unlock()
}

func (hh *hecHandler) writeResponse(w http.ResponseWriter, resp ack) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (hh *hecHandler) respNoData(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(ack{Code: 5, Text: "No data"})
}

func (hh *hecHandler) respInternalServerError(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	json.NewEncoder(w).Encode(ack{Code: 8, Text: "Internal server error"})
}

func (hh *hecHandler) respInvalidDataFormat(w http.ResponseWriter, index int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(ack{Code: 6, Text: "Invalid data format", InvalidEventNumber: index})
}

func (hh *hecHandler) handleRaw(h *handler, cfg routeHandler, w http.ResponseWriter, r *http.Request, rdr io.Reader) {
	ip := requestIP(r)
	var count int
	var data int
	defaultTag := cfg.tag
	var tgo tagOverride
	resp := ack{Text: "Success"}

	// get a local logger up that will always add some more info
	ll := log.NewLoggerWithKV(h.lgr,
		log.KV("HEC-Listener", hh.name),
		log.KV("url", redactedRequestURI(r)),
	)
	ll.AddKV(clientip.KVs("src", requestClient(r))...)

	if cfg.debugPosts {
		now := time.Now()
		defer func() {
			kvs := append(requestKV(w, r),
				log.KV("entries", count),
				log.KV("ms", time.Since(now).Milliseconds()),
			)
			if tgo.hot() {
				kvs = append(kvs, tgo.LogKV())
			}
			//Log how many bytes and entries were on this config
			h.igst.Info("raw HEC request", kvs...)
		}()
	}
	//check if the query url has a tag or sourcetype parameter
	if tg, override, ok, err := hh.getDefaultTag(h, r, ll); err != nil {
		hh.respInvalidDataFormat(w, 0)
		return
	} else if ok {
		tgo = override
		defaultTag = tg
	}

	brdr := bufio.NewReader(rdr)
	var done bool
	for !done {
		ln, err := brdr.ReadBytes('\n')
		if len(ln) > 0 {
			data += len(ln)
		}
		if err != nil {
			if err != io.EOF {
				ll.Error("failed to read complete post", log.KVErr(err))
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			done = true
		}
		//clean up the line, removing any trailing newlines
		if ln = bytes.TrimRight(ln, "\n"); len(ln) == 0 {
			continue //skip empty newlines
		}
		if err = h.handleEntry(cfg, ln, ip, defaultTag); err != nil {
			ll.Error("failed to handle entry", log.KVErr(err))
			hh.respInvalidDataFormat(w, count)
			return
		}
		count++
	}
	if count == 0 {
		// no entries? Send a 400 / "No data"
		hh.respNoData(w)
		return
	}
	if doAck, ch := ackRequested(r); doAck {
		hh.setAck(ch, resp)
	}
	hh.writeResponse(w, resp)
}

func (hh *hecHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var arq ackReq
	if err := json.NewDecoder(r.Body).Decode(&arq); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// Figure out which channel
	_, ch := ackRequested(r)
	hh.ackLock.Lock()
	curr := hh.ackIds[ch]
	hh.ackLock.Unlock()
	resp := ackResp{
		IDs: make(map[string]bool, len(arq.IDs)),
	}
	for _, id := range arq.IDs {
		resp.IDs[strconv.FormatUint(id, 10)] = id <= curr
	}
	json.NewEncoder(w).Encode(resp)
}

type hecHealth struct {
	auth *hecAuthHandler
	igst *ingest.IngestMuxer
}

func (hh *hecHealth) authRequest(r *http.Request) bool {
	// first, we try to auth with the generic HEC auth handler
	if err := hh.auth.AuthRequest(r); err == nil {
		return true
	}
	// now do the weird undocumented version where the token is directly in the URL query parameter named "token"
	if tok := r.URL.Query().Get(`token`); hh.auth.authRequestWithToken(r, tok) == nil {
		return true
	}
	return false
}

func (hh *hecHealth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if hh == nil {
		w.WriteHeader(http.StatusInternalServerError)
	} else if !hh.authRequest(r) {
		w.WriteHeader(http.StatusUnauthorized)
	} else if hh.igst == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
	} else if hh.igst.WillBlock() {
		w.WriteHeader(http.StatusInsufficientStorage)
	}
}

type ack struct {
	Text               string `json:"text"`
	Code               int    `json:"code"`
	InvalidEventNumber int    `json:"invalid-event-number"`
	ID                 string `json:"ackID"`
}

type ackReq struct {
	IDs []uint64 `json:"acks"`
}

type ackResp struct {
	IDs map[string]bool `json:"acks"`
}

func fixupMaxSize(v int) uint {
	if v > 0 {
		return uint(v)
	}
	return defaultMaxHECEventSize
}

// ackRequested returns true if we need to send an ackID for this request.
// It is true if they set a Channel ID in either a header named
// `X-Splunk-Request-Channel` or in a URL query parameter named `channel`.
// If true, it returns the channel ID as the second return value.
func ackRequested(r *http.Request) (bool, string) {
	if r == nil {
		// safeguard
		return false, ""
	}
	if q := r.URL.Query(); q != nil {
		if ch, ok := q["channel"]; ok && len(ch) > 0 {
			return true, ch[0]
		}
	}
	if r.Header != nil && r.Header.Get("X-Splunk-Request-Channel") != "" {
		return true, r.Header.Get("X-Splunk-Request-Channel")
	}
	return false, ""
}

// piaObj is a generic object designed to try and deal with all the "types" of data that can be thrown at this interface
// we have seen strings, integers, floats, json objects, json arrays, a damn "null" even the occaisional "undefined"
// this will deal with decoding all of those and unescape when needed.  Splunk can't support truly binary data, so we
// don't need to infer dealing with base64 encoded byte arrays, but that can happen here too some day.
type piaObj struct {
	payload []byte
}

func (p *piaObj) UnmarshalJSON(b []byte) (err error) {
	//check if its a string
	if len(b) >= 2 {
		if b[0] == '"' && b[len(b)-1] == '"' {
			var str string
			if err = json.Unmarshal(b, &str); err != nil {
				return
			}
			p.payload = []byte(str)
			return
		}
	}
	p.payload = append([]byte{}, b...)
	return
}

func (p piaObj) String() string {
	return string(p.payload)
}

// Bytes returns a stable byte slice that can be passed into an ingest muxer
// we MUST MUST MUST copy the byte slice because we are decoding off of an HTTP request body
// which does a bunch of internal buffering, making the bytes not stable across reads
func (p piaObj) Bytes() (r []byte) {
	r = p.payload
	return
}

func (p piaObj) length() int {
	return len(p.payload)
}

func (hev hecEvent) empty() bool {
	if hev.Event.length() > 0 || len(hev.Fields) > 0 {
		return false
	} else if len(hev.Host) > 0 || len(hev.Source) > 0 || len(hev.Sourcetype) > 0 || len(hev.Index) > 0 {
		return false
	} else if !hev.TS.ts.IsZero() {
		return false
	}
	return true
}

type tagPair struct {
	name string
	tag  entry.EntryTag
}

type hecAuthHandler struct {
	noLogin
	tokenNameOverride string // if the auth token prefix is different than "Splunk"
	defToken          string
	tokenRoutes       map[string]tagPair
}

func newHecAuth(cfg *hecCompatible, igst *ingest.IngestMuxer) (ha *hecAuthHandler, err error) {
	if cfg == nil {
		return nil, errors.New("nil configuration")
	}
	if cfg.TokenValue == `` && len(cfg.Routed_Token_Value) == 0 {
		return nil, errors.New("no tokens specified")
	}
	name := cfg.Token_Name
	if name == `` {
		name = defaultHECTokenName
	}
	ha = &hecAuthHandler{
		defToken:          cfg.TokenValue,
		tokenNameOverride: name,
	}
	if tm, err := cfg.tokenTagMatchers(); err == nil && len(tm) > 0 {
		ha.tokenRoutes = make(map[string]tagPair, len(tm))
		for _, v := range tm {
			if tag, err := igst.NegotiateTag(v.Tag); err == nil {
				ha.tokenRoutes[v.Value] = tagPair{
					name: v.Tag,
					tag:  tag,
				}
			}
		}
	}
	return
}

func (hah hecAuthHandler) getHECToken(r *http.Request) (value string, err error) {
	//get the actual header
	var temp string
	if temp, err = getHeaderToken(r, `Authorization`); err != nil {
		return
	}
	if flds := strings.Fields(temp); len(flds) != 2 {
		//no idea what happened, kick it
		err = ErrUnauthorized
	} else if flds[0] == defaultHECTokenName || flds[0] == hah.tokenNameOverride {
		// hit on a name, send it
		value = flds[1]
		return
	} else if flds[0] == `Basic` && hah.tokenNameOverride != `Basic` {
		// check if we got basic authentication and the user did not set the override to Basic
		// if the configured token name isn't "Basic" and the client sent HTTP Basic
		// authentication, treat the password as the token and ignore the username
		if _, pass, ok := r.BasicAuth(); ok && len(pass) > 0 {
			value = pass
		} else {
			err = ErrUnauthorized
		}
		return
	} else {
		// if we hit here, then we couldn't resolve the token correctly
		err = ErrUnauthorized
	}
	return
}

func (hah hecAuthHandler) AuthRequest(r *http.Request) error {
	tokValue, err := hah.getHECToken(r)
	if err != nil {
		return err
	}
	return hah.authRequestWithToken(r, tokValue)
}

func (hah hecAuthHandler) authRequestWithToken(r *http.Request, actualToken string) error {
	if hah.defToken != `` && hah.defToken == actualToken {
		//GTG
		return nil
	}

	//look it up
	if len(hah.tokenRoutes) > 0 {
		if _, ok := hah.tokenRoutes[actualToken]; ok {
			//we have a route, use it
			return nil
		}
	}
	return ErrUnauthorized
}

func (hah hecAuthHandler) checkRoutedTag(r *http.Request) (tg entry.EntryTag, ovr tagOverride, ok bool) {
	if len(hah.tokenRoutes) == 0 {
		return //the quick default path
	}
	actualToken, err := hah.getHECToken(r)
	if err != nil {
		return // this should REALLY not happen
	}
	if actualToken == hah.defToken {
		return // just the default, no overrides
	} else if len(hah.tokenRoutes) > 0 {
		var tp tagPair
		if tp, ok = hah.tokenRoutes[actualToken]; ok {
			// got a hit, populate things
			tg = tp.tag
			ovr = tagOverride{
				param: `token`, //a constant token
				value: tp.name,
			}
		}
	}
	return
}
