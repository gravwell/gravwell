/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import (
	"encoding/json/v2"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestDashboardSearchLaunchRequestValidate(t *testing.T) {
	good := Timeframe{Kind: TimeframeKindRange, Start: "now-1h", End: "now"}
	bad := Timeframe{Kind: TimeframeKindRange, Start: "now-1h"}

	tests := []struct {
		name    string
		req     DashboardSearchLaunchRequest
		wantErr string
	}{
		{"empty", DashboardSearchLaunchRequest{}, ""},
		{"all set", DashboardSearchLaunchRequest{
			Timeframe:        NewOptional(good),
			SearchTimeframes: map[string]Timeframe{"a": good, "b": {Kind: TimeframeKindPreview}},
			Variables:        map[string]string{"%%IP%%": "10.0.0.1", "HOST": ""},
		}, ""},
		{"empty variable name", DashboardSearchLaunchRequest{Variables: map[string]string{"": "x"}}, "empty name"},
		// the server checks the timeframes
		{"bad timeframe", DashboardSearchLaunchRequest{Timeframe: NewOptional(bad), SearchTimeframes: map[string]Timeframe{"a": bad}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkErr(t, tt.req.Validate(), tt.wantErr)
		})
	}
}

// checkErr wants no error when want is empty, else an error containing want.
func checkErr(t *testing.T, err error, want string) {
	t.Helper()

	if want == "" {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("want error containing %q, got %v", want, err)
	}
}

func TestDashboardTileCreate(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantErr   error
		wantStats string // the tile's Stats as a response sends it
	}{
		{"no stats", `{"Name":"a"}`, nil, `null`},
		{"stats without bins", `{"Stats":{"Operations":[{"Operation":"count"}]}}`, nil,
			`{"Operations":[{"Operation":"count"}],"Over":null}`},
		{"stats with bins", `{"Stats":{"Operations":[{"Operation":"count"}],"Over":{"Count":5}}}`, nil,
			`{"Operations":[{"Operation":"count"}],"Over":{"Count":5}}`},
		{"empty operations", `{"Stats":{"Operations":[]}}`, ErrResultsRequestStatsNeedsOperation, ""},
		{"operations left out", `{"Stats":{}}`, ErrResultsRequestStatsNeedsOperation, ""},
		{"zero bins", `{"Stats":{"Operations":[{"Operation":"count"}],"Over":{"Count":0}}}`,
			ErrResultsRequestStatsOverCountLow, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c DashboardTileCreate
			err := json.Unmarshal([]byte(tt.body), &c)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("unmarshal error = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			tile := c.ToTile()
			got, err := json.Marshal(tile.Stats)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.wantStats {
				t.Errorf("Stats = %s, want %s", got, tt.wantStats)
			}
			if back := tile.ToCreate(); !reflect.DeepEqual(back, c) {
				t.Errorf("ToCreate = %+v, want the create that was sent, %+v", back, c)
			}
		})
	}
}
