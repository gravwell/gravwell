/*************************************************************************
 * Copyright 2023 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/gravwell/gravwell/v3/ingest"
	"github.com/gravwell/gravwell/v3/ingest/entry"
	"github.com/gravwell/gravwell/v3/timegrinder"
)

const (
	defaultHECUrl       string = `/services/collector`
	defaultLineBreaker  string = "\n"
	defaultHECTokenName string = `Splunk`
)

type hecCompatible struct {
	URL                       string   //override the base URL, defaults to "/services/collector/event"
	Raw_Line_Breaker          string   // character(s) to use as line breakers on the raw endpoint. Default "\n"
	TokenValue                string   `json:"-"` //DO NOT SEND THIS when marshalling
	Token_Value               string   `json:"-"` //DO NOT SEND THIS when marshalling
	Token_Name                string   `json:"-"` // DO NOT SEND THIS, used when overriding the auth token prefix away from "Splunk"
	Routed_Token_Value        []string `json:"-"` // DO NOT SEND THIS when marshalling, used for tag routing based on token
	Tag_Name                  string   //the tag to assign to the request
	Ignore_Timestamps         bool
	Timestamp_Format_Override string //override the timestamp format (only used for raw)
	Ack                       bool
	Max_Size                  int
	Debug_Posts               bool // whether we are going to log on the gravwell tag about posts
	Attach_URL_Parameter      []string
	Tag_Match                 []string
	Preprocessor              []string
}

func (h *hecCompatible) validate(name string) (string, error) {
	if len(h.URL) == 0 {
		h.URL = defaultHECUrl
	}
	p, err := url.Parse(h.URL)
	if err != nil {
		return ``, fmt.Errorf("URL structure is invalid: %v", err)
	}
	if p.Scheme != `` {
		return ``, errors.New("May not specify scheme in listening URL")
	} else if p.Host != `` {
		return ``, errors.New("May not specify host in listening URL")
	}
	pth := p.Path
	if len(h.Tag_Name) == 0 {
		h.Tag_Name = entry.DefaultTagName
	}
	if len(h.Raw_Line_Breaker) == 0 {
		h.Raw_Line_Breaker = defaultLineBreaker
	}
	if ingest.CheckTag(h.Tag_Name) != nil {
		return ``, errors.New("Invalid characters in the \"" + h.Tag_Name + "\"Tag-Name for " + name)
	}
	// deal with the bad format of TokenValue vs Token-Value
	if len(h.TokenValue) == 0 && len(h.Token_Value) != 0 {
		h.TokenValue = h.Token_Value
	}
	if len(h.TokenValue) == 0 && len(h.Routed_Token_Value) == 0 {
		return ``, errors.New("No tokens specified, missing TokenValue and Routed-Token-Value")
	}

	//check the Tag_Match member
	if _, err = h.sourcetypeTagMatchers(); err != nil {
		return ``, fmt.Errorf("HEC-Compatible-Listener %s has invalid Tag-Match %w", name, err)
	}

	if _, err = h.tokenTagMatchers(); err != nil {
		return ``, fmt.Errorf("HEC-Compatible-Listener %s has an invalid tag in Routed-Token-Value: %w", name, err)
	}

	//normalize the path
	h.URL = pth
	return pth, nil
}

type tagMatcher struct {
	Value string
	Tag   string
}

func (h *hecCompatible) sourcetypeTagMatchers() (tags []tagMatcher, err error) {
	if len(h.Tag_Match) == 0 {
		return
	}
	var tm tagMatcher
	//process each of the tag matches
	for i := range h.Tag_Match {
		if tm.Value, tm.Tag, err = extractElementTag(h.Tag_Match[i]); err != nil {
			break
		} else if err = ingest.CheckTag(tm.Tag); err != nil {
			break
		}
		tags = append(tags, tm)
	}
	return
}

func (h *hecCompatible) tokenTagMatchers() (tags []tagMatcher, err error) {
	if len(h.Routed_Token_Value) == 0 {
		return
	}
	var tm tagMatcher
	//process each of the tag matches
	for _, v := range h.Routed_Token_Value {
		if tm.Value, tm.Tag, err = extractElementTag(v); err != nil {
			break
		} else if err = ingest.CheckTag(tm.Tag); err != nil {
			break
		}
		tags = append(tags, tm)
	}
	return
}

func (h *hecCompatible) tags() (tags []string, err error) {
	var stms, ttms []tagMatcher
	if stms, err = h.sourcetypeTagMatchers(); err != nil {
		return
	} else if ttms, err = h.tokenTagMatchers(); err != nil {
		return
	} else if len(stms) == 0 && len(ttms) == 0 && h.Tag_Name == `` {
		//no tags anywhere, just bail
		return
	}
	mp := map[string]bool{}
	//if there is a default tag name, add it, there does not HAVE to be
	if h.Tag_Name != `` {
		tags = []string{h.Tag_Name}
		mp[h.Tag_Name] = true
	}
	//load up the sourcetype overrides
	for _, tm := range stms {
		if _, ok := mp[tm.Tag]; !ok {
			mp[tm.Tag] = true
			tags = append(tags, tm.Tag)
		}
	}

	//load up the token type overrides
	for _, tm := range ttms {
		if _, ok := mp[tm.Tag]; !ok {
			mp[tm.Tag] = true
			tags = append(tags, tm.Tag)
		}
	}

	return
}

func (h *hecCompatible) loadSourcetypeTagRouter(igst *ingest.IngestMuxer) (mp map[string]entry.EntryTag) {
	if igst == nil || len(h.Tag_Match) == 0 {
		return
	}
	if tm, err := h.sourcetypeTagMatchers(); err == nil && len(tm) > 0 {
		mp = make(map[string]entry.EntryTag, len(tm))
		for _, v := range tm {
			if tag, err := igst.NegotiateTag(v.Tag); err == nil {
				mp[v.Value] = tag
			}
		}
	}
	return
}

func (h *hecCompatible) loadTokenTagRouter(igst *ingest.IngestMuxer) (mp map[string]entry.EntryTag) {
	if igst == nil || len(h.Routed_Token_Value) == 0 {
		return
	}
	if tm, err := h.tokenTagMatchers(); err == nil && len(tm) > 0 {
		mp = make(map[string]entry.EntryTag, len(tm))
		for _, v := range tm {
			if tag, err := igst.NegotiateTag(v.Tag); err == nil {
				mp[v.Value] = tag
			}
		}
	}
	return
}

func extractElementTag(v string) (match, tag string, err error) {
	cr := csv.NewReader(strings.NewReader(v))
	cr.Comma = ':'
	cr.TrimLeadingSpace = true
	cr.FieldsPerRecord = 2
	var rec []string
	if rec, err = cr.Read(); err != nil {
		return
	} else if len(rec) != 2 {
		err = fmt.Errorf("Tag-Match specification of %q is invalid", v)
		return
	}
	match, tag = rec[0], rec[1]
	if match == `` {
		err = fmt.Errorf("Tag-Match value %s for %q specification is invalid", match, v)
	} else if tag == `` {
		err = fmt.Errorf("Tag-Match tag name %s for %q specification is invalid", tag, v)
	} else if err = ingest.CheckTag(tag); err != nil {
		err = fmt.Errorf("Tag-Match %q has an invalid tag name %q - %w", v, tag, err)
	}
	return
}

func includeHecListeners(hnd *handler, igst *ingest.IngestMuxer, cfg *cfgType) (err error) {
	for k, v := range cfg.HECListener {
		hh := &hecHandler{
			ackIds: map[string]uint64{},
			hecHealth: hecHealth{
				igst: hnd.igst,
			},
			rawLineBreaker: v.Raw_Line_Breaker,
			name:           k,
			maxSize:        fixupMaxSize(v.Max_Size),
			tagRouter:      v.loadSourcetypeTagRouter(igst),
			tokenRouter:    v.loadTokenTagRouter(igst),
		}
		if hh.timeWindow, err = cfg.GlobalTimestampWindow(); err != nil {
			return fmt.Errorf("TimestampWindow is invalid %w", err)
		}
		hh.bounds = configTSBounds(cfg.Timestamp_Max_Past_Delta, cfg.Timestamp_Max_Future_Delta, hh.timeWindow)
		if hh.auth, err = newHecAuth(v, igst); err != nil {
			return fmt.Errorf("HEC authentication error %w", err)
		}
		hh.hecHealth.auth = hh.auth // give the health handler access to the auth struct pointer too
		var h handleFunc = hh.handle
		var raw handleFunc = hh.handleRaw
		var a authHandler = hh.auth
		if *debugListener == k {
			h = newDebugLoggingHandler(h, DefaultDebugLogger).Handle
			raw = newDebugLoggingHandler(raw, DefaultDebugLogger).Handle
			a = newDebugLoggingAuther(a, DefaultDebugLogger)
		}
		hcfg := routeHandler{
			handler:       h,
			paramAttacher: getAttacher(v.Attach_URL_Parameter),
			auth:          a,
			debugPosts:    v.Debug_Posts,
			bounds:        hh.bounds, // the event and raw payloads get the same bounds as the time field
			rejects:       &tsRejectLog{listener: k},
		}

		if hcfg.tag, err = igst.NegotiateTag(v.Tag_Name); err != nil {
			return fmt.Errorf("failed to pull tag %s %w", v.Tag_Name, err)
		}
		if v.Ignore_Timestamps {
			hcfg.ignoreTs = true
		} else {
			var window timegrinder.TimestampWindow
			window, err = cfg.GlobalTimestampWindow()
			if err != nil {
				return fmt.Errorf("Failed to get global timestamp window %w", err)
			}
			newTG := func(w timegrinder.TimestampWindow) (tg *timegrinder.TimeGrinder, err error) {
				if tg, err = timegrinder.New(timegrinder.Config{TSWindow: w}); err != nil {
					return nil, fmt.Errorf("Failed to create timegrinder %w", err)
				} else if err = cfg.TimeFormat.LoadFormats(tg); err != nil {
					return nil, fmt.Errorf("failed to load custom time formats %w", err)
				}
				if v.Timestamp_Format_Override != `` {
					if err = tg.SetFormatOverride(v.Timestamp_Format_Override); err != nil {
						return nil, fmt.Errorf("Failed to set override timestamp %w", err)
					}
				}
				return
			}
			if err = hcfg.setTimegrinders(hh.bounds.grinderWindow(window), newTG); err != nil {
				return err
			}
		}

		if hcfg.pproc, err = cfg.Preprocessor.ProcessorSet(igst, v.Preprocessor); err != nil {
			return fmt.Errorf("preprocessor construction error %w", err)
		}
		bp := v.URL
		// detect if you're specifying `URL=/services/collector/event` in the old way and handle it sneakily
		if path.Base(bp) == "event" {
			bp = path.Dir(bp)
		}
		//had the main handler for events
		if err = hnd.addHandler(http.MethodPost, bp, hcfg); err != nil {
			return fmt.Errorf("failed to add HEC-Compatible-Listener handler %w", err)
		}
		// the `/event` path just acts like the root
		if err = hnd.addHandler(http.MethodPost, path.Join(bp, `event`), hcfg); err != nil {
			return fmt.Errorf("failed to add HEC-Compatible-Listener handler %w", err)
		}
		// add the other handlers for health, ack, and raw mode
		if err = hnd.addCustomHandler(http.MethodPost, path.Join(bp, `ack`), hh); err != nil {
			return fmt.Errorf("failed to add HEC-Compatible-Listener ACK handler %w", err)
		}
		// add the health handler for a GET on the the base path plus health endoints
		if err = hnd.addCustomHandler(http.MethodGet, path.Join(bp, `health`), &hh.hecHealth); err != nil {
			return fmt.Errorf("failed to add HEC-Compatible-Listener ACK health handler %w", err)
		} else if err = hnd.addCustomHandler(http.MethodGet, path.Join(bp, `health/1.0`), &hh.hecHealth); err != nil {
			return fmt.Errorf("failed to add HEC-Compatible-Listener ACK health handler %w", err)
		}
		// add in the raw handler
		hcfg.handler = raw
		if err = hnd.addHandler(http.MethodPost, path.Join(bp, `raw`), hcfg); err != nil {
			return fmt.Errorf("failed to add HEC-Compatible-Listener handler %w", err)
		}

		debugout("HEC Handler URL %s handling %s\n", v.URL, v.Tag_Name)
	}
	return
}
