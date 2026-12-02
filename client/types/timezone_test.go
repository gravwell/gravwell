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
)

func TestTimeZoneListJSON(t *testing.T) {
	tests := []struct {
		name string
		v    TimeZoneList
		want string
	}{
		{"names", TimeZoneList{Names: []string{"America/Denver", "US/Mountain", "UTC"}},
			`{"Names":["America/Denver","US/Mountain","UTC"]}`},
		{"empty", TimeZoneList{Names: []string{}}, `{"Names":[]}`},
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
