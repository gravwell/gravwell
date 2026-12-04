/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gravwell/gravwell/v4/ingest/entry"
	"github.com/gravwell/gravwell/v4/ingest/log"
	"github.com/gravwell/gravwell/v4/ingest/processors"
	"github.com/gravwell/gravwell/v4/timegrinder"
	"github.com/stretchr/testify/require"
)

// hecRefTime is 2023-11-14T22:13:20.5Z, the reference used for the in-range cases
var hecRefTime = time.Unix(1700000000, 500000000).UTC()

// requireNow checks that a timestamp was set to the current time rather than derived from the input
func requireNow(t *testing.T, ts time.Time, msg string) {
	t.Helper()
	require.WithinDuration(t, time.Now(), ts, 10*time.Second, msg)
}

// requireOriginalTimestamp checks that the entry carries the timestamp it was handed as an enumerated value
func requireOriginalTimestamp(t *testing.T, e *entry.Entry, want string) {
	t.Helper()
	v, ok := e.GetEnumeratedValue(hecOriginalTimestampEV)
	require.True(t, ok, "missing %s for %s", hecOriginalTimestampEV, want)
	require.Equal(t, want, v)
}

func requireNoOriginalTimestamp(t *testing.T, e *entry.Entry) {
	t.Helper()
	_, ok := e.GetEnumeratedValue(hecOriginalTimestampEV)
	require.False(t, ok, "unexpected %s", hecOriginalTimestampEV)
}

func decodeHecTime(t *testing.T, tv string) (custTime, error) {
	t.Helper()
	var hev hecEvent
	err := json.Unmarshal([]byte(`{"event":"x","time":`+tv+`}`), &hev)
	return hev.TS, err
}

func TestHecTimeInRange(t *testing.T) {
	soon := time.Now().Add(hecMaxFuture - time.Minute).Truncate(time.Second).UTC()
	tests := []struct {
		name string
		tv   string
		want time.Time
		// tol covers the float64 precision lost on the sub-second part
		tol time.Duration
	}{
		{name: "seconds", tv: `1700000000.5`, want: hecRefTime, tol: time.Microsecond},
		{name: "seconds as string", tv: `"1700000000.5"`, want: hecRefTime, tol: time.Microsecond},
		{name: "whole seconds", tv: `1700000000`, want: hecRefTime.Truncate(time.Second)},
		{name: "milliseconds", tv: `1700000000500`, want: hecRefTime, tol: time.Microsecond},
		{name: "microseconds", tv: `1700000000500000`, want: hecRefTime, tol: time.Microsecond},
		{name: "nanoseconds", tv: `1700000000500000000`, want: hecRefTime, tol: time.Microsecond},
		{name: "nanoseconds as string", tv: `"1700000000500000000"`, want: hecRefTime, tol: time.Microsecond},
		{name: "lowest nanoseconds we keep", tv: `1000000000000000000`, want: time.Unix(1000000000, 0)},
		{name: "rfc3339", tv: `"2023-11-14T22:13:20.5Z"`, want: hecRefTime},
		{name: "rfc3339 with offset", tv: `"2023-11-14T15:13:20.5-07:00"`, want: hecRefTime},
		{name: "lowest value we keep", tv: `1000`, want: time.Unix(1000, 0)},
		{name: "just under a day ahead", tv: strconv.FormatInt(soon.Unix(), 10), want: soon},
		{name: "just under a day ahead in nanoseconds", tv: strconv.FormatInt(soon.UnixNano(), 10), want: soon, tol: time.Microsecond},
		{name: "rfc3339 just under a day ahead", tv: `"` + soon.Format(time.RFC3339) + `"`, want: soon},
		{name: "rfc3339 first second after the unix epoch", tv: `"1970-01-01T00:00:01Z"`, want: time.Unix(1, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct, err := decodeHecTime(t, tt.tv)
			require.NoError(t, err)
			require.WithinDuration(t, tt.want, ct.ts, tt.tol)
			require.Empty(t, ct.orig, "a usable timestamp should not be marked as overridden")
			require.Positive(t, entry.FromStandard(ct.ts).Sec)
		})
	}
}

func TestHecTimeOutOfRangeIsNow(t *testing.T) {
	tests := []struct {
		name string
		tv   string
	}{
		// low values, existing behavior
		{name: "zero", tv: `0`},
		{name: "low value", tv: `999`},
		// negative values
		{name: "negative", tv: `-1`},
		{name: "negative seconds", tv: `-1700000000`},
		{name: "negative as string", tv: `"-1700000000"`},
		{name: "negative beyond int64", tv: `-1e30`},
		{name: "negative beyond float64", tv: `-1e999`},
		{name: "negative Inf", tv: `"-Inf"`},
		// nanoseconds before 2001-09-09, which could as well be microseconds far in the future
		{name: "just into the nanosecond range", tv: `10000000000000002`}, // 1e16+1 rounds to 1e16 as a float64
		{name: "year 2300 in microseconds", tv: `10413792000000000`},
		{name: "just under 1e18", tv: `999999999999999872`}, // the largest float64 under 1e18
		// past the end of year 9999, the future limit itself is up to the handler
		{name: "after year 9999 in nanoseconds", tv: `253402300800000000000`},
		{name: "far future but still inside an int64", tv: `2.6e26`},
		// beyond what an int64 can hold once scaled to seconds
		{name: "beyond int64", tv: `1e30`},
		{name: "just beyond int64", tv: `9.3e27`},
		{name: "beyond int64 as string", tv: `"1e30"`},
		{name: "beyond int64 with padding", tv: `" 1e30 "`},
		{name: "huge float", tv: `1e300`},
		{name: "beyond float64", tv: `1e999`},
		{name: "hex float", tv: `"0x1p100"`},
		// non-finite values can only arrive as strings
		{name: "NaN", tv: `"NaN"`},
		{name: "lowercase nan", tv: `"nan"`},
		{name: "Inf", tv: `"Inf"`},
		{name: "positive Inf", tv: `"+Inf"`},
		{name: "Infinity", tv: `"Infinity"`},
		// the string format
		{name: "rfc3339 year zero", tv: `"0000-01-01T00:00:00Z"`},
		{name: "rfc3339 end of year zero", tv: `"0000-12-31T23:59:59Z"`},
		{name: "rfc3339 year zero by offset", tv: `"0001-01-01T00:00:00+01:00"`},
		{name: "rfc3339 just after the zero time", tv: `"0001-01-01T00:00:00.5Z"`},
		{name: "rfc3339 before the unix epoch", tv: `"1960-06-15T12:00:00Z"`},
		{name: "rfc3339 last second before the unix epoch", tv: `"1969-12-31T23:59:59Z"`},
		{name: "rfc3339 unix epoch", tv: `"1970-01-01T00:00:00Z"`},
		{name: "rfc3339 unix epoch by offset", tv: `"1970-01-01T01:00:00+01:00"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct, err := decodeHecTime(t, tt.tv)
			require.NoError(t, err)
			requireNow(t, ct.ts, "expected the current time")
			require.Equal(t, strings.Trim(tt.tv, `" `), ct.orig, "the provided value should be kept")
			require.Positive(t, entry.FromStandard(ct.ts).Sec)
		})
	}
}

// TestHecTimeFutureIsLeftToTheHandler checks that the parser takes future times as they are, the handler
// holds them to the future limit because that depends on the configured timestamp window.
func TestHecTimeFutureIsLeftToTheHandler(t *testing.T) {
	late := time.Now().Add(hecMaxFuture + time.Minute).UTC().Truncate(time.Second)
	for _, tc := range []struct {
		tv   string
		want time.Time
	}{
		{strconv.FormatInt(late.Unix(), 10), late},
		{strconv.FormatInt(late.UnixNano(), 10), late},
		{`"` + late.Format(time.RFC3339) + `"`, late},
		{`2524608000`, time.Date(2050, time.January, 1, 0, 0, 0, 0, time.UTC)},
		{`9999999999`, time.Unix(9999999999, 0)},
		{`"9999-12-31T23:59:59Z"`, hecMaxParsed},
	} {
		ct, err := decodeHecTime(t, tc.tv)
		require.NoError(t, err, tc.tv)
		require.WithinDuration(t, tc.want, ct.ts, time.Microsecond, tc.tv)
		require.Empty(t, ct.orig, tc.tv)
	}
}

// TestHecTimeOriginalIsBounded makes sure we do not hang on to an arbitrarily long value
func TestHecTimeOriginalIsBounded(t *testing.T) {
	long := `1` + strings.Repeat(`0`, 4096)
	ct, err := decodeHecTime(t, long)
	require.NoError(t, err)
	requireNow(t, ct.ts, "expected the current time")
	require.Equal(t, long[:hecMaxOriginalTimestamp], ct.orig)
}

func TestHecTimeMissing(t *testing.T) {
	for _, tv := range []string{`null`, `""`, `" "`, `"0001-01-01T00:00:00Z"`} {
		ct, err := decodeHecTime(t, tv)
		require.NoError(t, err, tv)
		require.True(t, ct.ts.IsZero(), "%s should leave the time unset", tv)
		require.Empty(t, ct.orig, tv)
	}
	// no time field at all
	var hev hecEvent
	require.NoError(t, json.Unmarshal([]byte(`{"event":"x"}`), &hev))
	require.True(t, hev.TS.ts.IsZero())
	require.Empty(t, hev.TS.orig)
}

func TestHecTimeInvalid(t *testing.T) {
	for _, tv := range []string{`true`, `"abc"`, `"+NaN"`, `{}`, `[]`} {
		_, err := decodeHecTime(t, tv)
		require.Error(t, err, tv)
	}
}

// captureWriter is a processor set writer that keeps what it is handed
type captureWriter struct {
	sync.Mutex
	ents []*entry.Entry
}

func (c *captureWriter) WriteEntry(e *entry.Entry) error {
	c.Lock()
	c.ents = append(c.ents, e)
	c.Unlock()
	return nil
}

func (c *captureWriter) WriteEntryContext(_ context.Context, e *entry.Entry) error {
	return c.WriteEntry(e)
}

func (c *captureWriter) WriteBatch(ents []*entry.Entry) error {
	c.Lock()
	c.ents = append(c.ents, ents...)
	c.Unlock()
	return nil
}

func (c *captureWriter) WriteBatchContext(_ context.Context, ents []*entry.Entry) error {
	return c.WriteBatch(ents)
}

func newTestHecHandler(window timegrinder.TimestampWindow) *hecHandler {
	return &hecHandler{
		name:       "test",
		auth:       &hecAuthHandler{defToken: "token", tokenNameOverride: defaultHECTokenName},
		ackIds:     map[string]uint64{},
		maxSize:    defaultMaxHECEventSize,
		timeWindow: window,
		bounds:     newTSBounds(window),
	}
}

// postHec runs a request body through the HEC event handler and hands back the response and the entries that came out.
// The route configuration is used as given, other than the handler and the processor set.
func postHec(t *testing.T, hndlr *handler, hh *hecHandler, cfg routeHandler, body string) (*httptest.ResponseRecorder, []*entry.Entry) {
	t.Helper()
	cw := &captureWriter{}
	cfg.handler = hh.handle
	cfg.pproc = processors.NewProcessorSet(cw)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/services/collector/event", nil)
	hh.handle(hndlr, cfg, w, r, strings.NewReader(body))
	return w, cw.ents
}

// TestHecHandlerTimestamps runs events through the HEC handler with the default
// configuration (no timestamp window) and checks the timestamp on what comes out.
func TestHecHandlerTimestamps(t *testing.T) {
	hndlr := newTestHandler(t, newTestMuxer(t))
	hh := newTestHecHandler(timegrinder.TimestampWindow{})
	tg, err := timegrinder.New(timegrinder.Config{})
	require.NoError(t, err)
	cfg := routeHandler{tg: tg, unwindowed: tg, bounds: newTSBounds(timegrinder.TimestampWindow{})}
	// an hour ago with half a second, inside the default bounds
	recent := time.Now().Add(-time.Hour).Truncate(time.Second).Add(500 * time.Millisecond).UTC()
	recentSecs := strconv.FormatInt(recent.Unix(), 10) + ".5"
	recentRFC := recent.Format(time.RFC3339Nano)

	t.Run("in range timestamp is kept", func(t *testing.T) {
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":`+recentSecs+`}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		require.WithinDuration(t, recent, ents[0].TS.StandardTime(), time.Microsecond)
		requireNoOriginalTimestamp(t, ents[0])
	})

	t.Run("out of range timestamps become now", func(t *testing.T) {
		times := []string{`1e30`, `1e300`, `"1e30"`, `"NaN"`, `"+Inf"`, `2.6e26`, `2524608000`,
			`0`, `-1`, `-1e30`, `"-Inf"`,
			`"0000-01-01T00:00:00Z"`, `"1960-06-15T12:00:00Z"`, `"1970-01-01T00:00:00Z"`, `"9999-12-31T23:59:59Z"`}
		var sb strings.Builder
		for _, tv := range times {
			sb.WriteString(`{"event":"x","time":` + tv + `}`)
		}
		w, ents := postHec(t, hndlr, hh, cfg, sb.String())
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, len(times))
		for i, e := range ents {
			require.Positive(t, e.TS.Sec, times[i])
			requireNow(t, e.TS.StandardTime(), times[i])
			requireOriginalTimestamp(t, e, strings.Trim(times[i], `"`))
		}
	})

	t.Run("more than a day ahead is now", func(t *testing.T) {
		late := time.Now().Add(hecMaxFuture + time.Minute).UTC()
		times := []string{strconv.FormatInt(late.Unix(), 10), strconv.FormatInt(late.UnixMilli(), 10),
			strconv.FormatInt(late.UnixMicro(), 10), strconv.FormatInt(late.UnixNano(), 10),
			`"` + late.Format(time.RFC3339) + `"`, `9999999999`, `"2050-01-01T00:00:00Z"`}
		var sb strings.Builder
		for _, tv := range times {
			sb.WriteString(`{"event":"x","time":` + tv + `}`)
		}
		w, ents := postHec(t, hndlr, hh, cfg, sb.String())
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, len(times))
		for i, e := range ents {
			requireNow(t, e.TS.StandardTime(), times[i])
			requireOriginalTimestamp(t, e, strings.Trim(times[i], `"`))
		}
	})

	t.Run("one bad timestamp does not disturb the rest of the request", func(t *testing.T) {
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":`+recentSecs+`}{"event":"b","time":1e30}{"event":"c","time":`+recentSecs+`}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 3)
		require.WithinDuration(t, recent, ents[0].TS.StandardTime(), time.Microsecond)
		requireNoOriginalTimestamp(t, ents[0])
		requireNow(t, ents[1].TS.StandardTime(), "second event")
		requireOriginalTimestamp(t, ents[1], `1e30`)
		require.WithinDuration(t, recent, ents[2].TS.StandardTime(), time.Microsecond)
		requireNoOriginalTimestamp(t, ents[2])
	})

	t.Run("negative timestamp does not abort the request", func(t *testing.T) {
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":`+recentSecs+`}{"event":"b","time":-1}{"event":"c","time":`+recentSecs+`}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 3)
		require.WithinDuration(t, recent, ents[0].TS.StandardTime(), time.Microsecond)
		requireNow(t, ents[1].TS.StandardTime(), "second event")
		require.Positive(t, ents[1].TS.Sec)
		requireOriginalTimestamp(t, ents[1], `-1`)
		require.WithinDuration(t, recent, ents[2].TS.StandardTime(), time.Microsecond)
	})

	t.Run("missing time comes from the event", func(t *testing.T) {
		for _, body := range []string{
			`{"event":"` + recentRFC + ` hello"}`,
			`{"event":"` + recentRFC + ` hello","time":null}`,
			`{"event":"` + recentRFC + ` hello","time":""}`,
			`{"event":"` + recentRFC + ` hello","time":"0001-01-01T00:00:00Z"}`,
		} {
			w, ents := postHec(t, hndlr, hh, cfg, body)
			require.Equal(t, http.StatusOK, w.Code, body)
			require.Len(t, ents, 1, body)
			require.WithinDuration(t, recent, ents[0].TS.StandardTime(), time.Microsecond, body)
			requireNoOriginalTimestamp(t, ents[0])
		}
	})

	t.Run("missing time with nothing in the event is now", func(t *testing.T) {
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"hello with no timestamp"}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		requireNow(t, ents[0].TS.StandardTime(), "no timestamp anywhere")
		requireNoOriginalTimestamp(t, ents[0])
	})

	t.Run("missing time with an event timestamp over a day ahead is now", func(t *testing.T) {
		late := time.Now().Add(hecMaxFuture + time.Minute).UTC().Format(time.RFC3339)
		for _, tc := range []struct{ body, orig string }{
			{`{"event":"9999-12-31T23:59:59Z hello"}`, `9999-12-31T23:59:59Z`},
			{`{"event":"` + late + ` hello"}`, late},
			{`{"event":"9999-12-31T23:59:59Z hello","time":null}`, `9999-12-31T23:59:59Z`},
		} {
			w, ents := postHec(t, hndlr, hh, cfg, tc.body)
			require.Equal(t, http.StatusOK, w.Code, tc.body)
			require.Len(t, ents, 1, tc.body)
			requireNow(t, ents[0].TS.StandardTime(), tc.body)
			requireOriginalTimestamp(t, ents[0], tc.orig)
		}
	})

	t.Run("missing time with an event timestamp at or before the unix epoch is now", func(t *testing.T) {
		for _, tc := range []string{`1960-06-15T12:00:00Z`, `1969-12-31T23:59:59Z`, `1970-01-01T00:00:00Z`} {
			w, ents := postHec(t, hndlr, hh, cfg, `{"event":"`+tc+` hello"}`)
			require.Equal(t, http.StatusOK, w.Code, tc)
			require.Len(t, ents, 1, tc)
			requireNow(t, ents[0].TS.StandardTime(), tc)
			requireOriginalTimestamp(t, ents[0], tc)
		}
	})

	t.Run("more than a year ago is now", func(t *testing.T) {
		tooOld := time.Now().Add(-366 * 24 * time.Hour).UTC().Truncate(time.Second)
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":`+strconv.FormatInt(tooOld.Unix(), 10)+`}`+
			`{"event":"`+tooOld.Format(time.RFC3339)+` b"}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		requireNow(t, ents[0].TS.StandardTime(), "time field")
		requireOriginalTimestamp(t, ents[0], strconv.FormatInt(tooOld.Unix(), 10))
		requireNow(t, ents[1].TS.StandardTime(), "event timestamp")
		requireOriginalTimestamp(t, ents[1], tooOld.Format(time.RFC3339))
	})

	t.Run("just under a year ago is kept", func(t *testing.T) {
		old := time.Now().Add(-364 * 24 * time.Hour).UTC().Truncate(time.Second)
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":`+strconv.FormatInt(old.Unix(), 10)+`}`+
			`{"event":"`+old.Format(time.RFC3339)+` b"}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		for _, e := range ents {
			require.WithinDuration(t, old, e.TS.StandardTime(), 0)
			requireNoOriginalTimestamp(t, e)
		}
	})

	t.Run("missing time with an event timestamp just under a day ahead is kept", func(t *testing.T) {
		soon := time.Now().Add(hecMaxFuture - time.Minute).UTC().Truncate(time.Second)
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"`+soon.Format(time.RFC3339)+` hello"}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		require.WithinDuration(t, soon, ents[0].TS.StandardTime(), 0)
		requireNoOriginalTimestamp(t, ents[0])
	})

	t.Run("an unusable time does not fall back to the event", func(t *testing.T) {
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"`+recentRFC+` hello","time":1e30}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		requireNow(t, ents[0].TS.StandardTime(), "unusable time")
		requireOriginalTimestamp(t, ents[0], `1e30`)
	})
}

// TestHecHandlerIgnoreTimestamps checks that nothing in the request sets the timestamp when timestamps are ignored.
func TestHecHandlerIgnoreTimestamps(t *testing.T) {
	hndlr := newTestHandler(t, newTestMuxer(t))
	hh := newTestHecHandler(timegrinder.TimestampWindow{MaxPastDelta: time.Hour})
	cfg := routeHandler{ignoreTs: true, bounds: newTSBounds(timegrinder.TimestampWindow{})}

	w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":1700000000.5}{"event":"b","time":1e30}`+
		`{"event":"2023-11-14T22:13:20.5Z hello"}{"event":"9999-12-31T23:59:59Z hello"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, ents, 4)
	for _, e := range ents {
		requireNow(t, e.TS.StandardTime(), string(e.Data))
		// the time was never going to be used, so there is nothing to report
		requireNoOriginalTimestamp(t, e)
	}
}

// TestHecHandlerTimestampWindow checks the handler with a timestamp window configured.
func TestHecHandlerTimestampWindow(t *testing.T) {
	hndlr := newTestHandler(t, newTestMuxer(t))
	window := timegrinder.TimestampWindow{MaxPastDelta: time.Hour, MaxFutureDelta: time.Hour}
	hh := newTestHecHandler(window)
	cfg := routeHandler{bounds: newTSBounds(window)}
	require.NoError(t, cfg.setTimegrinders(window, newTestTG))

	t.Run("inside the window is kept", func(t *testing.T) {
		recent := time.Now().Add(-time.Minute).Truncate(time.Second)
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":`+strconv.FormatInt(recent.Unix(), 10)+`}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		require.WithinDuration(t, recent, ents[0].TS.StandardTime(), 0)
		requireNoOriginalTimestamp(t, ents[0])
	})

	t.Run("outside the window is now", func(t *testing.T) {
		future := time.Now().Add(48 * time.Hour).Unix()
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":1700000000.5}{"event":"b","time":`+strconv.FormatInt(future, 10)+`}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		requireNow(t, ents[0].TS.StandardTime(), "too far in the past")
		requireNow(t, ents[1].TS.StandardTime(), "too far in the future")
		// the window replaced them, so what was provided is kept
		requireOriginalTimestamp(t, ents[0], `1700000000.5`)
		requireOriginalTimestamp(t, ents[1], strconv.FormatInt(future, 10))
	})

	t.Run("outside the window in the string format is now", func(t *testing.T) {
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":"2023-11-14T22:13:20.5Z"}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		requireNow(t, ents[0].TS.StandardTime(), "too far in the past")
		requireOriginalTimestamp(t, ents[0], `2023-11-14T22:13:20.5Z`)
	})

	t.Run("a payload timestamp outside the window is now and kept", func(t *testing.T) {
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"2023-11-14T22:13:20.5Z hello"}{"event":"no timestamp"}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		requireNow(t, ents[0].TS.StandardTime(), "payload outside the window")
		requireOriginalTimestamp(t, ents[0], `2023-11-14T22:13:20.5Z`)
		// nothing in the payload, nothing was rejected
		requireNow(t, ents[1].TS.StandardTime(), "no timestamp")
		requireNoOriginalTimestamp(t, ents[1])
	})

	t.Run("a payload timestamp inside the window is kept", func(t *testing.T) {
		recent := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"`+recent.Format(time.RFC3339)+` hello"}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		require.WithinDuration(t, recent, ents[0].TS.StandardTime(), 0)
		requireNoOriginalTimestamp(t, ents[0])
	})

	t.Run("out of range is still now", func(t *testing.T) {
		w, ents := postHec(t, hndlr, hh, cfg, `{"event":"a","time":1e30}{"event":"b","time":-1}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		for _, e := range ents {
			require.Positive(t, e.TS.Sec)
			requireNow(t, e.TS.StandardTime(), string(e.Data))
		}
		requireOriginalTimestamp(t, ents[0], `1e30`)
		requireOriginalTimestamp(t, ents[1], `-1`)
	})
}

// TestHecConfiguredRoutesCapPayloadTimestamps loads a HEC listener the way the ingester does and checks that a
// timestamp in the payload more than a day ahead is not used, and is kept, on the event and the raw endpoint.
func TestHecConfiguredRoutesCapPayloadTimestamps(t *testing.T) {
	for _, window := range []bool{false, true} {
		t.Run(map[bool]string{false: "no window", true: "window"}[window], func(t *testing.T) {
			testHecConfiguredRoutesCapPayloadTimestamps(t, window)
		})
	}
}

func testHecConfiguredRoutesCapPayloadTimestamps(t *testing.T, window bool) {
	cfg := newTestConfig(t, "", nil)
	if window {
		cfg.Timestamp_Max_Past_Delta = "876000h"
		cfg.Timestamp_Max_Future_Delta = "1h"
	}
	cfg.HECListener = map[string]*hecCompatible{
		"hec": {URL: defaultHECUrl, TokenValue: "token", Tag_Name: "hec"},
	}
	hndlr := newTestHandler(t, newTestMuxer(t))
	require.NoError(t, hndlr.loadConfig(cfg))

	post := func(t *testing.T, uri, body string) []*entry.Entry {
		t.Helper()
		return postHecRoute(t, hndlr, uri, body)
	}
	kept := time.Date(2001, time.February, 3, 4, 5, 6, 0, time.UTC)
	// 2001 is past the default one-year limit, the window in this test widens it enough to keep it
	requireOld := func(t *testing.T, e *entry.Entry) {
		t.Helper()
		if window {
			require.WithinDuration(t, kept, e.TS.StandardTime(), 0)
			requireNoOriginalTimestamp(t, e)
		} else {
			requireNow(t, e.TS.StandardTime(), "more than a year ago")
			requireOriginalTimestamp(t, e, `2001-02-03T04:05:06Z`)
		}
	}

	t.Run("event", func(t *testing.T) {
		ents := post(t, "/services/collector/event",
			`{"event":"9999-12-31T23:59:59Z far future"}{"event":"2001-02-03T04:05:06Z old"}{"event":"1960-06-15T12:00:00Z pre epoch"}`)
		require.Len(t, ents, 3)
		requireNow(t, ents[0].TS.StandardTime(), "far future event")
		requireOriginalTimestamp(t, ents[0], `9999-12-31T23:59:59Z`)
		requireOld(t, ents[1])
		requireNow(t, ents[2].TS.StandardTime(), "pre epoch event")
		requireOriginalTimestamp(t, ents[2], `1960-06-15T12:00:00Z`)
	})

	t.Run("raw", func(t *testing.T) {
		ents := post(t, "/services/collector/raw",
			"9999-12-31T23:59:59Z far future\n2001-02-03T04:05:06Z old\n1960-06-15T12:00:00Z pre epoch\n")
		require.Len(t, ents, 3)
		requireNow(t, ents[0].TS.StandardTime(), "far future line")
		requireOriginalTimestamp(t, ents[0], `9999-12-31T23:59:59Z`)
		requireOld(t, ents[1])
		requireNow(t, ents[2].TS.StandardTime(), "pre epoch line")
		requireOriginalTimestamp(t, ents[2], `1960-06-15T12:00:00Z`)
	})
}

// TestExtractTS checks the limit and rejection reporting, and that a route with neither, which is every plain
// listener, is left alone.
func TestExtractTS(t *testing.T) {
	tg, err := timegrinder.New(timegrinder.Config{})
	require.NoError(t, err)
	var windowed routeHandler
	require.NoError(t, windowed.setTimegrinders(timegrinder.TimestampWindow{MaxPastDelta: time.Hour}, newTestTG))
	data := []byte("9999-12-31T23:59:59Z far future")
	want := time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)

	ts, ok, rejected, err := routeHandler{tg: tg}.extractTS(data)
	require.NoError(t, err)
	require.True(t, ok)
	require.WithinDuration(t, want, ts, 0)
	require.Empty(t, rejected)

	// the limit without reporting
	_, ok, rejected, err = routeHandler{tg: tg, bounds: tsBounds{maxFuture: hecMaxFuture}}.extractTS(data)
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, rejected)

	// the limit with reporting
	_, ok, rejected, err = routeHandler{tg: tg, unwindowed: tg, bounds: tsBounds{maxFuture: hecMaxFuture}}.extractTS(data)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, `9999-12-31T23:59:59Z`, rejected)

	// the floor, with and without bounds
	preEpoch := []byte("1960-06-15T12:00:00Z pre epoch")
	ts, ok, rejected, err = routeHandler{tg: tg}.extractTS(preEpoch)
	require.NoError(t, err)
	require.True(t, ok, "a route with no bounds, like a plain listener, keeps it")
	require.WithinDuration(t, time.Date(1960, time.June, 15, 12, 0, 0, 0, time.UTC), ts, 0)
	require.Empty(t, rejected)
	_, ok, rejected, err = routeHandler{tg: tg, unwindowed: tg, bounds: tsBounds{epochFloor: true}}.extractTS(preEpoch)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, `1960-06-15T12:00:00Z`, rejected)

	// a route built by hand still holds to the window of its grinder
	old := []byte("2001-02-03T04:05:06Z old")
	_, ok, rejected, err = routeHandler{tg: windowed.tg, unwindowed: tg}.extractTS(old)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, `2001-02-03T04:05:06Z`, rejected)

	// the window with and without reporting
	_, ok, rejected, err = routeHandler{tg: windowed.tg}.extractTS(old)
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, rejected)
	_, ok, rejected, err = windowed.extractTS(old)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, `2001-02-03T04:05:06Z`, rejected)

	// a timestamp the window takes is used, even when an earlier one in the data is rejected
	recent := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	for _, d := range []string{recent.Format(time.RFC3339) + " recent", "2001-02-03T04:05:06Z old then " + recent.Format(time.RFC3339)} {
		ts, ok, rejected, err = windowed.extractTS([]byte(d))
		require.NoError(t, err, d)
		require.True(t, ok, d)
		require.WithinDuration(t, recent, ts, 0, d)
		require.Empty(t, rejected, d)
	}

	// nothing to find is nothing rejected
	for _, rh := range []routeHandler{{tg: tg, unwindowed: tg, bounds: tsBounds{maxFuture: hecMaxFuture}}, windowed} {
		_, ok, rejected, err = rh.extractTS([]byte("no timestamp here"))
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, rejected)
	}

	// no timegrinder at all is simply nothing found
	_, ok, rejected, err = routeHandler{bounds: tsBounds{maxFuture: hecMaxFuture}}.extractTS(data)
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, rejected)
}

// postHecRoute sends a body through a route configured by loadConfig and hands back what would have been ingested.
func postHecRoute(t *testing.T, hndlr *handler, uri, body string) []*entry.Entry {
	t.Helper()
	hndlr.RLock()
	rh, ok := hndlr.mp[newRoute(http.MethodPost, uri)]
	hndlr.RUnlock()
	require.True(t, ok, "route %s is missing", uri)
	cw := &captureWriter{}
	rh.pproc = processors.NewProcessorSet(cw)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, uri, nil)
	rh.handler(hndlr, rh, w, r, strings.NewReader(body))
	require.Equal(t, http.StatusOK, w.Code, body)
	return cw.ents
}

// TestHecWideFutureWindow checks that a configured future delta over a day raises the future limit, on the time
// field and on the payload, and that it still holds beyond the window.
func TestHecWideFutureWindow(t *testing.T) {
	cfg := newTestConfig(t, "", nil)
	cfg.Timestamp_Max_Future_Delta = "48h"
	cfg.HECListener = map[string]*hecCompatible{
		"hec": {URL: defaultHECUrl, TokenValue: "token", Tag_Name: "hec"},
	}
	hndlr := newTestHandler(t, newTestMuxer(t))
	require.NoError(t, hndlr.loadConfig(cfg))

	inside := time.Now().Add(30 * time.Hour).UTC().Truncate(time.Second)
	beyond := time.Now().Add(50 * time.Hour).UTC().Truncate(time.Second)
	for _, uri := range []string{"/services/collector/event", "/services/collector"} {
		ents := postHecRoute(t, hndlr, uri, `{"event":"a","time":`+strconv.FormatInt(inside.Unix(), 10)+`}`+
			`{"event":"b","time":`+strconv.FormatInt(beyond.Unix(), 10)+`}`+
			`{"event":"`+inside.Format(time.RFC3339)+` c"}{"event":"`+beyond.Format(time.RFC3339)+` d"}`)
		require.Len(t, ents, 4)
		require.WithinDuration(t, inside, ents[0].TS.StandardTime(), 0)
		requireNoOriginalTimestamp(t, ents[0])
		requireNow(t, ents[1].TS.StandardTime(), "time field beyond the window")
		requireOriginalTimestamp(t, ents[1], strconv.FormatInt(beyond.Unix(), 10))
		require.WithinDuration(t, inside, ents[2].TS.StandardTime(), 0)
		requireNoOriginalTimestamp(t, ents[2])
		requireNow(t, ents[3].TS.StandardTime(), "payload beyond the window")
		requireOriginalTimestamp(t, ents[3], beyond.Format(time.RFC3339))
	}

	ents := postHecRoute(t, hndlr, "/services/collector/raw", inside.Format(time.RFC3339)+" a\n"+beyond.Format(time.RFC3339)+" b\n")
	require.Len(t, ents, 2)
	require.WithinDuration(t, inside, ents[0].TS.StandardTime(), 0)
	requireNow(t, ents[1].TS.StandardTime(), "raw line beyond the window")
	requireOriginalTimestamp(t, ents[1], beyond.Format(time.RFC3339))
}

func newTestTG(w timegrinder.TimestampWindow) (*timegrinder.TimeGrinder, error) {
	return timegrinder.New(timegrinder.Config{TSWindow: w})
}

// TestHecHandlerNoBounds checks that zero bounds allow anything, as they do on routeHandler.
func TestHecHandlerNoBounds(t *testing.T) {
	hndlr := newTestHandler(t, newTestMuxer(t))
	hh := newTestHecHandler(timegrinder.TimestampWindow{})
	hh.bounds = tsBounds{}
	ahead := time.Now().Add(time.Hour).Truncate(time.Second)
	w, ents := postHec(t, hndlr, hh, routeHandler{}, `{"event":"a","time":`+strconv.FormatInt(ahead.Unix(), 10)+`}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, ents, 1)
	require.WithinDuration(t, ahead, ents[0].TS.StandardTime(), 0)
	requireNoOriginalTimestamp(t, ents[0])
}

// countingProcessor never finds a timestamp, it counts how many times a grinder scanned the data with it.
type countingProcessor struct{ calls *int }

func (p countingProcessor) Extract([]byte, *time.Location) (time.Time, bool, int) {
	*p.calls++
	return time.Time{}, false, -1
}

func (p countingProcessor) Match([]byte) (int, int, bool) {
	*p.calls++
	return -1, -1, false
}

func (countingProcessor) Format() string                        { return `counting` }
func (countingProcessor) ToString(time.Time) string             { return `` }
func (countingProcessor) ExtractionRegex() string               { return `` }
func (countingProcessor) Name() string                          { return `counting` }
func (countingProcessor) SetWindow(timegrinder.TimestampWindow) {}

// TestExtractTSScansOnce checks that data with no timestamp in it is scanned once, with or without a window.
// With a window there are two grinders, and scanning with both doubles the cost of every miss.
func TestExtractTSScansOnce(t *testing.T) {
	var calls int
	newTG := func(w timegrinder.TimestampWindow) (*timegrinder.TimeGrinder, error) {
		tg, err := timegrinder.New(timegrinder.Config{TSWindow: w})
		if err != nil {
			return nil, err
		}
		_, err = tg.AddProcessor(countingProcessor{calls: &calls})
		return tg, err
	}
	for _, tc := range []struct {
		name   string
		window timegrinder.TimestampWindow
	}{
		{"no window", timegrinder.TimestampWindow{}},
		{"window", timegrinder.TimestampWindow{MaxPastDelta: 8760 * time.Hour, MaxFutureDelta: 24 * time.Hour}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rh := routeHandler{bounds: newTSBounds(timegrinder.TimestampWindow{})}
			require.NoError(t, rh.setTimegrinders(tc.window, newTG))
			calls = 0
			_, ok, rejected, err := rh.extractTS([]byte(`{"user":"alice","action":"login","bytes":1234}`))
			require.NoError(t, err)
			require.False(t, ok)
			require.Empty(t, rejected)
			require.Equal(t, 1, calls, "data with no timestamp should be scanned once")
		})
	}
}

// TestHecPastWindow checks that a configured past delta replaces the one-year default, wider or narrower, on the time
// field, the event and raw lines, and that the unix epoch is still the floor.
func TestHecPastWindow(t *testing.T) {
	load := func(t *testing.T, past string) *handler {
		t.Helper()
		cfg := newTestConfig(t, "", nil)
		cfg.Timestamp_Max_Past_Delta = past
		cfg.HECListener = map[string]*hecCompatible{
			"hec": {URL: defaultHECUrl, TokenValue: "token", Tag_Name: "hec"},
		}
		hndlr := newTestHandler(t, newTestMuxer(t))
		require.NoError(t, hndlr.loadConfig(cfg))
		return hndlr
	}
	old := time.Date(2001, time.February, 3, 4, 5, 6, 0, time.UTC)

	t.Run("wider than a year", func(t *testing.T) {
		hndlr := load(t, "262800h")
		ents := postHecRoute(t, hndlr, "/services/collector/event", `{"event":"a","time":`+strconv.FormatInt(old.Unix(), 10)+`}`+
			`{"event":"2001-02-03T04:05:06Z b"}{"event":"1960-06-15T12:00:00Z c"}`)
		require.Len(t, ents, 3)
		require.WithinDuration(t, old, ents[0].TS.StandardTime(), 0)
		requireNoOriginalTimestamp(t, ents[0])
		require.WithinDuration(t, old, ents[1].TS.StandardTime(), 0)
		requireNoOriginalTimestamp(t, ents[1])
		requireNow(t, ents[2].TS.StandardTime(), "before the unix epoch")
		requireOriginalTimestamp(t, ents[2], `1960-06-15T12:00:00Z`)

		ents = postHecRoute(t, hndlr, "/services/collector/raw", "2001-02-03T04:05:06Z a\n")
		require.Len(t, ents, 1)
		require.WithinDuration(t, old, ents[0].TS.StandardTime(), 0)
	})

	t.Run("narrower than a year", func(t *testing.T) {
		hndlr := load(t, "720h")
		months := time.Now().Add(-200 * 24 * time.Hour).UTC().Truncate(time.Second)
		ents := postHecRoute(t, hndlr, "/services/collector/event", `{"event":"a","time":`+strconv.FormatInt(months.Unix(), 10)+`}`+
			`{"event":"`+months.Format(time.RFC3339)+` b"}`)
		require.Len(t, ents, 2)
		requireNow(t, ents[0].TS.StandardTime(), "time field outside the window")
		requireOriginalTimestamp(t, ents[0], strconv.FormatInt(months.Unix(), 10))
		requireNow(t, ents[1].TS.StandardTime(), "event timestamp outside the window")
		requireOriginalTimestamp(t, ents[1], months.Format(time.RFC3339))
	})
}

// TestDefaultBoundsFindLaterTimestamp checks that with no window configured the grinder skips over a timestamp the
// default bounds reject and uses a later one in the same data, as it does when a window is configured.
func TestDefaultBoundsFindLaterTimestamp(t *testing.T) {
	cfg := newTestConfig(t, "", nil)
	cfg.HECListener = map[string]*hecCompatible{
		"hec": {URL: defaultHECUrl, TokenValue: "token", Tag_Name: "hec"},
	}
	hndlr := newTestHandler(t, newTestMuxer(t))
	require.NoError(t, hndlr.loadConfig(cfg))

	recent := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	for _, first := range []string{`2019-01-01T00:00:00Z`, `9999-12-31T23:59:59Z`, `1960-06-15T12:00:00Z`} {
		data := first + " first then " + recent.Format(time.RFC3339)
		ents := postHecRoute(t, hndlr, "/services/collector/event", `{"event":"`+data+`"}`)
		ents = append(ents, postHecRoute(t, hndlr, "/services/collector/raw", data+"\n")...)
		require.Len(t, ents, 2, first)
		for _, e := range ents {
			require.WithinDuration(t, recent, e.TS.StandardTime(), 0, first)
			requireNoOriginalTimestamp(t, e)
		}
	}
}

// TestExplicitZeroTurnsBoundsOff checks that a delta set to 0 turns that bound off, while the unix epoch floor stays.
func TestExplicitZeroTurnsBoundsOff(t *testing.T) {
	for _, tc := range []struct {
		v    string
		zero bool
	}{{`0`, true}, {`0s`, true}, {` 0h `, true}, {``, false}, {`1h`, false}, {`bogus`, false}} {
		require.Equal(t, tc.zero, explicitZero(tc.v), tc.v)
	}

	cfg := newTestConfig(t, "", nil)
	cfg.Timestamp_Max_Past_Delta = "0"
	cfg.Timestamp_Max_Future_Delta = "0"
	cfg.HECListener = map[string]*hecCompatible{
		"hec": {URL: defaultHECUrl, TokenValue: "token", Tag_Name: "hec"},
	}
	hndlr := newTestHandler(t, newTestMuxer(t))
	require.NoError(t, hndlr.loadConfig(cfg))

	old := time.Date(2001, time.February, 3, 4, 5, 6, 0, time.UTC)
	ahead := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	ents := postHecRoute(t, hndlr, "/services/collector/event",
		`{"event":"a","time":`+strconv.FormatInt(old.Unix(), 10)+`}`+
			`{"event":"b","time":`+strconv.FormatInt(ahead.Unix(), 10)+`}`+
			`{"event":"`+old.Format(time.RFC3339)+` c"}`+
			`{"event":"`+ahead.Format(time.RFC3339)+` d"}`+
			`{"event":"1960-06-15T12:00:00Z e"}`)
	ents = append(ents, postHecRoute(t, hndlr, "/services/collector/raw", old.Format(time.RFC3339)+" f\n")...)
	require.Len(t, ents, 6)
	for i, want := range []time.Time{old, ahead, old, ahead} {
		require.WithinDuration(t, want, ents[i].TS.StandardTime(), 0, "entry %d", i)
		requireNoOriginalTimestamp(t, ents[i])
	}
	// the unix epoch is still the floor
	requireNow(t, ents[4].TS.StandardTime(), "before the unix epoch")
	requireOriginalTimestamp(t, ents[4], `1960-06-15T12:00:00Z`)
	require.WithinDuration(t, old, ents[5].TS.StandardTime(), 0)
}

// TestTSRejectLog checks that replaced timestamps are logged at most once a minute, with how many there were.
func TestTSRejectLog(t *testing.T) {
	buf := &lockedBuffer{}
	lg := log.New(buf)
	const msg = "replaced timestamps outside of the allowed range with the arrival time"
	l := &tsRejectLog{listener: "hec"}

	l.note(lg, "first")
	require.Equal(t, 1, strings.Count(buf.String(), msg))
	require.Contains(t, buf.String(), `count="1"`)
	require.Contains(t, buf.String(), `last-original="first"`)

	// within the minute they are only counted
	l.note(lg, "second")
	l.note(lg, "third")
	require.Equal(t, 1, strings.Count(buf.String(), msg))

	l.Lock()
	l.last = time.Now().Add(-2 * time.Minute)
	l.Unlock()
	l.note(lg, "fourth")
	require.Equal(t, 2, strings.Count(buf.String(), msg))
	require.Contains(t, buf.String(), `count="3"`)
	require.Contains(t, buf.String(), `last-original="fourth"`)

	// a nil log is quiet, that is every plain listener
	var none *tsRejectLog
	none.note(lg, "ignored")
	require.Equal(t, 2, strings.Count(buf.String(), msg))
}

// TestRejectLogIsWired checks that HEC and Firehose routes warn about replaced timestamps and plain listeners do not.
func TestRejectLogIsWired(t *testing.T) {
	cfg := newTestConfig(t, "", map[string]*lst{"plain": {URL: "/plain", Tag_Name: "plain"}})
	cfg.HECListener = map[string]*hecCompatible{
		"hec": {URL: defaultHECUrl, TokenValue: "token", Tag_Name: "hec"},
	}
	cfg.AFHListener = map[string]*afh{
		"afh": {URL: "/firehose", TokenValue: "token", Tag_Name: "afh"},
	}
	hndlr := newTestHandler(t, newTestMuxer(t))
	require.NoError(t, hndlr.loadConfig(cfg))
	hndlr.RLock()
	defer hndlr.RUnlock()
	for uri, want := range map[string]bool{"/services/collector": true, "/services/collector/raw": true, "/firehose": true, "/plain": false} {
		rh, ok := hndlr.mp[newRoute(http.MethodPost, uri)]
		require.True(t, ok, uri)
		require.Equal(t, want, rh.rejects != nil, uri)
	}
}
