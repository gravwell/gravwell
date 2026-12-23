/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestAssetFileTypeConstants(t *testing.T) {
	tests := []struct {
		typ  AssetFileType
		want string
	}{
		{AssetFileTypeActionable, "actionable"},
		{AssetFileTypeAgent, "agent"},
		{AssetFileTypeAgentSkill, "agent-skill"},
		{AssetFileTypeAlert, "alert"},
		{AssetFileTypeAutoExtractor, "auto-extractor"},
		{AssetFileTypeDashboard, "dashboard"},
		{AssetFileTypeFlow, "flow"},
		{AssetFileTypeMacro, "macro"},
		{AssetFileTypePlaybook, "playbook"},
		{AssetFileTypeSavedQuery, "saved-query"},
		{AssetFileTypeScheduledScript, "scheduled-script"},
		{AssetFileTypeScheduledSearch, "scheduled-search"},
		{AssetFileTypeTemplate, "template"},
		{AssetFileTypeToken, "token"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if string(tt.typ) != tt.want {
				t.Errorf("got %q, want %q", tt.typ, tt.want)
			}
		})
	}
}

func TestAssetFileRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		in   AssetFile
	}{
		{"object", AssetFile{Type: AssetFileTypeMacro, Version: "1", Asset: json.RawMessage(`{"Name":"m","Expansion":"tag=*"}`)}},
		{"nested", AssetFile{Type: AssetFileTypeAgent, Version: "2", Asset: json.RawMessage(`{"A":{"B":[1,2,{"C":null}]}}`)}},
		{"unknown fields kept", AssetFile{Type: AssetFileTypeToken, Version: "1", Asset: json.RawMessage(`{"Future":true}`)}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(tt.in)
			if err != nil {
				t.Fatal(err)
			}

			var got AssetFile
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}

			if got.Type != tt.in.Type || got.Version != tt.in.Version {
				t.Errorf("got %+v, want %+v", got, tt.in)
			}

			if !bytes.Equal(got.Asset, tt.in.Asset) {
				t.Errorf("asset bytes = %s, want %s", got.Asset, tt.in.Asset)
			}
		})
	}
}
