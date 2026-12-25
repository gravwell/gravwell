/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/client/types/kits"
)

// removeTestTypes is every item type packKit handles.
var removeTestTypes = []types.KitAssetType{
	types.KitAssetResource, types.KitAssetMacro, types.KitAssetScheduledSearch,
	types.KitAssetScheduledScript, types.KitAssetFlow, types.KitAssetDashboard,
	types.KitAssetTemplate, types.KitAssetActionable, types.KitAssetAX,
	types.KitAssetFile, types.KitAssetSavedQuery, types.KitAssetPlaybook,
	types.KitAssetAgent, types.KitAssetAgentSkill, types.KitAssetAlert,
	types.KitAssetLicense,
}

func testItem(tp types.KitAssetType, n string) types.KitItem {
	return types.KitItem{Type: tp, ID: string(tp) + "-id" + n, Name: string(tp) + "-name" + n}
}

// writeTestItem writes the files of an item the way unpack does.
func writeTestItem(t *testing.T, itm types.KitItem) {
	t.Helper()
	var err error
	switch itm.Type {
	case types.KitAssetResource:
		err = writeResource(".", kits.PackedResource{ID: itm.ID, Name: itm.Name, Data: []byte("x"), Size: 1})
	case types.KitAssetMacro:
		err = writeMacro(".", kits.PackedMacro{ID: itm.ID, Name: itm.Name, Expansion: "x"})
	case types.KitAssetScheduledSearch:
		err = writeScheduledSearch(".", itm.ID, kits.PackedScheduledSearch{ID: itm.ID, Name: itm.Name, Schedule: "* * * * *", Duration: -60,
			Search: types.Searchable{Kind: types.SearchableKindQueryString, QueryString: "tag=x"}})
	case types.KitAssetScheduledScript:
		err = writeScheduledScript(".", itm.ID, kits.PackedScheduledScript{ID: itm.ID, Name: itm.Name, Schedule: "* * * * *", Script: "x"})
	case types.KitAssetFlow:
		err = writeFlow(".", itm.ID, kits.PackedFlow{ID: itm.ID, Name: itm.Name, Schedule: "* * * * *", Flow: "{}"})
	case types.KitAssetDashboard:
		err = writeDashboard(".", itm.ID, kits.PackedDashboard{ID: itm.ID, Name: itm.Name})
	case types.KitAssetTemplate:
		err = writeTemplate(".", itm.ID, kits.PackedUserTemplate{ID: itm.ID, Name: itm.Name, Query: "tag=x"})
	case types.KitAssetActionable:
		err = genericWrite(".", itm, kits.PackedActionable{ID: itm.ID, Name: itm.Name})
	case types.KitAssetAX:
		err = writeExtractor(".", itm.ID, kits.PackedAX{ID: itm.ID, Name: itm.Name, Module: "csv", Params: "x", Args: "y", Tags: []string{"x"}})
	case types.KitAssetFile:
		err = writeFile(".", kits.PackedFile{ID: itm.ID, Name: itm.Name, Data: []byte("x"), Size: 1})
	case types.KitAssetSavedQuery:
		err = writeSearchLibrary(".", itm.ID, kits.PackedSavedQuery{ID: itm.ID, Name: itm.Name, Query: "tag=x"})
	case types.KitAssetPlaybook:
		err = writePlaybook(".", itm.ID, kits.PackedPlaybook{ID: itm.ID, Name: itm.Name, Body: "x"})
	case types.KitAssetAgent:
		err = writeAgent(".", itm.ID, kits.PackedAgent{ID: itm.ID, Name: itm.Name, Entrypoint: types.NodeSpec{
			Type: types.NodeRouter, Name: "root", Prompt: "x", Inherit: true,
			Children: []*types.NodeSpec{{Type: types.NodeSingle, Name: "a", Description: "a", Prompt: "x"}},
		}})
	case types.KitAssetAgentSkill:
		err = writeAgentSkill(".", itm.ID, kits.PackedAgentSkill{ID: itm.ID, Name: itm.Name, Body: "x"})
	case types.KitAssetAlert:
		err = genericWrite(".", itm, kits.PackedAlert{ID: itm.ID, Name: itm.Name})
	case types.KitAssetLicense:
		err = writeLicense(".", itm.ID, []byte("x"))
	default:
		t.Fatalf("unhandled type %v", itm.Type)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// newTestKit changes to a new directory and writes a MANIFEST with the given
// items there. It does not write the items' files.
func newTestKit(t *testing.T, items ...types.KitItem) kits.Manifest {
	t.Helper()
	t.Chdir(t.TempDir())
	mf := kits.Manifest{ID: "io.test", Name: "test", Version: 1, Items: items}
	if err := writeManifest(mf); err != nil {
		t.Fatal(err)
	}
	return mf
}

// snapshot returns the contents of every file below the working directory.
func snapshot(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		files[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func manifestIDs(t *testing.T) (ids []string) {
	t.Helper()
	mf, err := readManifest()
	if err != nil {
		t.Fatal(err)
	}
	for _, itm := range mf.Items {
		ids = append(ids, itm.ID)
	}
	return
}

// wantUnchanged checks that a removal fails and changes nothing.
func wantUnchanged(t *testing.T, tp types.KitAssetType, id string, wantErr ...string) {
	t.Helper()
	before := snapshot(t)
	err := removeKitItem(tp, id)
	if err == nil {
		t.Fatalf("removing %v %q succeeded, want an error", tp, id)
	}
	for _, s := range wantErr {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not mention %q", err, s)
		}
	}
	after := snapshot(t)
	if len(before) != len(after) {
		t.Errorf("had %d files, now %d", len(before), len(after))
	}
	for p, b := range before {
		if after[p] != b {
			t.Errorf("%v changed", p)
		}
	}
}

// tests that removing one item of each type, by ID and by name, deletes
// exactly the files unpack wrote for it, and that what is left still packs.
func TestRemoveEachType(t *testing.T) {
	for _, tp := range removeTestTypes {
		target := testItem(tp, "1")
		for how, arg := range map[string]string{"ID": target.ID, "name": target.Name} {
			t.Run(string(tp)+" by "+how, func(t *testing.T) {
				var others []types.KitItem
				for _, o := range removeTestTypes {
					others = append(others, testItem(o, "2"))
				}
				newTestKit(t, append([]types.KitItem{target}, others...)...)
				for _, itm := range others {
					writeTestItem(t, itm)
				}
				want := snapshot(t)
				writeTestItem(t, target)
				if len(snapshot(t)) == len(want) {
					t.Fatal("the item has no files")
				}

				if err := removeKitItem(tp, arg); err != nil {
					t.Fatal(err)
				}

				got := snapshot(t)
				delete(got, "MANIFEST")
				delete(want, "MANIFEST")
				if len(got) != len(want) {
					t.Errorf("got %d files, want %d", len(got), len(want))
				}
				for p, b := range want {
					if got[p] != b {
						t.Errorf("%v is gone or changed", p)
					}
				}
				if tp == types.KitAssetAgent {
					if _, err := os.Stat(filepath.Join("agent", target.ID)); !os.IsNotExist(err) {
						t.Errorf("agent directory is still there: %v", err)
					}
				}
				ids := manifestIDs(t)
				if len(ids) != len(others) || slices.Contains(ids, target.ID) {
					t.Errorf("wrong items in MANIFEST: %v", ids)
				}
				packKit([]string{filepath.Join(t.TempDir(), "out.kit")})
			})
		}
	}
}

func TestRemoveNoMatch(t *testing.T) {
	itm := testItem(types.KitAssetPlaybook, "")
	newTestKit(t, itm)
	writeTestItem(t, itm)
	wantUnchanged(t, types.KitAssetPlaybook, "nope", "nope")
	wantUnchanged(t, types.KitAssetDashboard, itm.ID, itm.ID)
	wantUnchanged(t, "bogus", itm.ID, "Unknown item type bogus")
}

func TestRemoveAmbiguousName(t *testing.T) {
	a := types.KitItem{Type: types.KitAssetPlaybook, ID: "a", Name: "same"}
	b := types.KitItem{Type: types.KitAssetPlaybook, ID: "b", Name: "same"}
	// the ID of one item is the name of others: the ID wins
	c := types.KitItem{Type: types.KitAssetDashboard, ID: "same", Name: "c"}
	d := types.KitItem{Type: types.KitAssetDashboard, ID: "d", Name: "same"}
	newTestKit(t, a, b, c, d)
	for _, itm := range []types.KitItem{a, b, c, d} {
		writeTestItem(t, itm)
	}
	wantUnchanged(t, types.KitAssetPlaybook, "same", "a, b")
	if err := removeKitItem(types.KitAssetDashboard, "same"); err != nil {
		t.Fatal(err)
	}
	if ids := manifestIDs(t); !slices.Equal(ids, []string{"a", "b", "d"}) {
		t.Fatalf("got items %v", ids)
	}
}

// tests that names from MANIFEST can't point at anything but the item itself.
func TestRemoveUnsafeName(t *testing.T) {
	agent := testItem(types.KitAssetAgent, "")
	for _, bad := range []string{"", ".", "..", "../victim", "/victim", "a/b", `a\b`, "a..b"} {
		for _, tp := range removeTestTypes {
			itm := types.KitItem{Type: tp, ID: bad, Name: "x"}
			if tp == types.KitAssetResource || tp == types.KitAssetMacro {
				itm = types.KitItem{Type: tp, ID: "x", Name: bad}
			}
			t.Run(string(tp)+" "+bad, func(t *testing.T) {
				newTestKit(t, itm, agent)
				writeTestItem(t, agent)
				if err := os.WriteFile("victim.meta", []byte("x"), 0644); err != nil {
					t.Fatal(err)
				}
				wantUnchanged(t, tp, "x", "not safe")
			})
		}
	}
}

// tests that a type directory which links out of the kit is left alone.
func TestRemoveSymlinkOutsideKit(t *testing.T) {
	itm := testItem(types.KitAssetPlaybook, "")
	newTestKit(t, itm)
	writeTestItem(t, itm)
	outside := filepath.Join(t.TempDir(), "playbook")
	if err := os.Rename("playbook", outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, "playbook"); err != nil {
		t.Skip(err)
	}
	if err := removeKitItem(itm.Type, itm.ID); err == nil {
		t.Fatal("removed an item outside of the kit")
	}
	if _, err := os.Stat(filepath.Join(outside, itm.ID+".meta")); err != nil {
		t.Fatal(err)
	}
	if ids := manifestIDs(t); len(ids) != 1 {
		t.Fatalf("got items %v", ids)
	}
}

func TestRemoveMissingFiles(t *testing.T) {
	for _, tp := range removeTestTypes {
		itm := testItem(tp, "")
		newTestKit(t, itm)
		if err := removeKitItem(tp, itm.ID); err != nil {
			t.Fatal(err)
		}
		if ids := manifestIDs(t); len(ids) != 0 {
			t.Fatalf("got items %v", ids)
		}
	}
}

// tests that files stay as long as another item in the MANIFEST uses them.
func TestRemoveSharedFiles(t *testing.T) {
	exists := func(p string) bool {
		_, err := os.Lstat(p)
		return err == nil
	}

	// A flow and a scheduled search with the same ID share a .meta file
	search := types.KitItem{Type: types.KitAssetScheduledSearch, ID: "x", Name: "search"}
	flow := types.KitItem{Type: types.KitAssetFlow, ID: "x", Name: "flow"}
	newTestKit(t, search, flow)
	writeTestItem(t, search)
	writeTestItem(t, flow)
	if err := removeKitItem(search.Type, "x"); err != nil {
		t.Fatal(err)
	}
	if !exists("scheduled/x.meta") || !exists("scheduled/x.flow") || exists("scheduled/x.search") {
		t.Fatal("wrong files deleted for scheduled search")
	}

	// Importing a renamed item leaves two entries with the same ID. The name
	// selects one of them, the ID selects both.
	old := types.KitItem{Type: types.KitAssetPlaybook, ID: "x", Name: "old"}
	renamed := types.KitItem{Type: types.KitAssetPlaybook, ID: "x", Name: "new"}
	newTestKit(t, old, renamed)
	writeTestItem(t, renamed)
	if err := removeKitItem(old.Type, "old"); err != nil {
		t.Fatal(err)
	}
	if ids := manifestIDs(t); len(ids) != 1 || !exists("playbook/x.meta") || !exists("playbook/x.body") {
		t.Fatalf("got items %v, or files are missing", ids)
	}
	if err := writeManifest(kits.Manifest{Items: []types.KitItem{old, renamed}}); err != nil {
		t.Fatal(err)
	}
	if err := removeKitItem(old.Type, "x"); err != nil {
		t.Fatal(err)
	}
	if ids := manifestIDs(t); len(ids) != 0 || exists("playbook/x.meta") || exists("playbook/x.body") {
		t.Fatalf("got items %v, or files are left", ids)
	}
}

// tests names which differ only in case. They are one file on a
// case-insensitive filesystem, which hard links stand in for elsewhere.
func TestRemoveNameCase(t *testing.T) {
	upper := types.KitItem{Type: types.KitAssetResource, ID: "1", Name: "Hosts.csv"}
	lower := types.KitItem{Type: types.KitAssetResource, ID: "2", Name: "hosts.csv"}
	for _, link := range []bool{false, true} {
		newTestKit(t, upper, lower)
		writeTestItem(t, upper)
		if link {
			for _, ext := range []string{".meta", ".contents"} {
				if err := os.Link("resource/Hosts.csv"+ext, "resource/hosts.csv"+ext); err != nil && !os.IsExist(err) {
					t.Skip(err)
				}
			}
		} else {
			writeTestItem(t, lower)
		}
		a, err := os.Stat("resource/Hosts.csv.meta")
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.Stat("resource/hosts.csv.meta")
		if err != nil {
			t.Fatal(err)
		}

		if err := removeKitItem(upper.Type, upper.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := readResource(".", lower.Name); err != nil {
			t.Fatalf("the other resource is gone: %v", err)
		}
		_, err = os.Stat("resource/Hosts.csv.meta")
		if kept := err == nil; kept != os.SameFile(a, b) {
			t.Fatalf("one file: %v, but kept: %v", os.SameFile(a, b), kept)
		}
	}
}

func TestRemoveKitImage(t *testing.T) {
	itm := testItem(types.KitAssetFile, "")
	mf := newTestKit(t, itm)
	writeTestItem(t, itm)
	for _, field := range []string{"Icon", "Cover", "Banner"} {
		mf.Icon, mf.Cover, mf.Banner = "", "", ""
		switch field {
		case "Icon":
			mf.Icon = itm.ID
		case "Cover":
			mf.Cover = itm.ID
		case "Banner":
			mf.Banner = itm.ID
		}
		if err := writeManifest(mf); err != nil {
			t.Fatal(err)
		}
		wantUnchanged(t, itm.Type, itm.ID, field)
		wantUnchanged(t, itm.Type, itm.Name, field)
	}
}

// tests that if deleting fails, the MANIFEST does not refer to missing files.
func TestRemoveDeleteFails(t *testing.T) {
	itm := testItem(types.KitAssetPlaybook, "")
	newTestKit(t, itm)
	// A directory which isn't empty can't be deleted like a file can
	stuck := filepath.Join("playbook", itm.ID+".body")
	if err := os.MkdirAll(filepath.Join(stuck, "x"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := removeKitItem(itm.Type, itm.ID); err == nil || !strings.Contains(err.Error(), stuck) {
		t.Fatalf("got error %v, want one about %v", err, stuck)
	}
	if ids := manifestIDs(t); len(ids) != 0 {
		t.Fatalf("got items %v", ids)
	}
}
