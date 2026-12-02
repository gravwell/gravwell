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
