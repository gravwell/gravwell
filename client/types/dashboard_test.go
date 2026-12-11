/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import (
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
