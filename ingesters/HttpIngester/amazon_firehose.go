/*************************************************************************
 * Copyright 2018 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/gravwell/gravwell/v3/ingest"
	"github.com/gravwell/gravwell/v3/ingest/entry"
	"github.com/gravwell/gravwell/v3/ingest/log"
	"github.com/gravwell/gravwell/v3/timegrinder"
)

const (
	afhAuthTokenHeader = `X-Amz-Firehose-Access-Key`
)

type afh struct {
	URL               string //override the URL, defaults to "/services/collector/event"
	TokenValue        string `json:"-"` //DO NOT SEND THIS when marshalling
	Tag_Name          string //the tag to assign to the request
	Ignore_Timestamps bool
	Debug_Posts       bool // whether we are going to log on the gravwell tag about posts
	Preprocessor      []string
}

func (v *afh) validate(name string) (string, error) {
	if len(v.URL) == 0 {
		return ``, errors.New("Missing URL")
	}
	p, err := url.Parse(v.URL)
	if err != nil {
		return ``, fmt.Errorf("URL structure is invalid: %v", err)
	}
	if p.Scheme != `` {
		return ``, errors.New("May not specify scheme in listening URL")
	} else if p.Host != `` {
		return ``, errors.New("May not specify host in listening URL")
	}
	pth := p.Path
	if len(v.Tag_Name) == 0 {
		v.Tag_Name = entry.DefaultTagName
	}
	if ingest.CheckTag(v.Tag_Name) != nil {
		return ``, errors.New("Invalid characters in the \"" + v.Tag_Name + "\"Tag-Name for " + name)
	}
	//normalize the path
	v.URL = pth
	return pth, nil
}

type AFHRequest struct {
	RequestId string   `json:"requestId"`
	Timestamp int64    `json:"timestamp"`
	Records   []record `json:"records"`
}

// TS returns the time the request says it was generated at. It has to be inside the bounds b and the timestamp
// window w. Anything else gets NOW, with the provided value handed back in orig so it can be kept on the entries.
// A zero timestamp is a missing one.
func (kr AFHRequest) TS(b tsBounds, w timegrinder.TimestampWindow) (ts time.Time, orig string) {
	if kr.Timestamp == 0 {
		ts = time.Now().UTC()
		return
	}
	ts = time.UnixMilli(kr.Timestamp)
	if !b.valid(ts) || !w.Valid(ts) {
		ts = time.Now().UTC()
		orig = strconv.FormatInt(kr.Timestamp, 10)
	}
	return
}

type record struct {
	Data []byte `json:"data"`
}

type afhHandler struct {
	timeWindow timegrinder.TimestampWindow // applied to the request timestamp, the timegrinder has its own copy
	bounds     tsBounds                    // applied to the request and record timestamps
}

func (ah *afhHandler) handle(h *handler, cfg routeHandler, w http.ResponseWriter, r *http.Request, rdr io.Reader) {
	ip := requestIP(r)
	bodyReadLimit := int64(maxBody + 256)
	lr := io.LimitedReader{R: rdr, N: bodyReadLimit}
	var batch []*entry.Entry

	if cfg.debugPosts {
		now := time.Now()
		defer func() {
			kvs := append(requestKV(w, r),
				log.KV("entries", len(batch)),
				log.KV("ms", time.Since(now).Milliseconds()),
			)
			h.igst.Info("Amazon Firehose Event", kvs...)
		}()
	}

	var kr AFHRequest
	if err := json.NewDecoder(&lr).Decode(&kr); err != nil {
		//check if the request was just too large
		if lr.N == 0 {
			h.lgr.Info("bad request", srcKVs(r, log.KV("max-body", maxBody), log.KVErr(errors.New("request body too large")))...)
		} else {
			h.lgr.Info("bad request", srcKVs(r, log.KVErr(err))...)
		}
		sendAFHError(w, http.StatusBadRequest, ``, nil)
		return
	} else if len(kr.Records) == 0 {
		h.lgr.Info("bad request", srcKVs(r, log.KVErr(errors.New("empty records")))...)
		sendAFHError(w, http.StatusBadRequest, kr.RequestId, errors.New("empty records"))
		return
	}
	// the request timestamp is the fallback for every record, ignoring timestamps means NOW for everything
	var reqTS entry.Timestamp
	var orig string
	if cfg.ignoreTs {
		reqTS = entry.Now()
	} else {
		var ts time.Time
		ts, orig = kr.TS(ah.bounds, ah.timeWindow)
		reqTS = entry.FromStandard(ts)
	}
	batch = make([]*entry.Entry, 0, len(kr.Records))
	for _, r := range kr.Records {
		e := &entry.Entry{
			TS:   reqTS,
			SRC:  ip,
			Tag:  cfg.tag,
			Data: r.Data,
		}
		hts, ok, rejected, err := cfg.extractTS(r.Data)
		if err == nil && ok {
			e.TS = entry.FromStandard(hts)
		}
		if rejected != `` {
			e.AddEnumeratedValueEx(hecOriginalTimestampEV, rejected) // the record timestamp, same name as HEC
			cfg.rejects.note(h.lgr, rejected)
		} else if orig != `` && !ok {
			e.AddEnumeratedValueEx(hecOriginalTimestampEV, orig) // the request timestamp that the entry needed
			cfg.rejects.note(h.lgr, orig)
		}
		batch = append(batch, e)
	}
	if err := cfg.pproc.ProcessBatch(batch); err != nil {
		h.lgr.Error("failed to send entries", log.KVErr(err))
		sendAFHError(w, http.StatusInternalServerError, kr.RequestId, err)
	} else {
		sendAFHOk(w, kr.RequestId)
	}
}

type afhresp struct {
	RequestId string `json:"requestId"`
	Timestamp int64  `json:"timestamp"`
	Message   string `json:"errorMessage,omitempty"`
}

func (k afhresp) send(w http.ResponseWriter, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(k)
}

func sendAFHError(w http.ResponseWriter, code int, id string, err error) {
	r := afhresp{
		RequestId: id,
		Timestamp: time.Now().UTC().UnixMilli(),
	}
	if err != nil {
		r.Message = err.Error()
	}
	r.send(w, code)
}

func sendAFHOk(w http.ResponseWriter, id string) {
	r := afhresp{
		RequestId: id,
		Timestamp: time.Now().UTC().UnixMilli(),
	}
	r.send(w, http.StatusOK)
}

func includeAFHListeners(hnd *handler, igst *ingest.IngestMuxer, cfg *cfgType, lgr *log.Logger) (err error) {
	for k, v := range cfg.AFHListener {
		ah := &afhHandler{}
		if ah.timeWindow, err = cfg.GlobalTimestampWindow(); err != nil {
			return fmt.Errorf("TimestampWindow is invalid %w", err)
		}
		ah.bounds = configTSBounds(cfg.Timestamp_Max_Past_Delta, cfg.Timestamp_Max_Future_Delta, ah.timeWindow)
		hcfg := routeHandler{
			handler:    ah.handle,
			debugPosts: v.Debug_Posts,
			bounds:     ah.bounds, // record timestamps get the same bounds as the request timestamp
			rejects:    &tsRejectLog{listener: k},
		}
		if hcfg.tag, err = igst.NegotiateTag(v.Tag_Name); err != nil {
			return fmt.Errorf("failed to pull tag %s %w", v.Tag_Name, err)
		}
		if v.Ignore_Timestamps {
			hcfg.ignoreTs = true
		} else {
			newTG := func(w timegrinder.TimestampWindow) (tg *timegrinder.TimeGrinder, err error) {
				if tg, err = timegrinder.New(timegrinder.Config{TSWindow: w}); err != nil {
					return nil, fmt.Errorf("Failed to create timegrinder %w", err)
				} else if err = cfg.TimeFormat.LoadFormats(tg); err != nil {
					return nil, fmt.Errorf("failed to load custom time formats %w", err)
				}
				return
			}
			if err = hcfg.setTimegrinders(ah.bounds.grinderWindow(ah.timeWindow), newTG); err != nil {
				return err
			}
		}

		if hcfg.pproc, err = cfg.Preprocessor.ProcessorSet(igst, v.Preprocessor); err != nil {
			return fmt.Errorf("preprocessor construction error %w", err)
		}
		if hcfg.auth, err = newPresharedHeaderTokenHandler(afhAuthTokenHeader, v.TokenValue, lgr); err != nil {
			return fmt.Errorf("failed to generate Amazon Firehose auth %w", err)
		}
		if *debugListener == k {
			hcfg.handler = newDebugLoggingHandler(hcfg.handler, DefaultDebugLogger).Handle
			hcfg.auth = newDebugLoggingAuther(hcfg.auth, DefaultDebugLogger)
		}
		if err = hnd.addHandler(http.MethodPost, v.URL, hcfg); err != nil {
			return fmt.Errorf("failed to add handler for %q %w", v.URL, err)
		}
		debugout("AFH Handler URL %s handling %s\n", v.URL, v.Tag_Name)
	}
	return
}
