/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gravwell/gravwell/v4/ingest/config"
	"github.com/gravwell/gravwell/v4/ingest/entry"
	"github.com/gravwell/gravwell/v4/ingest/processors"
	"github.com/gravwell/gravwell/v4/timegrinder"
	"github.com/stretchr/testify/require"
)

const (
	afhTestURL = "/firehose"

	afhFarFutureRecord = "2999-01-01T00:00:00Z far future record"
	afhNoTSRecord      = "a record without any timestamp in it"

	afhFarFutureTS = `2999-01-01T00:00:00Z` // the timestamp in afhFarFutureRecord
)

var (
	// afhOldTime is months ago, inside the default one-year limit but outside any short window
	afhOldTime = time.Now().Add(-200 * 24 * time.Hour).Truncate(time.Millisecond).UTC()
	// afhTooOldTime is past the default one-year limit, it is only kept when a window allows it
	afhTooOldTime = time.Date(2001, time.February, 3, 4, 5, 6, 0, time.UTC)

	// afhOldRecordTS is the timestamp in afhOldRecord, inside the default one-year limit but outside any short window
	afhOldRecordTS = time.Now().Add(-300 * 24 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	afhOldRecord   = afhOldRecordTS + " old record"

	afhYear9999 = time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC).UnixMilli()
	afhYear1000 = time.Date(1000, time.January, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
)

// newAFHTestConfig builds a config with a single Amazon Firehose listener and
// the given global timestamp window, an empty delta leaves that side unset.
func newAFHTestConfig(t *testing.T, past, future string, ignoreTS bool) *cfgType {
	t.Helper()
	cfg := newTestConfig(t, "", nil)
	cfg.Timestamp_Max_Past_Delta = past
	cfg.Timestamp_Max_Future_Delta = future
	cfg.AFHListener = map[string]*afh{
		"afh": {
			URL:               afhTestURL,
			TokenValue:        "token",
			Tag_Name:          "afh",
			Ignore_Timestamps: ignoreTS,
		},
	}
	return cfg
}

// postAFH sends a request through the configured Amazon Firehose route and hands back what would have been ingested.
func postAFH(t *testing.T, hndlr *handler, ts int64, records ...string) (*httptest.ResponseRecorder, []*entry.Entry) {
	t.Helper()
	hndlr.RLock()
	rh, ok := hndlr.mp[newRoute(http.MethodPost, afhTestURL)]
	hndlr.RUnlock()
	require.True(t, ok, "Amazon Firehose route is missing")

	cw := &captureWriter{}
	rh.pproc = processors.NewProcessorSet(cw)

	req := AFHRequest{RequestId: "test", Timestamp: ts}
	for _, r := range records {
		req.Records = append(req.Records, record{Data: []byte(r)})
	}
	body, err := json.Marshal(req)
	require.NoError(t, err)
	// maxBody is only set by main, so tests get the 256 byte leeway in the handler
	require.LessOrEqual(t, len(body), maxBody+256, "test request is over the body limit")

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, afhTestURL, nil)
	rh.handler(hndlr, rh, w, r, bytes.NewReader(body))
	return w, cw.ents
}

func newAFHTestHandler(t *testing.T, cfg *cfgType) *handler {
	t.Helper()
	hndlr := newTestHandler(t, newTestMuxer(t))
	require.NoError(t, hndlr.loadConfig(cfg))
	return hndlr
}

// requireAFHNow checks that every entry was stamped with the current time
func requireAFHNow(t *testing.T, ents []*entry.Entry, want int) {
	t.Helper()
	require.Len(t, ents, want)
	for _, e := range ents {
		require.Positive(t, e.TS.Sec)
		requireNow(t, e.TS.StandardTime(), string(e.Data))
	}
}

func TestAFHRequestTS(t *testing.T) {
	soon := time.Now().Add(hecMaxFuture - time.Minute).Truncate(time.Millisecond)
	inRange := []struct {
		name string
		ms   int64
		want time.Time
	}{
		{"recent", time.Now().Add(-time.Hour).Truncate(time.Millisecond).UnixMilli(), time.Now().Add(-time.Hour).Truncate(time.Millisecond)},
		{"months ago", afhOldTime.UnixMilli(), afhOldTime},
		{"just under a day ahead", soon.UnixMilli(), soon},
	}
	for _, tc := range inRange {
		t.Run(tc.name, func(t *testing.T) {
			got, orig := AFHRequest{Timestamp: tc.ms}.TS(newTSBounds(timegrinder.TimestampWindow{}), timegrinder.TimestampWindow{})
			require.True(t, tc.want.Equal(got), "got %v wanted %v", got, tc.want)
			require.Empty(t, orig, "a usable timestamp should not be marked as replaced")
		})
	}

	t.Run("missing is now", func(t *testing.T) {
		got, orig := AFHRequest{}.TS(newTSBounds(timegrinder.TimestampWindow{}), timegrinder.TimestampWindow{})
		requireNow(t, got, "missing")
		require.Empty(t, orig, "there is nothing to keep when no timestamp was provided")
	})

	t.Run("outside the window is now", func(t *testing.T) {
		window := timegrinder.TimestampWindow{MaxPastDelta: 24 * time.Hour, MaxFutureDelta: time.Hour}
		for _, ms := range []int64{afhOldTime.UnixMilli(), time.Now().Add(2 * time.Hour).UnixMilli()} {
			got, orig := AFHRequest{Timestamp: ms}.TS(newTSBounds(window), window)
			requireNow(t, got, "outside the window")
			require.Equal(t, strconv.FormatInt(ms, 10), orig, "the provided value should be kept")
		}
		inWindow := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
		got, orig := AFHRequest{Timestamp: inWindow.UnixMilli()}.TS(newTSBounds(window), window)
		require.True(t, inWindow.Equal(got), "got %v wanted %v", got, inWindow)
		require.Empty(t, orig)
	})

	t.Run("a past window over a year widens the limit", func(t *testing.T) {
		window := timegrinder.TimestampWindow{MaxPastDelta: 30 * 365 * 24 * time.Hour}
		got, orig := AFHRequest{Timestamp: afhTooOldTime.UnixMilli()}.TS(newTSBounds(window), window)
		require.True(t, afhTooOldTime.Equal(got), "got %v wanted %v", got, afhTooOldTime)
		require.Empty(t, orig)
		// the unix epoch is still the floor
		got, orig = AFHRequest{Timestamp: -1}.TS(newTSBounds(window), window)
		requireNow(t, got, "before the epoch")
		require.Equal(t, `-1`, orig)
	})

	t.Run("a future window over a day raises the limit", func(t *testing.T) {
		window := timegrinder.TimestampWindow{MaxFutureDelta: 48 * time.Hour}
		inside := time.Now().Add(30 * time.Hour).Truncate(time.Millisecond)
		got, orig := AFHRequest{Timestamp: inside.UnixMilli()}.TS(newTSBounds(window), window)
		require.True(t, inside.Equal(got), "got %v wanted %v", got, inside)
		require.Empty(t, orig)
		beyond := time.Now().Add(50 * time.Hour).UnixMilli()
		got, orig = AFHRequest{Timestamp: beyond}.TS(newTSBounds(window), window)
		requireNow(t, got, "beyond the window")
		require.Equal(t, strconv.FormatInt(beyond, 10), orig)
	})

	outOfRange := []struct {
		name string
		ms   int64
	}{
		{"negative", -1},
		{"first millisecond", 1},
		{"more than a year ago", afhTooOldTime.UnixMilli()},
		{"year 1000", afhYear1000},
		{"smallest value", math.MinInt64},
		{"over a day ahead", time.Now().Add(hecMaxFuture + time.Minute).UnixMilli()},
		{"year 2050", time.Date(2050, time.January, 1, 0, 0, 0, 0, time.UTC).UnixMilli()},
		{"year 9999", afhYear9999},
		{"largest value", math.MaxInt64},
	}
	for _, tc := range outOfRange {
		t.Run(tc.name+" is now", func(t *testing.T) {
			got, orig := AFHRequest{Timestamp: tc.ms}.TS(newTSBounds(timegrinder.TimestampWindow{}), timegrinder.TimestampWindow{})
			requireNow(t, got, tc.name)
			require.Equal(t, strconv.FormatInt(tc.ms, 10), orig, "the provided value should be kept")
		})
	}
}

// TestAFHTimestampWindow checks that the global timestamp window is applied to
// both the timestamps in the records and the timestamp on the request.
func TestAFHTimestampWindow(t *testing.T) {
	hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "24h", "1h", false))
	// something inside of the window that is far enough from now to tell the two apart
	inWindow := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	inWindowRecord := inWindow.Format(time.RFC3339) + " in window record"

	t.Run("record timestamps outside the window are not used", func(t *testing.T) {
		w, ents := postAFH(t, hndlr, 0, afhFarFutureRecord, afhOldRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 2)
		requireOriginalTimestamp(t, ents[0], afhFarFutureTS)
		requireOriginalTimestamp(t, ents[1], afhOldRecordTS)
	})

	t.Run("request timestamp outside the window is not used", func(t *testing.T) {
		for _, ms := range []int64{afhYear9999, afhYear1000, afhOldTime.UnixMilli(), math.MaxInt64, math.MinInt64,
			time.Now().Add(2 * time.Hour).UnixMilli(), time.Now().Add(-25 * time.Hour).UnixMilli()} {
			w, ents := postAFH(t, hndlr, ms, afhNoTSRecord, afhNoTSRecord)
			require.Equal(t, http.StatusOK, w.Code)
			requireAFHNow(t, ents, 2)
		}
	})

	t.Run("a bad record timestamp does not fall back to a bad request timestamp", func(t *testing.T) {
		w, ents := postAFH(t, hndlr, afhYear9999, afhFarFutureRecord, afhOldRecord, afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 3)
		// the record timestamp is the one that is kept, the request timestamp only when the record had none
		requireOriginalTimestamp(t, ents[0], afhFarFutureTS)
		requireOriginalTimestamp(t, ents[1], afhOldRecordTS)
		requireOriginalTimestamp(t, ents[2], strconv.FormatInt(afhYear9999, 10))
	})

	t.Run("timestamps inside the window are kept", func(t *testing.T) {
		reqTS := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Millisecond)
		w, ents := postAFH(t, hndlr, reqTS.UnixMilli(), inWindowRecord, afhNoTSRecord, afhFarFutureRecord)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 3)
		// the record has its own timestamp
		require.True(t, inWindow.Equal(ents[0].TS.StandardTime()), "got %v wanted %v", ents[0].TS, inWindow)
		// no timestamp in the record, or one we will not use, gets the request timestamp
		require.True(t, reqTS.Equal(ents[1].TS.StandardTime()), "got %v wanted %v", ents[1].TS, reqTS)
		require.True(t, reqTS.Equal(ents[2].TS.StandardTime()), "got %v wanted %v", ents[2].TS, reqTS)
		requireNoOriginalTimestamp(t, ents[0])
		requireNoOriginalTimestamp(t, ents[1])
		requireOriginalTimestamp(t, ents[2], afhFarFutureTS)
	})

	t.Run("window still applies after a hot reload", func(t *testing.T) {
		require.NoError(t, hndlr.hotReload(newAFHTestConfig(t, "24h", "1h", false)))
		w, ents := postAFH(t, hndlr, afhYear9999, afhFarFutureRecord, afhOldRecord, afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 3)
	})
}

// TestAFHTimestampOneSidedWindow checks that setting only one delta only bounds that side
func TestAFHTimestampOneSidedWindow(t *testing.T) {
	t.Run("past only", func(t *testing.T) {
		hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "24h", "", false))
		w, ents := postAFH(t, hndlr, afhOldTime.UnixMilli(), afhOldRecord, afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 2)
	})
	t.Run("future only", func(t *testing.T) {
		hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "", "1h", false))
		w, ents := postAFH(t, hndlr, time.Now().Add(2*time.Hour).UnixMilli(), afhFarFutureRecord, afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 2)

		// the default one-year limit still holds back the past
		w, ents = postAFH(t, hndlr, afhOldTime.UnixMilli(), afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		require.True(t, afhOldTime.Equal(ents[0].TS.StandardTime()), "got %v wanted %v", ents[0].TS, afhOldTime)
		w, ents = postAFH(t, hndlr, afhTooOldTime.UnixMilli(), afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 1)
		requireOriginalTimestamp(t, ents[0], strconv.FormatInt(afhTooOldTime.UnixMilli(), 10))
	})
}

// TestAFHTimestampNoWindow checks the default configuration, old data is
// still honored but a request timestamp that cannot be real is not.
func TestAFHTimestampNoWindow(t *testing.T) {
	hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "", "", false))

	t.Run("old timestamps are kept", func(t *testing.T) {
		w, ents := postAFH(t, hndlr, afhOldTime.UnixMilli(), afhOldRecord, afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		want, err := time.Parse(time.RFC3339, afhOldRecordTS)
		require.NoError(t, err)
		require.True(t, want.Equal(ents[0].TS.StandardTime()), "got %v wanted %v", ents[0].TS, want)
		require.True(t, afhOldTime.Equal(ents[1].TS.StandardTime()), "got %v wanted %v", ents[1].TS, afhOldTime)
	})

	t.Run("more than a year ago is not used", func(t *testing.T) {
		w, ents := postAFH(t, hndlr, afhTooOldTime.UnixMilli(), afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 1)
		requireOriginalTimestamp(t, ents[0], strconv.FormatInt(afhTooOldTime.UnixMilli(), 10))

		w, ents = postAFH(t, hndlr, afhOldTime.UnixMilli(), afhTooOldTime.Format(time.RFC3339)+" too old")
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		require.True(t, afhOldTime.Equal(ents[0].TS.StandardTime()), "got %v wanted %v", ents[0].TS, afhOldTime)
		requireOriginalTimestamp(t, ents[0], afhTooOldTime.Format(time.RFC3339))
	})

	t.Run("record timestamp over a day ahead falls back to the request timestamp", func(t *testing.T) {
		late := time.Now().Add(hecMaxFuture + time.Minute).UTC().Format(time.RFC3339)
		soon := time.Now().Add(hecMaxFuture - time.Minute).UTC().Truncate(time.Second)
		w, ents := postAFH(t, hndlr, afhOldTime.UnixMilli(), afhFarFutureRecord, late+" over a day ahead")
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		require.True(t, afhOldTime.Equal(ents[0].TS.StandardTime()), "got %v wanted %v", ents[0].TS, afhOldTime)
		require.True(t, afhOldTime.Equal(ents[1].TS.StandardTime()), "got %v wanted %v", ents[1].TS, afhOldTime)
		requireOriginalTimestamp(t, ents[0], afhFarFutureTS)
		requireOriginalTimestamp(t, ents[1], late)

		w, ents = postAFH(t, hndlr, afhOldTime.UnixMilli(), soon.Format(time.RFC3339)+" under a day ahead")
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 1)
		require.WithinDuration(t, soon, ents[0].TS.StandardTime(), 0)
		requireNoOriginalTimestamp(t, ents[0])
	})

	t.Run("record timestamp at or before the unix epoch falls back to the request timestamp", func(t *testing.T) {
		w, ents := postAFH(t, hndlr, afhOldTime.UnixMilli(), "1960-06-15T12:00:00Z pre epoch", "1970-01-01T00:00:00Z epoch")
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		for _, e := range ents {
			require.True(t, afhOldTime.Equal(e.TS.StandardTime()), "got %v wanted %v", e.TS, afhOldTime)
		}
		requireOriginalTimestamp(t, ents[0], `1960-06-15T12:00:00Z`)
		requireOriginalTimestamp(t, ents[1], `1970-01-01T00:00:00Z`)
	})

	t.Run("nothing believable in the record or the request is now", func(t *testing.T) {
		for _, ms := range []int64{0, afhYear9999} {
			w, ents := postAFH(t, hndlr, ms, afhFarFutureRecord)
			require.Equal(t, http.StatusOK, w.Code)
			requireAFHNow(t, ents, 1)
			requireOriginalTimestamp(t, ents[0], afhFarFutureTS)
		}
	})

	t.Run("missing request timestamp is now", func(t *testing.T) {
		w, ents := postAFH(t, hndlr, 0, afhNoTSRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 1)
	})

	t.Run("unbelievable request timestamps are now", func(t *testing.T) {
		for _, ms := range []int64{afhYear9999, afhYear1000, time.Now().Add(hecMaxFuture + time.Minute).UnixMilli(), -1,
			math.MaxInt64, math.MinInt64} {
			w, ents := postAFH(t, hndlr, ms, afhNoTSRecord, afhNoTSRecord)
			require.Equal(t, http.StatusOK, w.Code)
			requireAFHNow(t, ents, 2)
		}
	})
}

// TestAFHIgnoreTimestamps checks that Ignore-Timestamps sets every entry to NOW, whatever the request or the
// records carry, and that nothing is reported as replaced.
func TestAFHIgnoreTimestamps(t *testing.T) {
	recent := time.Now().Add(-10 * time.Minute)
	recentRecord := recent.UTC().Format(time.RFC3339) + " recent record"
	for _, window := range []string{"", "24h"} {
		hndlr := newAFHTestHandler(t, newAFHTestConfig(t, window, "", true))
		for _, ms := range []int64{0, recent.UnixMilli(), afhYear9999, afhYear1000, afhOldTime.UnixMilli()} {
			for _, rec := range []string{afhFarFutureRecord, afhOldRecord, afhNoTSRecord, recentRecord} {
				w, ents := postAFH(t, hndlr, ms, rec)
				require.Equal(t, http.StatusOK, w.Code)
				requireAFHNow(t, ents, 1)
				requireNoOriginalTimestamp(t, ents[0])
			}
		}
	}
}

// TestAFHOriginalTimestamp checks that an entry carries the provided timestamp that we did not use, the record
// timestamp when it had one and the request timestamp when it needed that, and that nothing else does.
func TestAFHOriginalTimestamp(t *testing.T) {
	inRecord, err := time.Parse(time.RFC3339, afhOldRecordTS)
	require.NoError(t, err)

	t.Run("no window", func(t *testing.T) {
		hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "", "", false))
		for _, ms := range []int64{afhYear9999, afhYear1000, time.Now().Add(hecMaxFuture + time.Minute).UnixMilli(), -1,
			math.MaxInt64, math.MinInt64} {
			w, ents := postAFH(t, hndlr, ms, afhNoTSRecord, afhOldRecord, afhNoTSRecord)
			require.Equal(t, http.StatusOK, w.Code)
			requireAFHNow(t, []*entry.Entry{ents[0], ents[2]}, 2)
			requireOriginalTimestamp(t, ents[0], strconv.FormatInt(ms, 10))
			requireOriginalTimestamp(t, ents[2], strconv.FormatInt(ms, 10))
			// the record brought its own timestamp, the request timestamp was never needed
			require.True(t, inRecord.Equal(ents[1].TS.StandardTime()), "got %v wanted %v", ents[1].TS, inRecord)
			requireNoOriginalTimestamp(t, ents[1])
		}
	})

	t.Run("usable or missing request timestamp", func(t *testing.T) {
		hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "", "", false))
		for _, ms := range []int64{0, afhOldTime.UnixMilli(), time.Now().UnixMilli()} {
			w, ents := postAFH(t, hndlr, ms, afhNoTSRecord, afhOldRecord)
			require.Equal(t, http.StatusOK, w.Code)
			require.Len(t, ents, 2)
			requireNoOriginalTimestamp(t, ents[0])
			requireNoOriginalTimestamp(t, ents[1])
		}
	})

	t.Run("window", func(t *testing.T) {
		hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "24h", "1h", false))
		inWindow := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
		inWindowRecord := inWindow.Format(time.RFC3339) + " in window record"
		// believable but outside of the window, the window replaces it and that is reported too
		for _, ms := range []int64{afhOldTime.UnixMilli(), time.Now().Add(2 * time.Hour).UnixMilli()} {
			w, ents := postAFH(t, hndlr, ms, afhNoTSRecord, afhFarFutureRecord, inWindowRecord)
			require.Equal(t, http.StatusOK, w.Code)
			require.Len(t, ents, 3)
			requireAFHNow(t, ents[:2], 2)
			requireOriginalTimestamp(t, ents[0], strconv.FormatInt(ms, 10))
			requireOriginalTimestamp(t, ents[1], afhFarFutureTS)
			// the record brought a timestamp the window accepts, the request timestamp was never needed
			require.True(t, inWindow.Equal(ents[2].TS.StandardTime()), "got %v wanted %v", ents[2].TS, inWindow)
			requireNoOriginalTimestamp(t, ents[2])
		}
		// a request timestamp inside of the window is used and only the rejected record timestamp is reported
		w, ents := postAFH(t, hndlr, time.Now().Add(-10*time.Minute).UnixMilli(), afhNoTSRecord, afhFarFutureRecord)
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ents, 2)
		requireNoOriginalTimestamp(t, ents[0])
		requireOriginalTimestamp(t, ents[1], afhFarFutureTS)
		// not believable, an entry with no record timestamp reports the request timestamp
		w, ents = postAFH(t, hndlr, afhYear9999, afhNoTSRecord, afhFarFutureRecord)
		require.Equal(t, http.StatusOK, w.Code)
		requireAFHNow(t, ents, 2)
		requireOriginalTimestamp(t, ents[0], strconv.FormatInt(afhYear9999, 10))
		requireOriginalTimestamp(t, ents[1], afhFarFutureTS)
	})
}

// TestAFHWideFutureWindow checks that a configured future delta over a day raises the future limit on the request
// timestamp and the records, and that it still holds beyond the window.
func TestAFHWideFutureWindow(t *testing.T) {
	hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "", "48h", false))
	inside := time.Now().Add(30 * time.Hour).UTC().Truncate(time.Second)
	beyond := time.Now().Add(50 * time.Hour).UTC().Truncate(time.Second)

	w, ents := postAFH(t, hndlr, inside.UnixMilli(), afhNoTSRecord, beyond.Format(time.RFC3339)+" beyond")
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, ents, 2)
	require.True(t, inside.Equal(ents[0].TS.StandardTime()), "got %v wanted %v", ents[0].TS, inside)
	requireNoOriginalTimestamp(t, ents[0])
	// the record timestamp is not used, the entry falls back to the request timestamp
	require.True(t, inside.Equal(ents[1].TS.StandardTime()), "got %v wanted %v", ents[1].TS, inside)
	requireOriginalTimestamp(t, ents[1], beyond.Format(time.RFC3339))

	w, ents = postAFH(t, hndlr, beyond.UnixMilli(), afhNoTSRecord, inside.Format(time.RFC3339)+" inside")
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, ents, 2)
	requireNow(t, ents[0].TS.StandardTime(), "request beyond the window")
	requireOriginalTimestamp(t, ents[0], strconv.FormatInt(beyond.UnixMilli(), 10))
	require.True(t, inside.Equal(ents[1].TS.StandardTime()), "got %v wanted %v", ents[1].TS, inside)
	requireNoOriginalTimestamp(t, ents[1])
}

// TestAFHRouteConflict checks that a Firehose URL that clashes with a route another listener registered fails the config load.
func TestAFHRouteConflict(t *testing.T) {
	cfg := newAFHTestConfig(t, "", "", false)
	cfg.AFHListener["afh"].URL = "/services/collector/raw"
	cfg.HECListener = map[string]*hecCompatible{
		"hec": {URL: defaultHECUrl, TokenValue: "token", Tag_Name: "hec"},
	}
	hndlr := newTestHandler(t, newTestMuxer(t))
	err := hndlr.loadConfig(cfg)
	require.Error(t, err)
	require.ErrorContains(t, err, "/services/collector/raw")
}

// TestAFHCustomTimeFormat checks that custom time formats from the config are used on Firehose records.
func TestAFHCustomTimeFormat(t *testing.T) {
	cfg := newAFHTestConfig(t, "", "", false)
	cfg.TimeFormat = config.CustomTimeFormat{
		"dotted": {Format: "2006.01.02 15h04m05s", Regex: `\d{4}\.\d{2}\.\d{2} \d{2}h\d{2}m\d{2}s`},
	}
	hndlr := newAFHTestHandler(t, cfg)
	want := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	w, ents := postAFH(t, hndlr, afhOldTime.UnixMilli(), want.Format("2006.01.02 15h04m05s")+" custom format")
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, ents, 1)
	require.True(t, want.Equal(ents[0].TS.StandardTime()), "got %v wanted %v", ents[0].TS, want)
	requireNoOriginalTimestamp(t, ents[0])
}

// TestAFHServeHTTP sends requests through ServeHTTP so that route dispatch and the access key are exercised.
// The test muxer has no indexer, so a request that passes auth is answered with 507 before the route handler runs.
func TestAFHServeHTTP(t *testing.T) {
	hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "", "", false))
	body := `{"requestId":"test","timestamp":0,"records":[{"data":"aGVsbG8="}]}`
	serve := func(pth, key string) int {
		r := httptest.NewRequest(http.MethodPost, pth, strings.NewReader(body))
		if key != `` {
			r.Header.Set(afhAuthTokenHeader, key)
		}
		w := httptest.NewRecorder()
		hndlr.ServeHTTP(w, r)
		return w.Code
	}
	require.Equal(t, http.StatusNotFound, serve("/not-firehose", "token"))
	require.Equal(t, http.StatusUnauthorized, serve(afhTestURL, ""))
	require.Equal(t, http.StatusUnauthorized, serve(afhTestURL, "wrong"))
	require.Equal(t, http.StatusInsufficientStorage, serve(afhTestURL, "token"))
}

// TestAFHWidePastWindow checks that a configured past delta over a year widens the past limit, and that the unix
// epoch is still the floor.
func TestAFHWidePastWindow(t *testing.T) {
	hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "262800h", "", false))
	w, ents := postAFH(t, hndlr, afhTooOldTime.UnixMilli(), afhNoTSRecord, "1960-06-15T12:00:00Z pre epoch")
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, ents, 2)
	for _, e := range ents {
		require.True(t, afhTooOldTime.Equal(e.TS.StandardTime()), "got %v wanted %v", e.TS, afhTooOldTime)
	}
	requireNoOriginalTimestamp(t, ents[0])
	requireOriginalTimestamp(t, ents[1], `1960-06-15T12:00:00Z`)
}

// TestAFHExplicitZeroTurnsBoundsOff checks that deltas set to 0 turn the Firehose bounds off.
func TestAFHExplicitZeroTurnsBoundsOff(t *testing.T) {
	hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "0", "0", false))
	w, ents := postAFH(t, hndlr, afhTooOldTime.UnixMilli(), afhNoTSRecord, afhTooOldTime.Format(time.RFC3339)+" old")
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, ents, 2)
	for _, e := range ents {
		require.True(t, afhTooOldTime.Equal(e.TS.StandardTime()), "got %v wanted %v", e.TS, afhTooOldTime)
		requireNoOriginalTimestamp(t, e)
	}
}

// TestAFHDefaultBoundsFindLaterTimestamp checks that a record whose first timestamp is out of bounds uses a later one.
func TestAFHDefaultBoundsFindLaterTimestamp(t *testing.T) {
	hndlr := newAFHTestHandler(t, newAFHTestConfig(t, "", "", false))
	recent := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	w, ents := postAFH(t, hndlr, afhOldTime.UnixMilli(), "2019-01-01T00:00:00Z then "+recent.Format(time.RFC3339))
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, ents, 1)
	require.True(t, recent.Equal(ents[0].TS.StandardTime()), "got %v wanted %v", ents[0].TS, recent)
	requireNoOriginalTimestamp(t, ents[0])
}
