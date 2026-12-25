/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/client/types/kits"
)

// TestScheduledSearchWriteReadRoundTrip confirms writeScheduledSearch/readScheduledSearch
// round-trip both Search kinds, and specifically that a saved_query search never gets a
// sibling ".search" file written for it (it has no text to break out), while a
// query_string search does.
func TestScheduledSearchWriteReadRoundTrip(t *testing.T) {
	tests := []struct {
		name           string
		search         types.Searchable
		wantSearchFile bool
	}{
		{
			"query_string writes a .search file",
			types.Searchable{Kind: types.SearchableKindQueryString, QueryString: "tag=default"},
			true,
		},
		{
			"saved_query writes no .search file",
			types.Searchable{Kind: types.SearchableKindSavedQuery, ID: "saved-query-id"},
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			id := "ss1"
			in := kits.PackedScheduledSearch{
				Name:     "test search",
				Schedule: "* * * * *",
				Duration: -60,
				ID:       id,
				Search:   tt.search,
			}

			if err := writeScheduledSearch(dir, id, in); err != nil {
				t.Fatalf("writeScheduledSearch failed: %v", err)
			}

			searchPath := filepath.Join(dir, "scheduled", id+".search")
			_, statErr := os.Stat(searchPath)
			gotSearchFile := statErr == nil
			if gotSearchFile != tt.wantSearchFile {
				t.Fatalf("expected .search file present=%v, got present=%v (stat err: %v)", tt.wantSearchFile, gotSearchFile, statErr)
			}

			out, err := readScheduledSearch(dir, id)
			if err != nil {
				t.Fatalf("readScheduledSearch failed: %v", err)
			}
			if out.Search != tt.search {
				t.Fatalf("round trip did not preserve Search: got %+v, want %+v", out.Search, tt.search)
			}
			if out.Name != in.Name || out.Schedule != in.Schedule || out.Duration != in.Duration {
				t.Fatalf("round trip did not preserve other fields: got %+v, want %+v", out, in)
			}
		})
	}
}

// TestWriteManifestClearsItemDetails confirms the working-copy MANIFEST leaves
// out the item details, which pack sets again from the item files, and does
// not change the caller's items.
func TestWriteManifestClearsItemDetails(t *testing.T) {
	t.Chdir(t.TempDir())
	itm := types.KitItem{Name: "m", ID: "m", Type: types.KitAssetMacro, Hash: "abc", Expansion: "tag=foo"}
	mf := kits.Manifest{ID: "io.test", Name: "test", Items: []types.KitItem{itm}}
	if err := writeManifest(mf); err != nil {
		t.Fatal(err)
	}
	if mf.Items[0].Expansion != "tag=foo" {
		t.Fatal("writeManifest changed the caller's items")
	}
	got, err := readManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("got %d items, want 1", len(got.Items))
	}
	want := itm
	want.Expansion = ""
	if g := got.Items[0]; g.Name != want.Name || g.ID != want.ID || g.Hash != want.Hash || g.Expansion != "" {
		t.Fatalf("got %+v, want %+v", g, want)
	}
}

// tests that pack reads a license from the file unpack writes, named for ID, not Name.
// packKit and unpackKit call log.Fatal on failure, so a regression ends the test binary.
func TestLicensePackUnpackRoundTrip(t *testing.T) {
	const text = "license text"
	itm := types.KitItem{Name: "BSD 2-Clause", ID: "license-id", Type: types.KitAssetLicense}

	src := t.TempDir()
	t.Chdir(src)
	mf := kits.Manifest{ID: "io.test", Name: "test", Version: 1, Items: []types.KitItem{itm}}
	if err := writeManifest(mf); err != nil {
		t.Fatal(err)
	}
	if err := writeLicense(src, itm.ID, []byte(text)); err != nil {
		t.Fatal(err)
	}
	kit := filepath.Join(t.TempDir(), "out.kit")
	packKit([]string{kit})

	dst := t.TempDir()
	t.Chdir(dst)
	unpackKit([]string{kit})
	got, err := readLicense(dst, itm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != text {
		t.Fatalf("got license %q, want %q", got, text)
	}
}

// tests that everything in the MANIFEST but the item hashes and details, which
// pack sets from the item files, is the same after a pack and unpack.
func TestManifestPackUnpackRoundTrip(t *testing.T) {
	src := t.TempDir()
	t.Chdir(src)
	want := kits.Manifest{
		ID:         "io.test",
		Name:       "test",
		Desc:       "a test kit",
		Readme:     "# Test\n\nHow to use this kit.",
		Version:    7,
		MinVersion: types.CanonicalVersion{Major: 5, Minor: 1, Point: 2},
		MaxVersion: types.CanonicalVersion{Major: 6, Minor: 3, Point: 4},
		Icon:       "icon-id",
		Banner:     "banner-id",
		Cover:      "cover-id",
		Items: []types.KitItem{
			{Name: "icon", Description: "an icon", ID: "icon-id", Type: types.KitAssetFile, Tags: []string{"a"}},
			{Name: "banner", ID: "banner-id", Type: types.KitAssetFile, Tags: []string{}},
			{Name: "cover", ID: "cover-id", Type: types.KitAssetFile, Tags: []string{}},
		},
		Dependencies: []types.KitDependency{{KitID: "io.dep", MinVersion: 2}},
		ConfigMacros: []types.KitConfigMacro{{MacroName: "FOO", Description: "a macro", DefaultValue: "x", Type: "TAG"}},
	}
	if err := writeManifest(want); err != nil {
		t.Fatal(err)
	}
	for _, itm := range want.Items {
		if err := writeFile(src, kits.PackedFile{ID: itm.ID, Name: itm.Name, Data: []byte("x"), Size: 1}); err != nil {
			t.Fatal(err)
		}
	}
	kit := filepath.Join(t.TempDir(), "out.kit")
	packKit([]string{kit})

	t.Chdir(t.TempDir())
	unpackKit([]string{kit})
	got, err := readManifest()
	if err != nil {
		t.Fatal(err)
	}
	for i := range got.Items {
		got.Items[i].Hash = ""
	}
	g, w := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := range w.NumField() {
		if name := w.Type().Field(i).Name; w.Field(i).IsZero() {
			t.Errorf("%v is not set, so it is not tested", name)
		} else if !reflect.DeepEqual(g.Field(i).Interface(), w.Field(i).Interface()) {
			t.Errorf("got %v %+v, want %+v", name, g.Field(i), w.Field(i))
		}
	}
}
