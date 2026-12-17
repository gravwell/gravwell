/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package kits

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/ingesters/utils"
)

var detailsSearch = types.Searchable{Kind: types.SearchableKindQueryString, QueryString: "tag=foo count"}

// detailsTests lists a packed item of each type and the detail fields it
// should give. The test CSV is detected as text/plain.
var detailsTests = []struct {
	name   string
	typ    types.KitAssetType
	packed any
	want   types.KitItem // only the detail fields are compared
}{
	{
		name:   "ax",
		typ:    types.KitAssetAX,
		packed: PackedAX{Module: "json", Params: "foo", Tags: []string{"bar"}},
		want:   types.KitItem{Module: "json"},
	},
	{
		name:   "file",
		typ:    types.KitAssetFile,
		packed: PackedFile{Data: []byte("a,b\n1,2\n"), Size: 999}, // Size is ignored in favor of the data
		want:   types.KitItem{Size: 8, ContentType: "text/plain; charset=utf-8"},
	},
	{
		name:   "resource",
		typ:    types.KitAssetResource,
		packed: PackedResource{Data: []byte("a,b\n1,2\n"), ContentType: "text/csv"},
		want:   types.KitItem{Size: 8, ContentType: "text/csv"},
	},
	{
		name:   "macro",
		typ:    types.KitAssetMacro,
		packed: PackedMacro{Expansion: "tag=foo json bar"},
		want:   types.KitItem{Expansion: "tag=foo json bar"},
	},
	{
		name:   "scheduled search",
		typ:    types.KitAssetScheduledSearch,
		packed: PackedScheduledSearch{Schedule: "*/5 * * * *", Duration: -3600, Search: detailsSearch},
		want:   types.KitItem{Schedule: "*/5 * * * *", Duration: -3600, Search: &detailsSearch},
	},
	{
		name:   "scheduled script",
		typ:    types.KitAssetScheduledScript,
		packed: PackedScheduledScript{Schedule: "0 * * * *", Script: "println(1)"},
		want:   types.KitItem{Schedule: "0 * * * *"},
	},
	{
		name:   "flow",
		typ:    types.KitAssetFlow,
		packed: PackedFlow{Schedule: "0 0 * * *", Flow: "{}"},
		want:   types.KitItem{Schedule: "0 0 * * *"},
	},
	{
		name:   "dashboard has no details",
		typ:    types.KitAssetDashboard,
		packed: PackedDashboard{},
		want:   types.KitItem{},
	},
}

func details(itm types.KitItem) types.KitItem {
	return types.KitItem{
		Module: itm.Module, Size: itm.Size, ContentType: itm.ContentType, Expansion: itm.Expansion,
		Schedule: itm.Schedule, Duration: itm.Duration, Search: itm.Search,
	}
}

func TestFillItemDetails(t *testing.T) {
	for _, tt := range detailsTests {
		t.Run(tt.name, func(t *testing.T) {
			bts, err := json.Marshal(tt.packed)
			if err != nil {
				t.Fatal(err)
			}
			// Start with junk in every detail field to check the values
			// come from the item only.
			itm := types.KitItem{
				ID: "x", Type: tt.typ,
				Module: "junk", Size: 1, ContentType: "junk", Expansion: "junk",
				Schedule: "junk", Duration: 1, Search: &types.Searchable{Kind: types.SearchableKindSavedQuery},
			}
			if err := FillItemDetails(&itm, bytes.NewReader(bts)); err != nil {
				t.Fatal(err)
			}
			if got := details(itm); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			if itm.Tags == nil {
				t.Fatal("Tags is nil, want an empty slice")
			}
		})
	}
}

func TestFillItemDetailsKeepsTags(t *testing.T) {
	itm := types.KitItem{ID: "x", Type: types.KitAssetAX, Tags: []string{"foo"}}
	if err := FillItemDetails(&itm, strings.NewReader(`{"Module":"csv"}`)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(itm.Tags, []string{"foo"}) {
		t.Fatalf("Tags = %v, want [foo]", itm.Tags)
	}
}

func TestFillItemDetailsBadItem(t *testing.T) {
	itm := types.KitItem{ID: "x", Type: types.KitAssetMacro}
	if err := FillItemDetails(&itm, strings.NewReader(`not json`)); err == nil {
		t.Fatal("expected an error for an item that is not JSON")
	}
}

func TestCheckItemDetails(t *testing.T) {
	for _, tt := range detailsTests {
		t.Run(tt.name, func(t *testing.T) {
			bts, err := json.Marshal(tt.packed)
			if err != nil {
				t.Fatal(err)
			}
			itm := types.KitItem{ID: "x", Name: "x", Type: tt.typ}
			if err := FillItemDetails(&itm, bytes.NewReader(bts)); err != nil {
				t.Fatal(err)
			}
			// Round trip the item through JSON, as a manifest does, and
			// decode the packed item as an install does.
			mf, err := json.Marshal(itm)
			if err != nil {
				t.Fatal(err)
			}
			itm = types.KitItem{}
			if err := json.Unmarshal(mf, &itm); err != nil {
				t.Fatal(err)
			}
			packed := reflect.New(reflect.TypeOf(tt.packed)).Interface()
			if err := json.Unmarshal(bts, packed); err != nil {
				t.Fatal(err)
			}
			if err := CheckItemDetails(itm, packed); err != nil {
				t.Fatalf("matching item: %v", err)
			}

			// Any change to a detail field is a mismatch.
			itm.Expansion += "junk"
			if err := CheckItemDetails(itm, packed); !errors.Is(err, ErrItemDetailsMismatch) {
				t.Fatalf("changed item: got %v, want ErrItemDetailsMismatch", err)
			}
		})
	}
}

func TestCheckItemDetailsSearch(t *testing.T) {
	packed := &PackedScheduledSearch{Schedule: "* * * * *", Duration: -60, Search: detailsSearch}
	other := detailsSearch
	other.QueryString = "tag=bar count"
	itm := types.KitItem{ID: "x", Type: types.KitAssetScheduledSearch, Schedule: "* * * * *", Duration: -60, Search: &other}
	if err := CheckItemDetails(itm, packed); !errors.Is(err, ErrItemDetailsMismatch) {
		t.Fatalf("got %v, want ErrItemDetailsMismatch", err)
	}
}

// TestBuilderFillsItemDetails checks that both ways of adding an item put its
// details in the manifest.
func TestBuilderFillsItemDetails(t *testing.T) {
	dir := t.TempDir()
	pb, err := NewBuilderFile(defCfg, filepath.Join(dir, "kit"))
	if err != nil {
		t.Fatal(err)
	}

	macro, err := json.Marshal(PackedMacro{Name: "m", Expansion: "tag=foo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := pb.Add(types.KitItem{Name: "m", ID: "m", Type: types.KitAssetMacro}, macro); err != nil {
		t.Fatal(err)
	}

	res, err := json.Marshal(PackedResource{Name: "r", Data: []byte("hello"), ContentType: "text/csv"})
	if err != nil {
		t.Fatal(err)
	}
	pth := filepath.Join(dir, "r")
	if err := os.WriteFile(pth, res, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(pth)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := pb.AddFile(types.KitItem{Name: "r", ID: "r", Type: types.KitAssetResource}, f); err != nil {
		t.Fatal(err)
	}

	items := pb.Manifest().Items
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}
	if got, want := details(items[0]), (types.KitItem{Expansion: "tag=foo"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("macro details: got %+v, want %+v", got, want)
	}
	if got, want := details(items[1]), (types.KitItem{Size: 5, ContentType: "text/csv"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("resource details: got %+v, want %+v", got, want)
	}

	// AddFile reads the file for the details; the item it packs must still
	// be the whole file, which Verify checks against the hash.
	if err := pb.WriteManifest(nil); err != nil {
		t.Fatal(err)
	}
	if err := pb.Close(); err != nil {
		t.Fatal(err)
	}
	fin, err := utils.OpenFileReader(filepath.Join(dir, "kit"))
	if err != nil {
		t.Fatal(err)
	}
	defer fin.Close()
	pr, err := NewReader(fin, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pr.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestBuilderRejectsBadItem(t *testing.T) {
	pb, err := NewBuilderFile(defCfg, filepath.Join(t.TempDir(), "kit"))
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Abort()
	if err := pb.Add(types.KitItem{Name: "m", ID: "m", Type: types.KitAssetMacro}, []byte("not json")); err == nil {
		t.Fatal("expected an error for an item that is not JSON")
	}
}
