/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/stretchr/testify/require"
)

var (
	losAngeles    = "America/Los_Angeles"
	rangeTF       = types.Timeframe{Kind: types.TimeframeKindRange, Start: "NOW-1h", End: "NOW", Timezone: types.NewNullable(losAngeles)}
	rangeTFJSON   = `{"Kind":"range","Start":"NOW-1h","End":"NOW","Timezone":"America/Los_Angeles"}`
	previewTF     = types.Timeframe{Kind: types.TimeframeKindPreview}
	previewTFJSON = `{"Kind":"preview"}`
)

// suggestedTimeframeJSON returns the raw SuggestedTimeframe member of b, and whether it was present.
func suggestedTimeframeJSON(t *testing.T, b []byte) (string, bool) {
	t.Helper()

	var members map[string]jsontext.Value
	require.NoError(t, json.Unmarshal(b, &members))

	v, ok := members["SuggestedTimeframe"]

	return string(v), ok
}

func TestSavedQuerySuggestedTimeframeJSON(t *testing.T) {
	tests := []struct {
		name string
		tf   types.Nullable[types.Timeframe]
		want string
	}{
		{"null", types.Nullable[types.Timeframe]{}, "null"},
		{"range", types.NewNullable(rangeTF), rangeTFJSON},
		{"preview", types.NewNullable(previewTF), previewTFJSON},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(types.SavedQuery{Query: "tag=gravwell", SuggestedTimeframe: tt.tf})
			require.NoError(t, err)

			got, ok := suggestedTimeframeJSON(t, b)
			require.True(t, ok, "SuggestedTimeframe must always be sent")
			require.JSONEq(t, tt.want, got)

			var sq types.SavedQuery
			require.NoError(t, json.Unmarshal(b, &sq))
			require.True(t, tt.tf.Equal(sq.SuggestedTimeframe), "got %v, want %v", sq.SuggestedTimeframe, tt.tf)
		})
	}

	t.Run("missing is null", func(t *testing.T) {
		var sq types.SavedQuery
		require.NoError(t, json.Unmarshal([]byte(`{"Query":"tag=gravwell"}`), &sq))
		require.True(t, sq.SuggestedTimeframe.IsNull())
	})
}

func TestSavedQueryPatchSuggestedTimeframeJSON(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantOmitted bool
		wantNull    bool
		want        types.Timeframe
	}{
		{name: "omitted", body: `{}`, wantOmitted: true},
		{name: "null", body: `{"SuggestedTimeframe":null}`, wantNull: true},
		{name: "range", body: `{"SuggestedTimeframe":` + rangeTFJSON + `}`, want: rangeTF},
		{name: "preview", body: `{"SuggestedTimeframe":` + previewTFJSON + `}`, want: previewTF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var patch types.SavedQueryPatch
			require.NoError(t, json.Unmarshal([]byte(tt.body), &patch))
			requireNPState(t, patch.SuggestedTimeframe, tt.wantOmitted, tt.wantNull)
			require.Equal(t, tt.want, patch.SuggestedTimeframe.Value())

			b, err := json.Marshal(patch)
			require.NoError(t, err)

			got, ok := suggestedTimeframeJSON(t, b)
			require.Equal(t, !tt.wantOmitted, ok, "SuggestedTimeframe sent")

			if ok {
				want, _ := suggestedTimeframeJSON(t, []byte(tt.body))
				require.JSONEq(t, want, got)
			}
		})
	}
}

func TestSavedQueryToPatchSuggestedTimeframe(t *testing.T) {
	tests := []struct {
		name string
		tf   types.Nullable[types.Timeframe]
	}{
		{"null", types.Nullable[types.Timeframe]{}},
		{"range", types.NewNullable(rangeTF)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			patch := types.SavedQuery{SuggestedTimeframe: tt.tf}.ToPatch()
			requireNPState(t, patch.SuggestedTimeframe, false, tt.tf.IsNull())

			// start from the opposite state, so that Apply has to change it
			dst := types.NewNullable(previewTF)
			if !tt.tf.IsNull() {
				dst.SetNull()
			}

			patch.SuggestedTimeframe.Apply(&dst)
			require.True(t, tt.tf.Equal(dst), "got %v, want %v", dst, tt.tf)
		})
	}
}
