/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package client

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gravwell/gravwell/v4/client/types"
)

var allAssetFileTypes = []types.AssetFileType{
	types.AssetFileTypeActionable,
	types.AssetFileTypeAgent,
	types.AssetFileTypeAgentSkill,
	types.AssetFileTypeAlert,
	types.AssetFileTypeAutoExtractor,
	types.AssetFileTypeDashboard,
	types.AssetFileTypeFlow,
	types.AssetFileTypeMacro,
	types.AssetFileTypePlaybook,
	types.AssetFileTypeSavedQuery,
	types.AssetFileTypeScheduledScript,
	types.AssetFileTypeScheduledSearch,
	types.AssetFileTypeTemplate,
	types.AssetFileTypeToken,
}

func TestAssetRoutes(t *testing.T) {
	tests := []struct {
		typ      types.AssetFileType
		download string
		upload   string
	}{
		{types.AssetFileTypeActionable, "/api/actionables/x/download", "/api/upload/actionable"},
		{types.AssetFileTypeAgent, "/api/agents/x/download", "/api/upload/agent"},
		{types.AssetFileTypeAgentSkill, "/api/agent-skills/x/download", "/api/upload/agent-skill"},
		{types.AssetFileTypeAlert, "/api/alerts/x/download", "/api/upload/alert"},
		{types.AssetFileTypeAutoExtractor, "/api/auto-extractors/x/download", "/api/upload/auto-extractors"},
		{types.AssetFileTypeDashboard, "/api/dashboards/x/download", "/api/upload/dashboard"},
		{types.AssetFileTypeFlow, "/api/flows/x/download", "/api/upload/flow"},
		{types.AssetFileTypeMacro, "/api/macros/x/download", "/api/upload/macro"},
		{types.AssetFileTypePlaybook, "/api/playbooks/x/download", "/api/upload/playbook"},
		{types.AssetFileTypeSavedQuery, "/api/saved-queries/x/download", "/api/upload/saved-query"},
		{types.AssetFileTypeScheduledScript, "/api/scheduled-scripts/x/download", "/api/upload/scheduled-script"},
		{types.AssetFileTypeScheduledSearch, "/api/scheduled-searches/x/download", "/api/upload/scheduled-search"},
		{types.AssetFileTypeTemplate, "/api/templates/x/download", "/api/upload/template"},
		{types.AssetFileTypeToken, "/api/tokens/x/download", "/api/upload/token"},
	}

	for _, tt := range tests {
		t.Run(string(tt.typ), func(t *testing.T) {
			got, err := assetIdDownloadUrl(tt.typ, "x")
			if err != nil {
				t.Fatal(err)
			}

			if got != tt.download {
				t.Errorf("download url = %q, want %q", got, tt.download)
			}

			got, err = uploadAssetUrl(tt.typ)
			if err != nil {
				t.Fatal(err)
			}

			if got != tt.upload {
				t.Errorf("upload url = %q, want %q", got, tt.upload)
			}
		})
	}

	if len(tests) != len(allAssetFileTypes) {
		t.Errorf("table has %d types, want %d", len(tests), len(allAssetFileTypes))
	}

	for _, typ := range allAssetFileTypes {
		if _, ok := assetFileCollections[typ]; !ok {
			t.Errorf("no collection for %q", typ)
		}
	}

	if len(assetFileCollections) != len(allAssetFileTypes) {
		t.Errorf("collection map has %d entries, want %d", len(assetFileCollections), len(allAssetFileTypes))
	}
}

func TestDownloadAsset(t *testing.T) {
	t.Run("returns body bytes for every type", func(t *testing.T) {
		for _, typ := range allAssetFileTypes {
			want := []byte(`{"Type":"` + string(typ) + `"}`)
			var gotMethod, gotPath string

			mux := http.NewServeMux()
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				w.Write(want)
			})
			c := newTestClient(t, mux)

			got, err := c.DownloadAsset(typ, "abc")
			if err != nil {
				t.Fatalf("%s: %v", typ, err)
			}

			if !bytes.Equal(got, want) {
				t.Errorf("%s: body = %q, want %q", typ, got, want)
			}

			wantPath, _ := assetIdDownloadUrl(typ, "abc")
			if gotMethod != http.MethodGet || gotPath != wantPath {
				t.Errorf("%s: request = %s %s, want GET %s", typ, gotMethod, gotPath, wantPath)
			}
		}
	})

	t.Run("404 is ErrNotFound", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
		c := newTestClient(t, mux)

		_, err := c.DownloadAsset(types.AssetFileTypeMacro, "abc")
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("400 is ClientError with body text", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "bad asset", http.StatusBadRequest)
		})
		c := newTestClient(t, mux)

		_, err := c.DownloadAsset(types.AssetFileTypeMacro, "abc")

		var ce *ClientError
		if !errors.As(err, &ce) {
			t.Fatalf("err = %v, want *ClientError", err)
		}

		if ce.StatusCode != http.StatusBadRequest || !strings.Contains(ce.Error(), "bad asset") {
			t.Errorf("err = %v, want 400 with body text", err)
		}
	})

	t.Run("unknown type sends no request", func(t *testing.T) {
		called := false
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			called = true
		})
		c := newTestClient(t, mux)

		_, err := c.DownloadAsset("bogus", "abc")
		if err == nil || !strings.Contains(err.Error(), `unknown asset file type "bogus"`) {
			t.Errorf("err = %v, want unknown asset file type", err)
		}

		if called {
			t.Error("request was sent for unknown type")
		}
	})

	t.Run("empty id is ErrEmptyID", func(t *testing.T) {
		c := newTestClient(t, http.NewServeMux())

		_, err := c.DownloadAsset(types.AssetFileTypeMacro, "")
		if !errors.Is(err, ErrEmptyID) {
			t.Errorf("err = %v, want ErrEmptyID", err)
		}
	})

	t.Run("not logged in", func(t *testing.T) {
		c := newTestClient(t, http.NewServeMux())
		c.state = STATE_LOGGED_OFF

		_, err := c.DownloadAsset(types.AssetFileTypeMacro, "abc")
		if !errors.Is(err, ErrNoLogin) {
			t.Errorf("err = %v, want ErrNoLogin", err)
		}
	})
}

func TestUploadAsset(t *testing.T) {
	content := []byte(`{"Type":"macro","Version":"1","Asset":{}}`)

	tests := []struct {
		name    string
		status  int
		respond string
		wantErr func(error) bool
	}{
		{"201 created", http.StatusCreated, `{"ID":"new"}`, nil},
		{"200 ok", http.StatusOK, `{"ID":"old"}`, nil},
		{"400 is ClientError", http.StatusBadRequest, "bad file", func(err error) bool {
			var ce *ClientError
			return errors.As(err, &ce) && ce.StatusCode == http.StatusBadRequest && strings.Contains(ce.Error(), "bad file")
		}},
		{"401 is ErrNotAuthed", http.StatusUnauthorized, "", func(err error) bool { return errors.Is(err, ErrNotAuthed) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath, gotPart string
			var gotContent []byte

			mux := http.NewServeMux()
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path

				mr, err := r.MultipartReader()
				if err != nil {
					t.Errorf("multipart: %v", err)
					return
				}

				p, err := mr.NextPart()
				if err != nil {
					t.Errorf("next part: %v", err)
					return
				}

				gotPart = p.FormName()
				gotContent, _ = io.ReadAll(p)

				w.WriteHeader(tt.status)
				io.WriteString(w, tt.respond)
			})
			c := newTestClient(t, mux)

			got, err := c.UploadAsset(types.AssetFileTypeMacro, bytes.NewReader(content))

			if gotMethod != http.MethodPost || gotPath != "/api/upload/macro" {
				t.Errorf("request = %s %s, want POST /api/upload/macro", gotMethod, gotPath)
			}

			if gotPart != "file" || !bytes.Equal(gotContent, content) {
				t.Errorf("part %q = %q, want file part with uploaded content", gotPart, gotContent)
			}

			if tt.wantErr != nil {
				if !tt.wantErr(err) {
					t.Errorf("err = %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if string(got) != tt.respond {
				t.Errorf("body = %q, want %q", got, tt.respond)
			}
		})
	}

	t.Run("unknown type sends no request", func(t *testing.T) {
		called := false
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			called = true
		})
		c := newTestClient(t, mux)

		_, err := c.UploadAsset("bogus", bytes.NewReader(content))
		if err == nil || !strings.Contains(err.Error(), `unknown asset file type "bogus"`) {
			t.Errorf("err = %v, want unknown asset file type", err)
		}

		if called {
			t.Error("request was sent for unknown type")
		}
	})

	t.Run("not logged in", func(t *testing.T) {
		c := newTestClient(t, http.NewServeMux())
		c.state = STATE_LOGGED_OFF

		_, err := c.UploadAsset(types.AssetFileTypeMacro, bytes.NewReader(content))
		if !errors.Is(err, ErrNoLogin) {
			t.Errorf("err = %v, want ErrNoLogin", err)
		}
	})
}

func TestUploadExtractions(t *testing.T) {
	content := []byte("[ExtractorEntry]\nTag=foo\n")

	tests := []struct {
		name       string
		labels     []string
		wantLabels string
		status     int
		respond    string
		wantNames  []string
		wantErr    func(error) bool
	}{
		{"labels given", []string{"a", "b"}, `["a","b"]`, http.StatusOK, `[{"Name":"one"},{"Name":"two"}]`, []string{"one", "two"}, nil},
		{"nil labels", nil, "", http.StatusOK, `[{"Name":"one"}]`, []string{"one"}, nil},
		{"empty labels", []string{}, "", http.StatusOK, `[]`, nil, nil},
		{"400 passes through", nil, "", http.StatusBadRequest, "bad toml", nil, func(err error) bool {
			var ce *ClientError
			return errors.As(err, &ce) && ce.StatusCode == http.StatusBadRequest && strings.Contains(ce.Error(), "bad toml")
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath, gotLabels string
			var hasLabels bool
			var gotContent []byte

			mux := http.NewServeMux()
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Errorf("parse multipart: %v", err)
					return
				}

				gotLabels, hasLabels = "", false
				if v, ok := r.MultipartForm.Value["labels"]; ok {
					gotLabels, hasLabels = v[0], true
				}

				f, _, err := r.FormFile("file")
				if err != nil {
					t.Errorf("form file: %v", err)
					return
				}
				defer f.Close()
				gotContent, _ = io.ReadAll(f)

				w.WriteHeader(tt.status)
				io.WriteString(w, tt.respond)
			})
			c := newTestClient(t, mux)

			got, err := c.UploadExtractions(content, tt.labels)

			if gotPath != "/api/upload/auto-extractors" {
				t.Errorf("path = %q, want /api/upload/auto-extractors", gotPath)
			}

			if !bytes.Equal(gotContent, content) {
				t.Errorf("content = %q, want %q", gotContent, content)
			}

			if hasLabels != (tt.wantLabels != "") || gotLabels != tt.wantLabels {
				t.Errorf("labels = %q (present %v), want %q", gotLabels, hasLabels, tt.wantLabels)
			}

			if tt.wantErr != nil {
				if !tt.wantErr(err) {
					t.Errorf("err = %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			var names []string
			for _, ax := range got {
				names = append(names, ax.Name)
			}

			if !slices.Equal(names, tt.wantNames) {
				t.Errorf("names = %v, want %v", names, tt.wantNames)
			}
		})
	}
}
