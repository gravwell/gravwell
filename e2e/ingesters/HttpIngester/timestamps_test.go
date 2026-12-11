package HttpIngester

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"gravwell/e2e"

	"github.com/gravwell/gravwell/v3/client/types"
)

const (
	tsOriginalEV = "original_timestamp"
	tsDay        = 24 * time.Hour
)

// tsSearchStart is early enough to find the pre-epoch test timestamps, so a regression shows up as a wrong TS
// on that case rather than a missing entry.
var tsSearchStart = time.Date(1950, time.January, 1, 0, 0, 0, 0, time.UTC)

// tsCase is one entry sent to the ingester and the timestamp it should be stored with.
type tsCase struct {
	name string
	send func(t *testing.T, endpoint, marker string) // the marker has to end up in the entry data
	want time.Time                                   // zero means the time the entry arrived
	tol  time.Duration
	orig string // the expected original_timestamp, empty means there should not be one
}

// hecEvent posts one HEC event, timeJSON is the raw JSON for the "time" field and is left out when empty.
func hecEvent(path, timeJSON, body string) func(*testing.T, string, string) {
	return func(t *testing.T, endpoint, marker string) {
		t.Helper()
		ev, err := json.Marshal(strings.TrimSpace(body + " " + marker))
		if err != nil {
			t.Fatal(err)
		}
		data := `{"event":` + string(ev)
		if timeJSON != `` {
			data += `,"time":` + timeJSON
		}
		sendHec(t, endpoint+path+"/event", strings.NewReader(data+`}`))
	}
}

// hecRaw posts one line to the HEC raw endpoint.
func hecRaw(path, line string) func(*testing.T, string, string) {
	return func(t *testing.T, endpoint, marker string) {
		t.Helper()
		sendHec(t, endpoint+path+"/raw", strings.NewReader(strings.TrimSpace(line+" "+marker)))
	}
}

// afhRecord posts one Firehose record with the request timestamp in milliseconds, 0 leaves it unset.
func afhRecord(path string, ms int64, record string) func(*testing.T, string, string) {
	return func(t *testing.T, endpoint, marker string) {
		t.Helper()
		sendAFHTo(t, endpoint+path, "token", ms, []string{strings.TrimSpace(record + " " + marker)})
	}
}

func secs(ts time.Time) string    { return strconv.FormatInt(ts.Unix(), 10) }
func millis(ts time.Time) string  { return strconv.FormatInt(ts.UnixMilli(), 10) }
func quoted(s string) string      { return `"` + s + `"` }
func rfc3339(ts time.Time) string { return ts.UTC().Format(time.RFC3339) }
func fracSecs(ts time.Time) string {
	return strconv.FormatFloat(float64(ts.UnixNano())/1e9, 'f', 3, 64)
}

// runTSCases sends every case, then finds each entry by its marker and checks its timestamp and original_timestamp.
func runTSCases(t *testing.T, endpoint, tag string, cases []tsCase) {
	t.Helper()
	sent := make([]time.Time, len(cases))
	for i, tc := range cases {
		sent[i] = time.Now()
		tc.send(t, endpoint, fmt.Sprintf("tsm%03d", i))
	}

	c := e2e.GetClient(t)
	ents := e2e.WaitForEntriesBetween(t, c, "tag="+tag+" intrinsic "+tsOriginalEV,
		tsSearchStart, time.Now().Add(3*tsDay), len(cases), time.Minute)
	byMarker := make(map[string]types.StringTagEntry, len(ents))
	for _, e := range ents {
		for w := range strings.FieldsSeq(string(e.Data)) {
			if strings.HasPrefix(w, "tsm") {
				byMarker[w] = e
			}
		}
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, ok := byMarker[fmt.Sprintf("tsm%03d", i)]
			if !ok {
				t.Fatalf("no entry found")
			}
			if tc.want.IsZero() {
				// stamped on arrival, allow for the trip to the ingester and a slow runner
				if e.TS.Before(sent[i].Add(-5*time.Second)) || e.TS.After(sent[i].Add(time.Minute)) {
					t.Errorf("got TS %v, want the arrival time around %v", e.TS, sent[i])
				}
			} else if d := e.TS.Sub(tc.want); d < -tc.tol || d > tc.tol {
				t.Errorf("got TS %v, want %v (off by %v)", e.TS.UTC(), tc.want.UTC(), d)
			}
			ev, has := e.GetEnumerated(tsOriginalEV)
			switch {
			case tc.orig == `` && has:
				t.Errorf("got %s %q, want none", tsOriginalEV, ev)
			case tc.orig != `` && !has:
				t.Errorf("got no %s, want %q", tsOriginalEV, tc.orig)
			case tc.orig != `` && ev != tc.orig:
				t.Errorf("got %s %q, want %q", tsOriginalEV, ev, tc.orig)
			}
		})
	}
}

// TestTimestampsWindow runs every normal timestamp form through HEC and Firehose with a timestamp window of 90 days
// into the past and 48 hours into the future, then everything the window or the believability checks reject.
func TestTimestampsWindow(t *testing.T) {
	_, endpoint := setup(t, "timestamps-window")
	now := time.Now().Truncate(time.Second)
	recent := now.Add(-2 * time.Hour)   // inside the window, far enough from now to tell apart
	tooOld := now.Add(-400 * tsDay)     // past the 90 day window and the one-year default
	pastWindow := now.Add(-200 * tsDay) // inside the one-year default but past the 90 day window
	aheadOK := now.Add(30 * time.Hour)  // past the 24h default limit, inside the 48h future delta
	tooFar := now.Add(50 * time.Hour)   // past the 48h future delta
	const hec, afh = "/services/collector", "/amazon/ts"
	const preEpoch, farFuture = "1960-06-15T12:00:00Z", "9999-12-31T23:59:59Z"

	t.Run("hec", func(t *testing.T) {
		runTSCases(t, endpoint, "tsw-hec", []tsCase{
			// accepted, every form of the time field
			{name: "seconds", send: hecEvent(hec, secs(now.Add(-1*time.Hour)), ``), want: now.Add(-1 * time.Hour)},
			{name: "fractional seconds", send: hecEvent(hec, fracSecs(now.Add(-2*time.Hour+250*time.Millisecond)), ``),
				want: now.Add(-2*time.Hour + 250*time.Millisecond), tol: time.Millisecond},
			{name: "milliseconds", send: hecEvent(hec, millis(now.Add(-3*time.Hour+123*time.Millisecond)), ``),
				want: now.Add(-3*time.Hour + 123*time.Millisecond), tol: time.Millisecond},
			{name: "microseconds", send: hecEvent(hec, strconv.FormatInt(now.Add(-4*time.Hour+456*time.Microsecond).UnixMicro(), 10), ``),
				want: now.Add(-4*time.Hour + 456*time.Microsecond), tol: time.Millisecond},
			{name: "nanoseconds", send: hecEvent(hec, strconv.FormatInt(now.Add(-5*time.Hour).UnixNano(), 10), ``),
				want: now.Add(-5 * time.Hour), tol: time.Millisecond},
			{name: "seconds as a string", send: hecEvent(hec, quoted(secs(now.Add(-6*time.Hour))), ``), want: now.Add(-6 * time.Hour)},
			{name: "rfc3339 a month ago", send: hecEvent(hec, quoted(rfc3339(now.Add(-30*tsDay))), ``), want: now.Add(-30 * tsDay)},
			{name: "rfc3339 with an offset", send: hecEvent(hec, quoted(now.Add(-7*time.Hour).In(time.FixedZone("", -7*3600)).Format(time.RFC3339)), ``),
				want: now.Add(-7 * time.Hour)},
			{name: "rfc3339 with nanoseconds", send: hecEvent(hec, quoted(now.Add(-8*time.Hour+789*time.Millisecond).UTC().Format(time.RFC3339Nano)), ``),
				want: now.Add(-8*time.Hour + 789*time.Millisecond)},
			{name: "30h ahead is inside the 48h window", send: hecEvent(hec, secs(aheadOK), ``), want: aheadOK},
			// accepted, no time field so the timestamp comes from the event
			{name: "no time, rfc3339 in the event", send: hecEvent(hec, ``, rfc3339(now.Add(-10*tsDay))), want: now.Add(-10 * tsDay)},
			{name: "null time, dpkg format in the event", send: hecEvent(hec, `null`, now.Add(-11*tsDay).UTC().Format("2006-01-02 15:04:05")),
				want: now.Add(-11 * tsDay)},
			{name: "empty time, rfc3339 in the event", send: hecEvent(hec, `""`, rfc3339(now.Add(-12*tsDay))), want: now.Add(-12 * tsDay)},
			{name: "no timestamp anywhere is arrival time", send: hecEvent(hec, ``, `nothing to see`)},
			{name: "a rejected event timestamp before an accepted one", send: hecEvent(hec, ``, rfc3339(tooOld)+" then "+rfc3339(recent)), want: recent},
			// rejected by the window
			{name: "seconds a year and more ago", send: hecEvent(hec, secs(tooOld), ``), orig: secs(tooOld)},
			{name: "milliseconds a year and more ago", send: hecEvent(hec, millis(tooOld), ``), orig: millis(tooOld)},
			{name: "rfc3339 a year and more ago", send: hecEvent(hec, quoted(rfc3339(tooOld)), ``), orig: rfc3339(tooOld)},
			{name: "seconds 50h ahead", send: hecEvent(hec, secs(tooFar), ``), orig: secs(tooFar)},
			{name: "rfc3339 50h ahead", send: hecEvent(hec, quoted(rfc3339(tooFar)), ``), orig: rfc3339(tooFar)},
			{name: "event timestamp a year and more ago", send: hecEvent(hec, ``, rfc3339(tooOld)), orig: rfc3339(tooOld)},
			{name: "event timestamp 50h ahead", send: hecEvent(hec, ``, rfc3339(tooFar)), orig: rfc3339(tooFar)},
			{name: "a rejected time does not fall back to the event", send: hecEvent(hec, secs(tooOld), rfc3339(recent)), orig: secs(tooOld)},
			{name: "seconds 200 days ago, inside a year but not the window", send: hecEvent(hec, secs(pastWindow), ``), orig: secs(pastWindow)},
			{name: "event timestamp 200 days ago, inside a year but not the window", send: hecEvent(hec, ``, rfc3339(pastWindow)),
				orig: rfc3339(pastWindow)},
			// rejected whatever the window says
			{name: "zero", send: hecEvent(hec, `0`, ``), orig: `0`},
			{name: "negative", send: hecEvent(hec, `-1`, ``), orig: `-1`},
			{name: "beyond int64", send: hecEvent(hec, `1e30`, ``), orig: `1e30`},
			{name: "NaN", send: hecEvent(hec, `"NaN"`, ``), orig: `NaN`},
			{name: "rfc3339 before the unix epoch", send: hecEvent(hec, quoted(preEpoch), ``), orig: preEpoch},
			{name: "rfc3339 year 9999", send: hecEvent(hec, quoted(farFuture), ``), orig: farFuture},
			{name: "ambiguous nanoseconds", send: hecEvent(hec, `10413792000000000`, ``), orig: `10413792000000000`},
			{name: "event timestamp before the unix epoch", send: hecEvent(hec, ``, preEpoch), orig: preEpoch},
			{name: "event timestamp in year 9999", send: hecEvent(hec, ``, farFuture), orig: farFuture},
			// the raw endpoint shares the tag
			{name: "raw rfc3339 five days ago", send: hecRaw(hec, rfc3339(now.Add(-5*tsDay))), want: now.Add(-5 * tsDay)},
			{name: "raw with no timestamp is arrival time", send: hecRaw(hec, `nothing to see`)},
			{name: "raw a year and more ago", send: hecRaw(hec, rfc3339(tooOld)), orig: rfc3339(tooOld)},
			{name: "raw 50h ahead", send: hecRaw(hec, rfc3339(tooFar)), orig: rfc3339(tooFar)},
			{name: "raw before the unix epoch", send: hecRaw(hec, preEpoch), orig: preEpoch},
			{name: "raw 200 days ago, inside a year but not the window", send: hecRaw(hec, rfc3339(pastWindow)), orig: rfc3339(pastWindow)},
		})
	})

	t.Run("firehose", func(t *testing.T) {
		runTSCases(t, endpoint, "tsw-afh", []tsCase{
			// accepted
			{name: "request timestamp", send: afhRecord(afh, now.Add(-1*time.Hour).UnixMilli(), ``), want: now.Add(-1 * time.Hour)},
			{name: "record timestamp wins", send: afhRecord(afh, recent.UnixMilli(), rfc3339(now.Add(-3*tsDay))), want: now.Add(-3 * tsDay)},
			{name: "no request timestamp is arrival time", send: afhRecord(afh, 0, ``)},
			{name: "request 30h ahead is inside the 48h window", send: afhRecord(afh, aheadOK.UnixMilli(), ``), want: aheadOK},
			{name: "record 30h ahead is inside the 48h window", send: afhRecord(afh, recent.UnixMilli(), rfc3339(aheadOK)), want: aheadOK},
			// rejected request timestamps
			{name: "request a year and more ago", send: afhRecord(afh, tooOld.UnixMilli(), ``), orig: millis(tooOld)},
			{name: "request 50h ahead", send: afhRecord(afh, tooFar.UnixMilli(), ``), orig: millis(tooFar)},
			{name: "negative request", send: afhRecord(afh, -1, ``), orig: `-1`},
			{name: "request 200 days ago, inside a year but not the window", send: afhRecord(afh, pastWindow.UnixMilli(), ``),
				orig: millis(pastWindow)},
			// rejected record timestamps fall back to the request timestamp
			{name: "record a year and more ago", send: afhRecord(afh, recent.UnixMilli(), rfc3339(tooOld)), want: recent, orig: rfc3339(tooOld)},
			{name: "record 50h ahead", send: afhRecord(afh, recent.UnixMilli(), rfc3339(tooFar)), want: recent, orig: rfc3339(tooFar)},
			{name: "record before the unix epoch", send: afhRecord(afh, recent.UnixMilli(), preEpoch), want: recent, orig: preEpoch},
			{name: "record 200 days ago, inside a year but not the window", send: afhRecord(afh, recent.UnixMilli(), rfc3339(pastWindow)),
				want: recent, orig: rfc3339(pastWindow)},
			{name: "record and request both rejected", send: afhRecord(afh, tooOld.UnixMilli(), rfc3339(tooOld)), orig: rfc3339(tooOld)},
		})
	})

	t.Run("hec ignore timestamps", func(t *testing.T) {
		const ign = "/services/collector-ignore"
		runTSCases(t, endpoint, "tsw-hec-ignore", []tsCase{
			{name: "time field", send: hecEvent(ign, secs(recent), ``)},
			{name: "rejected time field", send: hecEvent(ign, secs(tooOld), ``)},
			{name: "event timestamp", send: hecEvent(ign, ``, rfc3339(recent))},
			{name: "raw timestamp", send: hecRaw(ign, rfc3339(recent))},
		})
	})

	t.Run("replaced timestamps are logged", func(t *testing.T) {
		c := e2e.GetClient(t)
		e2e.WaitForEntries(t, c, `tag=gravwell syslog Appname==httpingester `+
			`Message=="replaced timestamps outside of the allowed range with the arrival time"`, 10*time.Minute, 1, time.Minute)
	})

	t.Run("firehose ignore timestamps", func(t *testing.T) {
		const ign = "/amazon/ts-ignore"
		runTSCases(t, endpoint, "tsw-afh-ignore", []tsCase{
			{name: "request and record timestamps", send: afhRecord(ign, recent.UnixMilli(), rfc3339(now.Add(-3*tsDay)))},
			{name: "rejected request timestamp", send: afhRecord(ign, tooOld.UnixMilli(), ``)},
		})
	})
}

// TestTimestampsDefault runs HEC and Firehose with no timestamp window: anything within the last year and up to 24h
// ahead is kept, older, further ahead, or at or before the unix epoch is not.
func TestTimestampsDefault(t *testing.T) {
	_, endpoint := setup(t, "timestamps-default")
	now := time.Now().Truncate(time.Second)
	old := now.Add(-200 * tsDay)                                      // inside the one-year default
	tooOld := time.Date(2001, time.February, 3, 4, 5, 6, 0, time.UTC) // past it
	soon := now.Add(23 * time.Hour)
	late := now.Add(25 * time.Hour)
	const hec, afh = "/services/collector", "/amazon/ts"
	const preEpoch = "1960-06-15T12:00:00Z"

	t.Run("hec", func(t *testing.T) {
		runTSCases(t, endpoint, "tsd-hec", []tsCase{
			{name: "200 days ago is kept", send: hecEvent(hec, quoted(rfc3339(old)), ``), want: old},
			{name: "more than a year ago is rejected", send: hecEvent(hec, quoted(rfc3339(tooOld)), ``), orig: rfc3339(tooOld)},
			{name: "23h ahead is kept", send: hecEvent(hec, secs(soon), ``), want: soon},
			{name: "25h ahead is rejected", send: hecEvent(hec, secs(late), ``), orig: secs(late)},
			{name: "event timestamp 200 days ago is kept", send: hecEvent(hec, ``, rfc3339(old)), want: old},
			{name: "event timestamp more than a year ago is rejected", send: hecEvent(hec, ``, rfc3339(tooOld)), orig: rfc3339(tooOld)},
			{name: "event timestamp 25h ahead is rejected", send: hecEvent(hec, ``, rfc3339(late)), orig: rfc3339(late)},
			{name: "event timestamp before the unix epoch is rejected", send: hecEvent(hec, ``, preEpoch), orig: preEpoch},
			{name: "raw timestamp 200 days ago is kept", send: hecRaw(hec, rfc3339(old)), want: old},
			{name: "raw timestamp more than a year ago is rejected", send: hecRaw(hec, rfc3339(tooOld)), orig: rfc3339(tooOld)},
			{name: "raw timestamp before the unix epoch is rejected", send: hecRaw(hec, preEpoch), orig: preEpoch},
			{name: "event timestamp out of bounds before a usable one", send: hecEvent(hec, ``, rfc3339(tooOld)+" then "+rfc3339(old)), want: old},
			{name: "raw timestamp out of bounds before a usable one", send: hecRaw(hec, rfc3339(late)+" then "+rfc3339(old)), want: old},
		})
	})

	t.Run("firehose", func(t *testing.T) {
		runTSCases(t, endpoint, "tsd-afh", []tsCase{
			{name: "request 200 days ago is kept", send: afhRecord(afh, old.UnixMilli(), ``), want: old},
			{name: "request more than a year ago is rejected", send: afhRecord(afh, tooOld.UnixMilli(), ``), orig: millis(tooOld)},
			{name: "record 200 days ago is kept", send: afhRecord(afh, now.Add(-time.Hour).UnixMilli(), rfc3339(old)), want: old},
			{name: "record more than a year ago falls back to the request", send: afhRecord(afh, old.UnixMilli(), rfc3339(tooOld)),
				want: old, orig: rfc3339(tooOld)},
			{name: "request 25h ahead is rejected", send: afhRecord(afh, late.UnixMilli(), ``), orig: millis(late)},
			{name: "record 25h ahead falls back to the request", send: afhRecord(afh, old.UnixMilli(), rfc3339(late)), want: old, orig: rfc3339(late)},
			{name: "record timestamp out of bounds before a usable one", send: afhRecord(afh, now.Add(-time.Hour).UnixMilli(),
				rfc3339(tooOld)+" then "+rfc3339(old)), want: old},
		})
	})
}

// TestTimestampsUnbounded runs HEC and Firehose with both deltas set to 0, which turns the bounds off: old and far
// ahead timestamps are kept, only the unix epoch floor is left.
func TestTimestampsUnbounded(t *testing.T) {
	_, endpoint := setup(t, "timestamps-unbounded")
	now := time.Now().Truncate(time.Second)
	old := time.Date(2001, time.February, 3, 4, 5, 6, 0, time.UTC)
	ahead := now.Add(30 * time.Hour) // past the 24h default, inside the search range
	const hec, afh = "/services/collector", "/amazon/ts"
	const preEpoch = "1960-06-15T12:00:00Z"

	t.Run("hec", func(t *testing.T) {
		runTSCases(t, endpoint, "tsu-hec", []tsCase{
			{name: "2001 is kept", send: hecEvent(hec, quoted(rfc3339(old)), ``), want: old},
			{name: "30h ahead is kept", send: hecEvent(hec, secs(ahead), ``), want: ahead},
			{name: "event timestamp in 2001 is kept", send: hecEvent(hec, ``, rfc3339(old)), want: old},
			{name: "event timestamp 30h ahead is kept", send: hecEvent(hec, ``, rfc3339(ahead)), want: ahead},
			{name: "raw timestamp in 2001 is kept", send: hecRaw(hec, rfc3339(old)), want: old},
			{name: "before the unix epoch is still rejected", send: hecEvent(hec, quoted(preEpoch), ``), orig: preEpoch},
			{name: "event timestamp before the unix epoch is still rejected", send: hecEvent(hec, ``, preEpoch), orig: preEpoch},
		})
	})

	t.Run("firehose", func(t *testing.T) {
		runTSCases(t, endpoint, "tsu-afh", []tsCase{
			{name: "request in 2001 is kept", send: afhRecord(afh, old.UnixMilli(), ``), want: old},
			{name: "record 30h ahead is kept", send: afhRecord(afh, old.UnixMilli(), rfc3339(ahead)), want: ahead},
			{name: "negative request is still rejected", send: afhRecord(afh, -1, ``), orig: `-1`},
		})
	})
}
