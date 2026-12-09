/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package kits

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gravwell/gravwell/v4/client/types"
)

// Kits are written with encoding/json (v1), so the packed timeframe must survive it.
func TestPackSavedQuerySuggestedTimeframe(t *testing.T) {
	losAngeles := "America/Los_Angeles"

	tests := []struct {
		name string
		tf   types.Nullable[types.Timeframe]
		want string
	}{
		{"null", types.Nullable[types.Timeframe]{}, `"SuggestedTimeframe":null`},
		{"range", types.NewNullable(types.Timeframe{Kind: types.TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: types.NewNullable(losAngeles)}),
			`"SuggestedTimeframe":{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":"America/Los_Angeles"}`},
		{"preview", types.NewNullable(types.Timeframe{Kind: types.TimeframeKindPreview}), `"SuggestedTimeframe":{"Kind":"preview"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sq := types.SavedQuery{Query: "tag=gravwell", SuggestedTimeframe: tt.tf,
				Name: "saved query"}

			packed := PackSavedQuery(sq)
			if err := packed.Validate(); err != nil {
				t.Fatal(err)
			}

			b, err := json.Marshal(packed)
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(string(b), tt.want) {
				t.Fatalf("got %s, want it to contain %s", b, tt.want)
			}

			var got PackedSavedQuery
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}

			if !got.SuggestedTimeframe.Equal(tt.tf) {
				t.Fatalf("got %v, want %v", got.SuggestedTimeframe, tt.tf)
			}
		})
	}
}
