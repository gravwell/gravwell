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
	"strings"
	"testing"
	"time"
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
		{"nil zone is null", RangeTimeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW"},
			`{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":null}`},
		{"zone", RangeTimeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: &denver},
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
		{"range with nil zone", Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW"},
			`{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":null}`},
		{"range with zone", Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: &denver},
			`{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":"America/Denver"}`},
		{"preview", Timeframe{Kind: TimeframeKindPreview}, `{"Kind":"preview"}`},
		{"preview drops stray fields", Timeframe{Kind: TimeframeKindPreview, Start: "NOW-1h", Timezone: &denver}, `{"Kind":"preview"}`},
		{"empty kind", Timeframe{}, `{"Kind":""}`},
		{"pointer", &Timeframe{Kind: TimeframeKindPreview}, `{"Kind":"preview"}`},
		{"nil launch timeframe is left out", StartSearchRequest{}, ``},
		{"launch info timeframe is null", SearchLaunchInfo{}, `"Timeframe":null`},
		{"launch info timeframe", SearchLaunchInfo{Timeframe: &Timeframe{Kind: TimeframeKindPreview}}, `"Timeframe":{"Kind":"preview"}`},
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
					if strings.Contains(string(got), `"Timeframe"`) {
						t.Fatalf("got %s, want no Timeframe", got)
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
		{"range without Timezone", `{"Kind":"range","Start":"NOW-1h","End":"NOW"}`,
			Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW"}},
		{"range with null Timezone", `{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":null}`,
			Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW"}},
		{"preview", `{"Kind":"preview"}`, Timeframe{Kind: TimeframeKindPreview}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got Timeframe
			if err := json.Unmarshal([]byte(tt.in), &got); err != nil {
				t.Fatal(err)
			}

			if got.Kind != tt.want.Kind || got.Start != tt.want.Start || got.End != tt.want.End || got.Timezone != nil {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestTimeframeRange(t *testing.T) {
	denver := "America/Denver"

	got, ok := Timeframe{Kind: TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: &denver}.Range()
	if !ok || got.Kind != TimeframeKindRange || got.Start != "NOW-1h" || got.End != "NOW" || got.Timezone != &denver {
		t.Fatalf("got %+v %v, want the range", got, ok)
	}

	if _, ok := (Timeframe{Kind: TimeframeKindPreview}).Range(); ok {
		t.Fatal("a preview is not a range")
	}
}
