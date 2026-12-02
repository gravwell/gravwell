/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package client

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gravwell/gravwell/v4/client/types"
)

func TestResolveTimeRangeKind(t *testing.T) {
	tests := []struct {
		name string
		kind types.TimeframeKind
		want types.TimeframeKind
	}{
		{"unset defaults to range", "", types.TimeframeKindRange},
		{"set is kept", types.TimeframeKindRange, types.TimeframeKindRange},
		{"unknown is sent as is", "preview", "preview"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got types.ResolveTimeRangeRequest
			mux := http.NewServeMux()
			mux.HandleFunc(RESOLVE_TIME_RANGE_URL, func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Errorf("decode request: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"Status":"failed","Error":"End: bad"}`))
			})
			c := newTestClient(t, mux)

			resp, err := c.ResolveTimeRange(types.RangeTimeframe{Kind: tt.kind, Start: "NOW-1h", End: "NOW"})
			if err != nil {
				t.Fatalf("ResolveTimeRange: %v", err)
			}

			if got.Timeframe == nil || got.Timeframe.Kind != tt.want {
				t.Errorf("sent Timeframe %+v, want Kind %q", got.Timeframe, tt.want)
			}
			if resp.Status != types.ResolveTimeRangeStatusFailed || resp.Error != "End: bad" {
				t.Errorf("response = %+v", resp)
			}
		})
	}
}
