/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// watchSnapshot is a copy of a WatchManager's directory and follower bookkeeping.
type watchSnapshot struct {
	filterLocs []string
	followers  map[string]*follower // by file path
	states     map[string]bool      // by file path
	watched    map[string]bool
	removed    map[string]bool
}

func snapshotWatch(wm *WatchManager) (s watchSnapshot) {
	wm.mtx.Lock()
	defer wm.mtx.Unlock()
	s.watched, s.removed = map[string]bool{}, map[string]bool{}
	for k := range wm.watched {
		s.watched[k] = true
	}
	for k := range wm.removed {
		s.removed[k] = true
	}
	fm := wm.fman
	fm.mtx.Lock()
	defer fm.mtx.Unlock()
	for _, v := range fm.filters {
		s.filterLocs = append(s.filterLocs, v.loc)
	}
	s.followers, s.states = map[string]*follower{}, map[string]bool{}
	for k, v := range fm.followers {
		s.followers[k.FilePath] = v
	}
	for k := range fm.states {
		s.states[k.FilePath] = true
	}
	return
}

func (s watchSnapshot) hasFilter(loc string) bool {
	for _, l := range s.filterLocs {
		if l == loc {
			return true
		}
	}
	return false
}

// checkFilterIds fails if a follower's filter index doesn't point at its directory's filter.
func checkFilterIds(t *testing.T, fm *FilterManager) {
	t.Helper()
	fm.mtx.Lock()
	defer fm.mtx.Unlock()
	for k, v := range fm.followers {
		id := v.FilterId()
		if id < 0 || id >= len(fm.filters) || fm.filters[id].loc != filepath.Dir(k.FilePath) {
			t.Errorf("follower of %s has filter index %d", k.FilePath, id)
		}
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitLines(t *testing.T, lh *lineCountLH, lines ...string) {
	t.Helper()
	for _, l := range lines {
		waitUntil(t, "line "+l, func() bool { return lh.get(l) > 0 })
	}
}

// removeAllRetry retries while a follower still holds a deleted file open,
// which can keep its directory from being removed on Windows.
func removeAllRetry(t *testing.T, p string) {
	t.Helper()
	var err error
	for i := 0; i < 100; i++ {
		if err = os.RemoveAll(p); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal(err)
}

// makeLogDirs creates root/<dir>/<dir>.log holding the line "<dir>1" for each dir.
func makeLogDirs(t *testing.T, root string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		p := filepath.Join(root, d)
		if err := os.MkdirAll(p, 0750); err != nil {
			t.Fatal(err)
		}
		appendFile(t, filepath.Join(p, filepath.Base(d)+`.log`), filepath.Base(d)+"1\n")
	}
}

func startRecursiveWatch(t *testing.T, root string) (*WatchManager, *lineCountLH) {
	t.Helper()
	lh := &lineCountLH{n: map[string]int{}}
	wm, err := NewWatcher(filepath.Join(t.TempDir(), `state`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wm.Close() })
	cfg := WatchConfig{ConfigName: bName, BaseDir: root, FileFilter: `*.log`, Hnd: lh, Recursive: true}
	if err := wm.Add(cfg); err != nil {
		t.Fatal(err)
	}
	if err := wm.Start(); err != nil {
		t.Fatal(err)
	}
	return wm, lh
}

// Deleting a recursive subdirectory must drop its filter, followers and states,
// and must not leave it for scanRemoved, since the parent watch re-adds it.
func TestRecursiveSubdirDelete(t *testing.T) {
	root := t.TempDir()
	makeLogDirs(t, root, `a`, `b`)
	wm, lh := startRecursiveWatch(t, root)
	waitLines(t, lh, `a1`, `b1`)

	a := filepath.Join(root, `a`)
	removeAllRetry(t, a)
	waitUntil(t, "a to be unwatched", func() bool {
		s := snapshotWatch(wm)
		return !s.hasFilter(a) && !s.watched[a]
	})

	s := snapshotWatch(wm)
	if s.removed[a] {
		t.Error("recursive subdirectory left in the removed list")
	}
	if len(s.filterLocs) != 2 {
		t.Errorf("filters %v, want only %s and b", s.filterLocs, root)
	}
	ap := filepath.Join(a, `a.log`)
	if s.followers[ap] != nil || s.states[ap] {
		t.Error("deleted file is still followed or has a state")
	}
	if s.followers[filepath.Join(root, `b`, `b.log`)] == nil {
		t.Error("lost the follower in b")
	}
	checkFilterIds(t, wm.fman)
}

// A deleted recursive subdirectory that comes back must be watched again.
func TestRecursiveSubdirRecreate(t *testing.T) {
	root := t.TempDir()
	makeLogDirs(t, root, `a`, `b`)
	wm, lh := startRecursiveWatch(t, root)
	waitLines(t, lh, `a1`, `b1`)

	a := filepath.Join(root, `a`)
	removeAllRetry(t, a)
	waitUntil(t, "a to be unwatched", func() bool { return !snapshotWatch(wm).hasFilter(a) })

	if err := os.Mkdir(a, 0750); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "a to be watched again", func() bool { return snapshotWatch(wm).hasFilter(a) })
	appendFile(t, filepath.Join(a, `new.log`), "a2\n")
	appendFile(t, filepath.Join(root, `b`, `b.log`), "b2\n")
	waitLines(t, lh, `a2`, `b2`)

	if s := snapshotWatch(wm); len(s.filterLocs) != 3 {
		t.Errorf("filters %v, want root, a and b", s.filterLocs)
	}
	if n := lh.get(`b1`); n != 1 {
		t.Errorf("b1 read %d times", n)
	}
	checkFilterIds(t, wm.fman)
}

// A subdirectory moved out of the watch sends no Remove for its files, so
// moving it must close their followers, including those of nested directories.
func TestRecursiveSubdirMoveAway(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses to move a directory while files or directories inside it are open")
	}
	root, outside := t.TempDir(), t.TempDir()
	makeLogDirs(t, root, `a`, filepath.Join(`a`, `n`), `b`)
	wm, lh := startRecursiveWatch(t, root)
	waitLines(t, lh, `a1`, `n1`, `b1`)

	a, n := filepath.Join(root, `a`), filepath.Join(root, `a`, `n`)
	if err := os.Rename(a, filepath.Join(outside, `a`)); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "a and a/n to be unwatched", func() bool {
		s := snapshotWatch(wm)
		return !s.hasFilter(a) && !s.hasFilter(n) && !s.watched[a] && !s.watched[n]
	})

	s := snapshotWatch(wm)
	for _, p := range []string{filepath.Join(a, `a.log`), filepath.Join(n, `n.log`)} {
		if fl := s.followers[p]; fl != nil {
			t.Errorf("%s is still followed", p)
		}
		if s.states[p] {
			t.Errorf("%s still has a state", p)
		}
	}
	if s.removed[a] || s.removed[n] {
		t.Errorf("recursive subdirectories left in the removed list: %v", s.removed)
	}
	if len(s.followers) != 1 || len(s.filterLocs) != 2 {
		t.Errorf("followers %v filters %v, want only root and b", s.followers, s.filterLocs)
	}
	checkFilterIds(t, wm.fman)
}

// Renaming a file in one subdirectory, after another was deleted, must not
// touch the followers of other subdirectories or re-read anything.
func TestRecursiveSubdirRenameIsolated(t *testing.T) {
	root := t.TempDir()
	makeLogDirs(t, root, `a`, `b`, `c`)
	wm, lh := startRecursiveWatch(t, root)
	waitLines(t, lh, `a1`, `b1`, `c1`)

	c := filepath.Join(root, `c`)
	removeAllRetry(t, c)
	waitUntil(t, "c to be unwatched", func() bool { return !snapshotWatch(wm).hasFilter(c) })

	bp := filepath.Join(root, `b`, `b.log`)
	bFollower := snapshotWatch(wm).followers[bp]
	oldp, newp := filepath.Join(root, `a`, `a.log`), filepath.Join(root, `a`, `renamed.log`)
	if err := os.Rename(oldp, newp); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the rename to be tracked", func() bool {
		s := snapshotWatch(wm)
		return s.followers[newp] != nil && s.followers[oldp] == nil
	})
	appendFile(t, newp, "a2\n")
	appendFile(t, bp, "b2\n")
	waitLines(t, lh, `a2`, `b2`)

	for _, l := range []string{`a1`, `b1`} {
		if n := lh.get(l); n != 1 {
			t.Errorf("%s read %d times", l, n)
		}
	}
	if s := snapshotWatch(wm); s.followers[bp] != bFollower {
		t.Error("the follower in b was replaced")
	}
	checkFilterIds(t, wm.fman)
}

// RemoveDirectory must reindex the followers of filters after the removed one.
func TestRemoveDirectoryReindexesFollowers(t *testing.T) {
	fm, _, lh := newStateTestManager(t)
	var paths []string
	for _, d := range []string{t.TempDir(), t.TempDir(), t.TempDir()} {
		if err := fm.AddFilter(bName, d, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(d, `x.log`)
		appendFile(t, p, p+"\n")
		if ok, err := fm.NewFollower(p); err != nil || !ok {
			t.Fatal("failed to follow", p, ok, err)
		}
		waitForState(t, fm, FileName{BaseName: bName, FilePath: p}, fileSize(t, p))
		paths = append(paths, p)
	}
	mid := FileName{BaseName: bName, FilePath: paths[1]}
	fm.mtx.Lock()
	midFollower := fm.followers[mid]
	fm.mtx.Unlock()

	if err := fm.RemoveDirectory(filepath.Dir(paths[1]) + string(filepath.Separator)); err != nil {
		t.Fatal(err)
	}
	if n := fm.Filters(); n != 2 {
		t.Errorf("%d filters, want 2", n)
	}
	if _, tracked, _ := trackedState(fm, mid); tracked {
		t.Error("removed directory's state was kept")
	}
	if midFollower.Running() {
		t.Error("removed directory's follower is still running")
	}
	if n := fm.Followed(); n != 2 {
		t.Errorf("%d followers, want 2", n)
	}
	checkFilterIds(t, fm)
}
