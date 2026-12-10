/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// newTestFilterManager returns a FilterManager with one `test*` filter on dir.
func newTestFilterManager(t *testing.T, dir string) (*FilterManager, *safeTrackingLH) {
	t.Helper()
	fm, err := NewFilterManager(filepath.Join(t.TempDir(), `state`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fm.Close() })
	lh := newSafeTrackingLH()
	if err := fm.AddFilter(bName, dir, []string{`test*`}, lh, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	return fm, lh
}

func waitForCount(t *testing.T, lh *safeTrackingLH, want int) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if lh.Count() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for lines: got %d, want %d", lh.Count(), want)
}

// A matching file deleted while RenameFollower scans the directory must not
// make it drop the renamed file's follower and re-read the file from 0.
func TestRenameFollowerFileVanishesMidScan(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows reads file IDs from the directory listing, there is no per-file lookup to race")
	}
	dir := t.TempDir()
	fm, lh := newTestFilterManager(t, dir)

	oldPath := filepath.Join(dir, `test.log`)
	newPath := filepath.Join(dir, `test.1.log`)
	victim := filepath.Join(dir, `test-old.log`) // sorts before both names above
	cnt, _, err := writeLines(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("old\n"), 0660); err != nil {
		t.Fatal(err)
	}
	if _, err := fm.LoadFile(oldPath); err != nil {
		t.Fatal(err)
	}
	waitForCount(t, lh, cnt)
	fm.mtx.Lock()
	orig := fm.followers[FileName{BaseName: bName, FilePath: oldPath}]
	fm.mtx.Unlock()

	// delete the victim between the directory listing and its ID lookup
	fileIdLookup = func(p string) (FileId, error) {
		if p == victim {
			os.Remove(victim)
		}
		return getFileIdFromName(p)
	}
	t.Cleanup(func() { fileIdLookup = getFileIdFromName })

	if err := os.Rename(oldPath, newPath); err != nil {
		t.Fatal(err)
	}
	if err := fm.RenameFollower(oldPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Fatal("victim file was not deleted during the lookup")
	}
	// the watcher sends a Create event for the new name after the rename
	if _, err := fm.NewFollower(newPath); err != nil {
		t.Fatal(err)
	}
	fm.mtx.Lock()
	cur, n := fm.followers[FileName{BaseName: bName, FilePath: newPath}], len(fm.followers)
	fm.mtx.Unlock()
	if orig == nil || cur != orig || n != 1 {
		t.Fatalf("original follower was not kept under the new name (%d followers)", n)
	}
	// belt and braces: give a wrongly restarted follower time to re-read
	time.Sleep(250 * time.Millisecond)
	if got := lh.Count(); got != cnt {
		t.Fatalf("renamed file was re-read: got %d lines, want %d", got, cnt)
	}
}

// In a recursive watch every subdirectory filter shares the config name, and filters
// for deleted subdirectories stay registered. Failing to list one of those must not
// drop the follower of a file renamed in another subdirectory.
func TestRenameFollowerWithDeletedSiblingDir(t *testing.T) {
	root := t.TempDir()
	dirA := filepath.Join(root, `a`)
	dirB := filepath.Join(root, `b`)
	for _, d := range []string{dirA, dirB} {
		if err := os.Mkdir(d, 0770); err != nil {
			t.Fatal(err)
		}
	}
	fm, err := NewFilterManager(filepath.Join(t.TempDir(), `state`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fm.Close() })
	lh := newSafeTrackingLH()
	for _, d := range []string{root, dirA, dirB} {
		if err := fm.AddFilter(bName, d, []string{`test*`}, lh, FollowerEngineConfig{}); err != nil {
			t.Fatal(err)
		}
	}

	oldPath := filepath.Join(dirB, `test.log`)
	newPath := filepath.Join(dirB, `test.1.log`)
	cnt, _, err := writeLines(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fm.LoadFile(oldPath); err != nil {
		t.Fatal(err)
	}
	waitForCount(t, lh, cnt)
	fm.mtx.Lock()
	orig := fm.followers[FileName{BaseName: bName, FilePath: oldPath}]
	fm.mtx.Unlock()

	if err := os.Remove(dirA); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		t.Fatal(err)
	}
	if err := fm.RenameFollower(oldPath); err != nil {
		t.Fatal(err)
	}
	// the watcher sends a Create event for the new name after the rename
	if _, err := fm.NewFollower(newPath); err != nil {
		t.Fatal(err)
	}
	fm.mtx.Lock()
	cur := fm.followers[FileName{BaseName: bName, FilePath: newPath}]
	fm.mtx.Unlock()
	if orig == nil || cur != orig {
		t.Fatal("original follower was not kept under the new name")
	}
	time.Sleep(250 * time.Millisecond)
	if got := lh.Count(); got != cnt {
		t.Fatalf("renamed file was re-read: got %d lines, want %d", got, cnt)
	}
}

// At Max-Files-Watched, re-adding a file that is already followed must not evict anything.
func TestAddFollowerAlreadyFollowedAtCap(t *testing.T) {
	dir := t.TempDir()
	fm, _ := newTestFilterManager(t, dir)
	fm.SetMaxFilesWatched(2)

	a := filepath.Join(dir, `testa`)
	b := filepath.Join(dir, `testb`)
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, nil, 0660); err != nil {
			t.Fatal(err)
		}
		if _, err := fm.LoadFile(p); err != nil {
			t.Fatal(err)
		}
	}
	if fm.Followed() != 2 {
		t.Fatalf("expected 2 followers, have %d", fm.Followed())
	}

	fm.mtx.Lock()
	before := map[FileName]*follower{}
	for k, v := range fm.followers {
		before[k] = v
	}
	stid := FileName{BaseName: bName, FilePath: a}
	err := fm.addFollower(FollowerConfig{
		BaseName: bName,
		FilePath: a,
		State:    fm.states[stid],
		Handler:  fm.filters[0].lh,
	})
	after := fm.followers
	fm.mtx.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	if len(after) != len(before) {
		t.Fatalf("follower count changed from %d to %d", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("follower for %s was evicted or replaced", k.FilePath)
		}
	}
}

// One unreadable file must not stop the other files from being followed at startup.
func TestLoadFileListSkipsUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	fm, _ := newTestFilterManager(t, dir)
	fm.SetMaxFilesWatched(10)

	var lst []watchedFile
	for _, n := range []string{`testa`, `testb`, `testc`} {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("line\n"), 0660); err != nil {
			t.Fatal(err)
		}
		lst = append(lst, watchedFile{pth: p})
	}
	bad := lst[1].pth
	makeUnreadable(t, bad)

	if err := fm.LoadFileList(lst); err != nil {
		t.Fatal(err)
	}
	for _, wf := range lst {
		if watched := fm.IsWatched(wf.pth); watched != (wf.pth != bad) {
			t.Fatalf("%s: watched = %v", wf.pth, watched)
		}
	}
}

// writeTestList creates empty files in dir and returns them as a startup list, oldest first.
func writeTestList(t *testing.T, dir string, names ...string) (lst []watchedFile) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, nil, 0660); err != nil {
			t.Fatal(err)
		}
		lst = append(lst, watchedFile{pth: p})
	}
	return
}

func followerSet(fm *FilterManager) map[FileName]bool {
	fm.mtx.Lock()
	defer fm.mtx.Unlock()
	r := map[FileName]bool{}
	for k := range fm.followers {
		r[k] = true
	}
	return r
}

// An unreadable file among the newest Max-Files-Watched gives its slot to the next older file.
func TestLoadFileListReplacesUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	fm, _ := newTestFilterManager(t, dir)
	fm.SetMaxFilesWatched(2)
	lst := writeTestList(t, dir, `testa`, `testb`, `testc`, `testd`)
	makeUnreadable(t, lst[3].pth)

	if err := fm.LoadFileList(lst); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, true, true, false} {
		if got := fm.IsWatched(lst[i].pth); got != want {
			t.Fatalf("%s: watched = %v, want %v", lst[i].pth, got, want)
		}
	}
}

// A file matching two filters takes two slots: startup must stay under the cap and not evict its own followers.
func TestLoadFileListMultipleFiltersStaysUnderCap(t *testing.T) {
	dir := t.TempDir()
	fm, _ := newTestFilterManager(t, dir)
	const other = `other`
	if err := fm.AddFilter(other, dir, []string{`test[cd]`}, newSafeTrackingLH(), FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	fm.SetMaxFilesWatched(3)
	lst := writeTestList(t, dir, `testa`, `testb`, `testc`, `testd`)

	if err := fm.LoadFileList(lst); err != nil {
		t.Fatal(err)
	}
	// testd takes 2 slots; testc needs 2 but only 1 is left, so testb gets it
	want := map[FileName]bool{
		{BaseName: bName, FilePath: lst[3].pth}: true,
		{BaseName: other, FilePath: lst[3].pth}: true,
		{BaseName: bName, FilePath: lst[1].pth}: true,
	}
	got := followerSet(fm)
	if len(got) != len(want) {
		t.Fatalf("got %d followers %v, want %v", len(got), got, want)
	}
	for k := range want {
		if !got[k] {
			t.Fatalf("missing follower %v; have %v", k, got)
		}
	}
}

// After startup, the first eviction must drop the oldest startup file, not the newest.
func TestLoadFileListEvictsOldestFirst(t *testing.T) {
	dir := t.TempDir()
	fm, _ := newTestFilterManager(t, dir)
	fm.SetMaxFilesWatched(3)
	lst := writeTestList(t, dir, `testa`, `testb`, `testc`, `testd`)
	if err := fm.LoadFileList(lst); err != nil {
		t.Fatal(err)
	}

	newest := writeTestList(t, dir, `teste`)[0].pth
	if _, err := fm.NewFollower(newest); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, false, true, true} {
		if got := fm.IsWatched(lst[i].pth); got != want {
			t.Fatalf("%s: watched = %v, want %v", lst[i].pth, got, want)
		}
	}
	if !fm.IsWatched(newest) {
		t.Fatalf("%s is not watched", newest)
	}
}

// Max-Files-Watched <= 0 means no cap, as in expungeOldFiles.
func TestLoadFileListNoCap(t *testing.T) {
	for _, max := range []int{0, -1} {
		dir := t.TempDir()
		fm, _ := newTestFilterManager(t, dir)
		fm.SetMaxFilesWatched(max)
		lst := writeTestList(t, dir, `testa`, `testb`, `testc`)
		if err := fm.LoadFileList(lst); err != nil {
			t.Fatal(err)
		}
		if n := fm.Followed(); n != len(lst) {
			t.Fatalf("max %d: following %d files, want %d", max, n, len(lst))
		}
	}
}

var errTestFollower = errors.New("test: follower failed")

// failFollowers makes followers for filter bname fail while the returned flag is set.
// Call it before creating a WatchManager, so the hook is restored after the watcher closes.
func failFollowers(t *testing.T, bname string) *atomic.Bool {
	t.Helper()
	fail := &atomic.Bool{}
	fail.Store(true)
	newFollower = func(cfg FollowerConfig) (*follower, error) {
		if fail.Load() && cfg.BaseName == bname {
			return nil, errTestFollower
		}
		return NewFollower(cfg)
	}
	t.Cleanup(func() { newFollower = NewFollower })
	return fail
}

// newTwoFilterWatcher returns an unstarted WatchManager with filters `fa` and `fb`, both matching paco* in dir.
func newTwoFilterWatcher(t *testing.T, dir string) (*WatchManager, [2]*safeTrackingLH) {
	t.Helper()
	w, err := NewWatcher(filepath.Join(t.TempDir(), `state`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	w.SetMaxFilesWatched(10)
	var lhs [2]*safeTrackingLH
	for i, n := range []string{`fa`, `fb`} {
		lhs[i] = newSafeTrackingLH()
		if err := w.Add(WatchConfig{ConfigName: n, BaseDir: dir, FileFilter: `paco*`, Hnd: lhs[i]}); err != nil {
			t.Fatal(err)
		}
	}
	return w, lhs
}

func followerFor(fm *FilterManager, bname, fpath string) *follower {
	fm.mtx.Lock()
	defer fm.mtx.Unlock()
	return fm.followers[FileName{BaseName: bname, FilePath: fpath}]
}

func appendLine(t *testing.T, p, line string) {
	t.Helper()
	fout, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0660)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fout.WriteString(line + "\n"); err != nil {
		fout.Close()
		t.Fatal(err)
	}
	if err := fout.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// When the first of two matching filters fails, the second must still get a follower.
func TestLaunchFollowersTriesEveryFilter(t *testing.T) {
	dir := t.TempDir()
	fm, _ := newTestFilterManager(t, dir)
	if err := fm.AddFilter(`second`, dir, []string{`test*`}, newSafeTrackingLH(), FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	failFollowers(t, bName)
	p := filepath.Join(dir, `test.log`)
	if err := os.WriteFile(p, []byte("one\n"), 0660); err != nil {
		t.Fatal(err)
	}

	ok, err := fm.NewFollower(p)
	if !ok || !errors.Is(err, errTestFollower) {
		t.Fatalf("got ok=%v err=%v, want ok and the first filter's error", ok, err)
	}
	if followerFor(fm, bName, p) != nil || followerFor(fm, `second`, p) == nil {
		t.Fatal("expected a follower for the second filter only")
	}
	if fm.fullyFollowed(p) {
		t.Fatal("file reported fully followed with a filter missing")
	}
}

// A filter that failed at startup must get its follower on the file's next write.
func TestWriteRetriesFailedFilter(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, `paco.log`)
	if err := os.WriteFile(p, []byte("one\n"), 0660); err != nil {
		t.Fatal(err)
	}
	fail := failFollowers(t, `fa`)
	w, lhs := newTwoFilterWatcher(t, dir)
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	if followerFor(w.fman, `fa`, p) != nil || followerFor(w.fman, `fb`, p) == nil {
		t.Fatal("expected a startup follower for fb only")
	}

	fail.Store(false)
	appendLine(t, p, "two")
	waitFor(t, "fa follower", func() bool { return followerFor(w.fman, `fa`, p) != nil })
	waitForCount(t, lhs[0], 2)
	waitForCount(t, lhs[1], 2)
	if n := lhs[1].Count(); n != 2 {
		t.Fatalf("fb handled %d lines, want 2", n)
	}
}

// A write to a file every filter already follows must not add or replace followers.
func TestWriteOnFullyFollowedFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, `paco.log`)
	if err := os.WriteFile(p, []byte("one\n"), 0660); err != nil {
		t.Fatal(err)
	}
	w, _ := newTwoFilterWatcher(t, dir)
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	before := [2]*follower{followerFor(w.fman, `fa`, p), followerFor(w.fman, `fb`, p)}
	if before[0] == nil || before[1] == nil {
		t.Fatal("expected startup followers for both filters")
	}

	appendLine(t, p, "two")
	// events arrive in order, so once a later new file is followed the write has been handled
	q := filepath.Join(dir, `paco2.log`)
	appendLine(t, q, "x")
	waitFor(t, "new file followers", func() bool { return w.fman.fullyFollowed(q) })

	after := [2]*follower{followerFor(w.fman, `fa`, p), followerFor(w.fman, `fb`, p)}
	if after != before {
		t.Fatal("write replaced a follower")
	}
	if n := w.fman.Followed(); n != 4 {
		t.Fatalf("have %d followers, want 4", n)
	}
}
