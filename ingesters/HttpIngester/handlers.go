/*************************************************************************
 * Copyright 2018 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gravwell/gravwell/v3/ingest"
	"github.com/gravwell/gravwell/v3/ingest/entry"
	"github.com/gravwell/gravwell/v3/ingest/log"
	"github.com/gravwell/gravwell/v3/ingest/processors"
	"github.com/gravwell/gravwell/v3/ingesters/utils"
	"github.com/gravwell/gravwell/v3/ingesters/utils/clientip"
	"github.com/gravwell/gravwell/v3/timegrinder"
)

const (
	//default is 120 seconds
	keepAliveTimeoutHeader = `timeout=120`

	maxRequestHeadroom = `Max-Concurrent-Request-Headroom`
)

// note that handleFuncs should read from the reader, not from the Request.Body.
type handleFunc func(*handler, routeHandler, http.ResponseWriter, *http.Request, io.Reader)

type routeHandler struct {
	ignoreTs      bool
	tag           entry.EntryTag
	tg            *timegrinder.TimeGrinder
	maxFuture     time.Duration            // a timestamp from the data further than this past now is not used, 0 is no limit
	minTime       time.Time                // a timestamp from the data at or before this is not used, zero is no floor
	unwindowed    *timegrinder.TimeGrinder // tg without its window, used to report a rejected timestamp, nil to not report
	handler       handleFunc
	auth          authHandler
	pproc         *processors.ProcessorSet
	paramAttacher paramAttacher
	debugPosts    bool
	bufferSize    int
}

type handler struct {
	sync.RWMutex
	igst                  *ingest.IngestMuxer
	lgr                   *log.Logger
	reqSI                 *utils.StatsItem // per request SI
	entSI                 *utils.StatsItem // per entry SI
	bytesSI               *utils.StatsItem // bytes SI
	mp                    map[route]routeHandler
	auth                  map[route]authHandler
	custom                map[route]http.Handler
	healthCheckURL        string
	resolver              atomic.Pointer[clientip.Resolver]
	legacyWarn            *clientip.LegacyWarner
	maxConcurrentRequests int64
	activeRequests        int64
}

func (rh routeHandler) handle(h *handler, w http.ResponseWriter, req *http.Request, rdr io.Reader) {
	if w == nil {
		return
	} else if rdr == nil || h == nil || rh.handler == nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	rh.paramAttacher.process(req)
	rh.handler(h, rh, w, req, rdr)
}

func newHandler(igst *ingest.IngestMuxer, lgr *log.Logger, reqSI, entSI, bytesSI *utils.StatsItem, maxConcurrent int) (h *handler, err error) {
	if igst == nil {
		err = errors.New("nil muxer")
	} else if lgr == nil {
		err = errors.New("nil logger")
	} else {
		h = &handler{
			RWMutex:               sync.RWMutex{},
			mp:                    map[route]routeHandler{},
			auth:                  map[route]authHandler{},
			custom:                map[route]http.Handler{},
			igst:                  igst,
			lgr:                   lgr,
			reqSI:                 reqSI,
			entSI:                 entSI,
			bytesSI:               bytesSI,
			legacyWarn:            clientip.NewLegacyWarner(lgr),
			maxConcurrentRequests: int64(maxConcurrent),
		}
	}
	return
}

func (h *handler) checkConflict(r route) error {
	h.RLock()
	defer h.RUnlock()
	//check heathcheck
	if r.method == http.MethodGet && h.healthCheckURL == r.uri {
		return errors.New("route conflicts with health check URL")
	}
	//check auth
	if _, ok := h.auth[r]; ok {
		return errors.New("route conflicts with authentication URL")
	}
	//check basic handlers
	if _, ok := h.mp[r]; ok {
		return errors.New("route conflicts with ingest URL")
	}
	//check custom handlers
	if _, ok := h.custom[r]; ok {
		return errors.New("route conflicts with custom handler")
	}
	return nil
}

func (h *handler) addHandler(method, pth string, cfg routeHandler) (err error) {
	r := newRoute(method, pth)
	//check if there is a conflict
	if err = h.checkConflict(r); err == nil {
		h.Lock()
		//check heathcheck
		h.mp[r] = cfg
		h.Unlock()
	}
	return
}

func (h *handler) addAuthHandler(method, pth string, ah authHandler) (err error) {
	r := newRoute(method, pth)
	//check if there is a conflict
	if err = h.checkConflict(r); err == nil {
		h.Lock()
		h.auth[r] = ah
		h.Unlock()
	}
	return
}

func (h *handler) addCustomHandler(method, pth string, ah http.Handler) (err error) {
	r := newRoute(method, pth)
	//check if there is a conflict
	if err = h.checkConflict(r); err == nil {
		h.Lock()
		h.custom[r] = ah
		h.Unlock()
	}
	return
}

type ew struct {
}

func (x *ew) Write(b []byte) (int, error) {
	return len(b), nil
}

func drainAndClose(rc io.ReadCloser) {
	io.Copy(&ew{}, rc)
	rc.Close()
}

// optionally add a header telling the client that they are putting a bunch of pressure on the webserver handlers
// basically if we get close to 50% of maximum we will tack on the header letting them know what they have left
// if there isn't enough to care about or if the header object isn't populated, we just leave
// we don't ALWAYS throw the header because under normal circumstances its not with the bandwidth
func addMaxRequestHeadRoom(max, cur int64, hdr http.Header) {
	if hdr == nil || cur < (max/2) {
		// if the header is bad OR we are using less than 50% of the max
		// don't even waste the bandwidth to send the header value
		return
	}
	avail := max - cur
	if avail < 0 {
		avail = 0
	}
	hdr.Add(maxRequestHeadroom, strconv.FormatInt(avail, 10))
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.reqSI.Add(1)

	//check if its just a health check, if so bypass everything and get this done ASAP
	if len(h.healthCheckURL) > 0 && r.Method == http.MethodGet && path.Clean(r.URL.Path) == h.healthCheckURL {
		if h.igst.WillBlock() {
			w.WriteHeader(http.StatusInsufficientStorage)
		}
		drainAndClose(r.Body) // close, we aren't reading this
		w.WriteHeader(http.StatusOK)
		return
	}

	if h.maxConcurrentRequests > 0 {
		//increment active requests
		curr := atomic.AddInt64(&h.activeRequests, 1)
		defer atomic.AddInt64(&h.activeRequests, -1)

		// add header value letting the client know how many outstanding requests are available
		addMaxRequestHeadRoom(h.maxConcurrentRequests, curr, w.Header())

		//check if we are throttling this request because too many are outstanding
		if curr > h.maxConcurrentRequests {
			//too many, shut this down now with minimal processing
			r.Body.Close() // close, we aren't reading this
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
	}
	// we might actually do something with this defer the cleanup
	defer drainAndClose(r.Body)

	// resolve the client once, the auth handlers and request logging read it back from the request
	r, _ = h.attachClient(w, r)

	rdr, err := getReadableBody(r)
	if err != nil {
		h.lgr.Error("failed to get body reader", srcKVs(r, log.KVErr(err))...)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	defer rdr.Close()

	if r.ProtoMajor == 1 {
		//we are in HTTP 1.X, we may need to set keep alives for stupid clients
		w.Header().Add(`Connection`, `Keep-Alive`)
		w.Header().Add(`Keep-Alive`, keepAliveTimeoutHeader)
	}

	rt := route{
		method: r.Method,
		uri:    path.Clean(r.URL.Path),
	}
	h.RLock()
	//check if the request is an authentication request
	if ah, ok := h.auth[rt]; ok && ah != nil {
		h.RUnlock()
		ah.Login(w, r)
		return
	}

	//check if this is a custom handler request
	if ch, ok := h.custom[rt]; ok {
		h.RUnlock()
		if ch == nil {
			//ummm, ok?
			w.WriteHeader(http.StatusInternalServerError)
		} else {
			if h.igst.WillBlock() {
				w.WriteHeader(http.StatusInsufficientStorage)
				return
			}
			ch.ServeHTTP(w, r)
		}
		return
	}

	//not an auth, try the actual post URL
	rh, ok := h.mp[rt]
	h.RUnlock()
	debugout("LOOK UP ROUTE: %s %s %v\n", rt.method, rt.uri, ok)
	if !ok || rh.handler == nil {
		debugout("NO ROUTE\n")
		h.lgr.Info("bad request URL", srcKVs(r, log.KV("url", rt.uri), log.KV("method", r.Method))...)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if rh.auth != nil {
		if err := rh.auth.AuthRequest(r); err != nil {
			h.lgr.Info("access denied", srcKVs(r, log.KV("url", rt.uri), log.KVErr(err))...)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	if h.igst.WillBlock() {
		w.WriteHeader(http.StatusInsufficientStorage)
		return
	}
	rh.handle(h, w, r, rdr)
}

// setTimegrinders sets tg, built by newTG with the window, and the unwindowed copy used to report rejections.
func (rh *routeHandler) setTimegrinders(window timegrinder.TimestampWindow, newTG func(timegrinder.TimestampWindow) (*timegrinder.TimeGrinder, error)) (err error) {
	if rh.tg, err = newTG(window); err != nil || !window.Enabled() {
		rh.unwindowed = rh.tg
		return
	}
	rh.unwindowed, err = newTG(timegrinder.TimestampWindow{})
	return
}

// extractTS pulls a timestamp out of data, one outside of the route's bounds is treated as not found.
// When the route reports them, rejected is the text of a timestamp that the bounds or the window would not take.
func (rh routeHandler) extractTS(data []byte) (ts time.Time, ok bool, rejected string, err error) {
	if rh.tg == nil {
		return
	}
	if rh.unwindowed != nil && rh.unwindowed != rh.tg {
		// look without the window first so that data with no timestamp in it is only scanned once
		if ts, ok, err = rh.unwindowed.Extract(data); err != nil || !ok || (rh.tg.TSWindow.Valid(ts) && rh.inBounds(ts)) {
			return
		}
		// the first timestamp was rejected, the windowed grinder may still find a later one it takes
	}
	if ts, ok, err = rh.tg.Extract(data); err != nil || (!ok && rh.unwindowed == rh.tg) {
		return // with no window, nothing found means nothing was rejected
	} else if ok && rh.inBounds(ts) {
		return
	}
	ok = false
	if rh.unwindowed != nil {
		// this is the first timestamp in the data, with several it may not be the one that was rejected
		if _, _, start, end, hit := rh.unwindowed.DebugMatch(data); hit {
			rejected = string(data[start:min(end, start+hecMaxOriginalTimestamp)])
		}
	}
	return
}

// inBounds reports whether ts is after the route's floor and no further in the future than it allows.
func (rh routeHandler) inBounds(ts time.Time) bool {
	return (rh.minTime.IsZero() || ts.After(rh.minTime)) && (rh.maxFuture == 0 || !ts.After(time.Now().Add(rh.maxFuture)))
}

func (h *handler) handleEntry(cfg routeHandler, b []byte, ip net.IP, tag entry.EntryTag) (err error) {
	var ts entry.Timestamp
	var rejected string
	if cfg.ignoreTs || cfg.tg == nil {
		ts = entry.Now()
	} else {
		var hts time.Time
		var ok bool
		if hts, ok, rejected, err = cfg.extractTS(b); err != nil {
			h.lgr.Warn("catastrophic error from timegrinder", log.KVErr(err))
			ts = entry.Now()
		} else if !ok {
			ts = entry.Now()
		} else {
			ts = entry.FromStandard(hts)
		}
	}
	e := entry.Entry{
		TS:   ts,
		SRC:  ip,
		Tag:  tag,
		Data: b,
	}
	cfg.paramAttacher.attach(&e)
	if rejected != `` {
		e.AddEnumeratedValueEx(hecOriginalTimestampEV, rejected) // a timestamp in the data that we did not use
	}
	debugout("Handling: %+v\n", e)
	if err = cfg.pproc.ProcessContext(&e, exitCtx); err != nil {
		h.lgr.Error("failed to send entry", log.KVErr(err))
		return
	}
	h.entSI.Add(1)
	h.bytesSI.Add(uint64(len(b)))
	return
}

func (h *handler) handleEntryEx(rh routeHandler, ent *entry.Entry) (err error) {
	if ent != nil {
		if err = rh.pproc.ProcessContext(ent, exitCtx); err == nil {
			h.entSI.Add(1)
			h.bytesSI.Add(ent.Size())
		}
	}
	return
}

// getReadableBody checks the encoding header and if this request is gzip compressed
// then we transparently wrap it in a gzip reader
func getReadableBody(r *http.Request) (rc io.ReadCloser, err error) {
	switch r.Header.Get("Content-Encoding") {
	case "GZIP": //because AWS...
		fallthrough
	case "gzip":
		rc, err = gzip.NewReader(r.Body)
	default:
		rc = r.Body
	}
	return
}

type route struct {
	method string
	uri    string
}

func newRoute(method, uri string) route {
	if method == `` {
		method = defaultMethod
	}
	uri = path.Clean(uri)
	return route{
		method: method,
		uri:    uri,
	}
}

func (r route) String() string {
	if r.method == `` {
		return path.Clean(r.uri)
	}
	return r.method + "://" + path.Clean(r.uri)
}

func handleMulti(h *handler, cfg routeHandler, w http.ResponseWriter, r *http.Request, rdr io.Reader) {
	ip := requestIP(r)
	debugout("multhandler\n")

	var entriesCount int
	var byteCount int64
	if cfg.debugPosts {
		now := time.Now()
		defer func() {
			kvs := append(requestKV(w, r),
				log.KV("entries", entriesCount),
				log.KV("ms", time.Since(now).Milliseconds()),
			)
			h.igst.Info("HTTP multiline", kvs...)
		}()
	}
	scanner := bufio.NewScanner(rdr)
	scanner.Buffer(make([]byte, cfg.bufferSize), cfg.bufferSize)

	for scanner.Scan() {
		bts := scanner.Bytes()
		if bts = bytes.TrimSpace(bts); len(bts) == 0 {
			continue
		}
		byteCount += int64(len(bts))
		// we have to do a bytes.Clone on the output because the bufio.Scanner does internal buffer reuse
		if err := h.handleEntry(cfg, bytes.Clone(bts), ip, cfg.tag); err != nil {
			h.lgr.Error("failed to handle entry", srcKVs(r, log.KVErr(err))...)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		entriesCount++
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			err = fmt.Errorf("Buffer-Size (%d) exceeded: %w", cfg.bufferSize, err)
		}
		h.lgr.Warn("failed to handle multiline upload", srcKVs(r, log.KVErr(err))...)
		w.WriteHeader(http.StatusBadRequest)
	}
	w.WriteHeader(http.StatusOK)
}

func handleSingle(h *handler, cfg routeHandler, w http.ResponseWriter, r *http.Request, rdr io.Reader) {
	ip := requestIP(r)
	bodyReadLimit := int64(maxBody + 1)
	//using a limited Reader here makes sense because we are going to be eating the entire HTTP request body as a single entry
	lr := io.LimitedReader{R: rdr, N: bodyReadLimit}

	var entries int
	if cfg.debugPosts {
		now := time.Now()
		defer func() {
			kvs := append(requestKV(w, r),
				log.KV("entries", entries),
				log.KV("ms", time.Since(now).Milliseconds()),
			)
			h.igst.Info("HTTP request", kvs...)
		}()
	}

	b, err := io.ReadAll(&lr)
	if err != nil && err != io.EOF {
		h.lgr.Info("got bad request", srcKVs(r, log.KVErr(err))...)
		w.WriteHeader(http.StatusBadRequest)
		return
	} else if len(b) > maxBody || lr.N == 0 {
		h.lgr.Error("request too large", log.KV("max", maxBody))
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(b) == 0 {
		h.lgr.Info("got an empty post", srcKVs(r)...)
		w.WriteHeader(http.StatusBadRequest)
		return
	} else if err = h.handleEntry(cfg, b, ip, cfg.tag); err != nil {
		h.lgr.Error("failed to handle entry", srcKVs(r, log.KVErr(err))...)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	entries++
	w.WriteHeader(http.StatusOK)
}
