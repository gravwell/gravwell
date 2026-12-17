/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gravwell/gravwell/v4/utils/jsoncompat"
)

func TestRangeTimeframeJSON(t *testing.T) {
	denver := "America/Denver"
	start := time.Date(2026, 10, 7, 14, 4, 5, 0, time.UTC)
	end := start.Add(time.Hour)

	tests := []struct {
		name string
		v    any
		want string
	}{
		{"null zone", RangeTimeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW"},
			`{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":null}`},
		{"zone", RangeTimeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: NewNullable(denver)},
			`{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":"America/Denver"}`},
		{"resolved", ResolveTimeRangeResponse{Status: ResolveTimeRangeStatusResolved, Start: &start, End: &end},
			`{"Status":"resolved","Start":"2026-10-07T14:04:05Z","End":"2026-10-07T15:04:05Z"}`},
		{"failed", ResolveTimeRangeResponse{Status: ResolveTimeRangeStatusFailed, Error: "End: bad"},
			`{"Status":"failed","Error":"End: bad"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.v)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestTimeframeJSON(t *testing.T) {
	denver := "America/Denver"

	tests := []struct {
		name string
		v    any
		want string
	}{
		{"range with null zone", Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW"},
			`{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":null}`},
		{"range with zone", Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: NewNullable(denver)},
			`{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":"America/Denver"}`},
		{"preview", Timeframe{Kind: TimeframeKindPreview}, `{"Kind":"preview"}`},
		{"preview drops stray fields", Timeframe{Kind: TimeframeKindPreview, Start: "NOW-1h", Timezone: NewNullable(denver)}, `{"Kind":"preview"}`},
		{"empty kind", Timeframe{}, `{"Kind":""}`},
		{"pointer", &Timeframe{Kind: TimeframeKindPreview}, `{"Kind":"preview"}`},
		{"unset launch timeframe is left out", StartSearchRequest{}, ``},
		{"launch timeframe", StartSearchRequest{Timeframe: NewOptional(Timeframe{Kind: TimeframeKindPreview})}, `"Timeframe":{"Kind":"preview"}`},
		{"launch info timeframe is null", SearchLaunchInfo{}, `"Timeframe":null`},
		{"launch info timeframe", SearchLaunchInfo{Timeframe: NewNullable(Timeframe{Kind: TimeframeKindPreview})}, `"Timeframe":{"Kind":"preview"}`},
	}
	for _, tt := range tests {
		for lib, marshal := range map[string]func(any) ([]byte, error){
			"v1": json.Marshal,
			"v2": func(v any) ([]byte, error) { return jsonv2.Marshal(v) },
		} {
			t.Run(tt.name+"/"+lib, func(t *testing.T) {
				got, err := marshal(tt.v)
				if err != nil {
					t.Fatal(err)
				}

				switch tt.v.(type) {
				case StartSearchRequest:
					if tt.want == "" && strings.Contains(string(got), `"Timeframe"`) {
						t.Fatalf("got %s, want no Timeframe", got)
					}

					if !strings.Contains(string(got), tt.want) {
						t.Fatalf("got %s, want it to contain %s", got, tt.want)
					}
				case SearchLaunchInfo:
					if !strings.Contains(string(got), tt.want) {
						t.Fatalf("got %s, want it to contain %s", got, tt.want)
					}
				default:
					if string(got) != tt.want {
						t.Fatalf("got %s, want %s", got, tt.want)
					}
				}
			})
		}
	}
}

func TestTimeframeJSONUnknownKind(t *testing.T) {
	tf := Timeframe{Kind: "relative", Start: "NOW-1h"}

	for lib, marshal := range map[string]func(any) ([]byte, error){
		"v1": json.Marshal,
		"v2": func(v any) ([]byte, error) { return jsonv2.Marshal(v) },
	} {
		t.Run(lib, func(t *testing.T) {
			got, err := marshal(tf)
			if err == nil {
				t.Fatalf("got %s, want an error", got)
			}

			if !strings.Contains(err.Error(), `unknown timeframe kind "relative"`) {
				t.Fatalf("got error %q, want it to name the kind", err)
			}
		})
	}
}

func TestTimeframeDecode(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want Timeframe
	}{
		{"range with null Timezone", `{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":null}`,
			Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW"}},
		{"range with Timezone", `{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":"America/Denver"}`,
			Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: NewNullable("America/Denver")}},
		{"names in any case", `{"kind":"range","start":"NOW-1h","end":"NOW","timezone":"America/Denver"}`,
			Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: NewNullable("America/Denver")}},
		{"preview", `{"Kind":"preview"}`, Timeframe{Kind: TimeframeKindPreview}},
	}

	for lib, unmarshal := range timeframeUnmarshalers {
		for _, tt := range tests {
			t.Run(tt.name+"/"+lib, func(t *testing.T) {
				var got Timeframe
				if err := unmarshal([]byte(tt.in), &got); err != nil {
					t.Fatal(err)
				}

				if got != tt.want {
					t.Fatalf("got %+v, want %+v", got, tt.want)
				}
			})
		}
	}
}

var timeframeUnmarshalers = map[string]func([]byte, any) error{
	"v1": json.Unmarshal,
	"v2": func(b []byte, v any) error { return jsonv2.Unmarshal(b, v, jsoncompat.Opts) },
}

func TestTimeframeDecodeMissingTimezone(t *testing.T) {
	tests := []struct {
		name string
		in   string
		into func() any
	}{
		{"range", `{"Kind":"range","Start":"NOW-1h","End":"NOW"}`, func() any { return new(Timeframe) }},
		{"lowercase kind", `{"kind":"range","start":"NOW-1h","end":"NOW"}`, func() any { return new(Timeframe) }},
		{"in an Optional", `{"Timeframe":{"Kind":"range","Start":"NOW-1h","End":"NOW"}}`,
			func() any { return new(struct{ Timeframe Optional[Timeframe] }) }},
		{"in a Nullable", `{"Timeframe":{"Kind":"range","Start":"NOW-1h","End":"NOW"}}`,
			func() any { return new(struct{ Timeframe Nullable[Timeframe] }) }},
		{"in a map", `{"a":{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":null},"b":{"Kind":"range","Start":"NOW-1h","End":"NOW"}}`,
			func() any { return new(map[string]Timeframe) }},
		{"behind a pointer", `{"Kind":"range","Start":"NOW-1h","End":"NOW"}`, func() any { return new(*Timeframe) }},
	}

	for lib, unmarshal := range timeframeUnmarshalers {
		for _, tt := range tests {
			t.Run(lib+"/"+tt.name, func(t *testing.T) {
				err := unmarshal([]byte(tt.in), tt.into())
				if !errors.Is(err, ErrTimezoneRequired) {
					t.Fatalf("got %v, want %v", err, ErrTimezoneRequired)
				}
			})
		}
	}
}

func TestTimeframeDecodePreviewWithoutTimezone(t *testing.T) {
	for lib, unmarshal := range timeframeUnmarshalers {
		t.Run(lib, func(t *testing.T) {
			var got Timeframe
			if err := unmarshal([]byte(`{"Kind":"preview"}`), &got); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTimeframeDecodeBadTimezone(t *testing.T) {
	for lib, unmarshal := range timeframeUnmarshalers {
		t.Run(lib, func(t *testing.T) {
			var got Timeframe
			err := unmarshal([]byte(`{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":7}`), &got)
			if err == nil || !strings.Contains(err.Error(), "Timezone") {
				t.Fatalf("got %v, want a Timezone error", err)
			}
		})
	}
}

func TestTimeframeRoundTrip(t *testing.T) {
	denver := "America/Denver"

	for _, tf := range []Timeframe{
		{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW"},
		{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: NewNullable(denver)},
		{Kind: TimeframeKindPreview},
	} {
		b, err := jsonv2.Marshal(tf)
		if err != nil {
			t.Fatal(err)
		}

		var got Timeframe
		if err := jsonv2.Unmarshal(b, &got); err != nil {
			t.Fatalf("%s: %v", b, err)
		}

		if got != tf {
			t.Fatalf("got %+v, want %+v", got, tf)
		}
	}
}

func TestTimeframeRange(t *testing.T) {
	denver := "America/Denver"

	got, ok := Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: NewNullable(denver)}.Range()
	if !ok || got.Kind != TimeframeKindRange || got.Start != "NOW-1h" || got.End != "NOW" || got.Timezone.Value() != denver {
		t.Fatalf("got %+v %v, want the range", got, ok)
	}

	if _, ok := (Timeframe{Kind: TimeframeKindPreview}).Range(); ok {
		t.Fatal("a preview is not a range")
	}
}
