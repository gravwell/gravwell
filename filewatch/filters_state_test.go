/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const stateTestBase = `statetest`

// pathRecordingLH records the path each line was reported under.
type pathRecordingLH struct {
	testTagger
	mtx   sync.Mutex
	paths map[string]string
}

func newPathRecordingLH() *pathRecordingLH {
	return &pathRecordingLH{paths: map[string]string{}}
}

func (h *pathRecordingLH) HandleLog(b []byte, ts time.Time, fname string) error {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	if len(b) > 0 {
		h.paths[string(b)] = fname
	}
	return nil
}

func (h *pathRecordingLH) pathFor(line string) (string, bool) {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	p, ok := h.paths[line]
	return p, ok
}

func (h *pathRecordingLH) count() int {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	return len(h.paths)
}

func newStateTestManager(t *testing.T) (*FilterManager, string, *pathRecordingLH) {
	t.Helper()
	stateFile := filepath.Join(t.TempDir(), `state`)
	fm, err := NewFilterManager(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fm.Close() })
	return fm, stateFile, newPathRecordingLH()
}

func appendFile(t *testing.T, p, data string) {
	t.Helper()
	fout, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0640)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fout.WriteString(data); err != nil {
		fout.Close()
		t.Fatal(err)
	}
	if err := fout.Close(); err != nil {
		t.Fatal(err)
	}
}

func appendLines(fout *os.File, n int) error {
	for i := 0; i < n; i++ {
		if _, err := fmt.Fprintf(fout, "line %d\n", i); err != nil {
			return err
		}
	}
	return nil
}

// trackedState returns the offset the manager will persist for key, and whether
// that pointer is the one the key's follower is updating.
func trackedState(fm *FilterManager, key FileName) (off int64, tracked, shared bool) {
	fm.mtx.Lock()
	defer fm.mtx.Unlock()
	st, ok := fm.states[key]
	if !ok {
		return 0, false, false
	}
	fl, ok := fm.followers[key]
	return atomic.LoadInt64(st), true, ok && fl.state == st
}

// waitForState waits until the manager tracks key at want, using the follower's own pointer.
func waitForState(t *testing.T, fm *FilterManager, key FileName, want int64) {
	t.Helper()
	var off int64
	var tracked, shared bool
	for i := 0; i < 1000; i++ {
		if off, tracked, shared = trackedState(fm, key); tracked && shared && off == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("state for %v: offset %d (want %d), in states map %v, shared with follower %v",
		key, off, want, tracked, shared)
}

func flushedState(t *testing.T, fm *FilterManager, stateFile string, key FileName) (int64, bool) {
	t.Helper()
	if err := fm.FlushStates(); err != nil {
		t.Fatal(err)
	}
	sts, err := ReadStateFile(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := sts[filepath.Join(key.FilePath, key.BaseName)]
	return v, ok
}

// skipOnWindows skips tests that rename files held open, which Windows refuses.
func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("renames a file that is held open")
	}
}

func fileSize(t *testing.T, p string) int64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// A file replaced at the same path (e.g. `mv app.log.tmp app.log`) must keep its
// new follower's offset in the states map, or it is never persisted.
func TestAddFollowerReplacedFileKeepsState(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	fm, stateFile, lh := newStateTestManager(t)
	if err := fm.AddFilter(stateTestBase, dir, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, `app.log`)
	key := FileName{BaseName: stateTestBase, FilePath: p}
	appendFile(t, p, "one\ntwo\n")
	if ok, err := fm.NewFollower(p); err != nil || !ok {
		t.Fatal("failed to follow", ok, err)
	}
	waitForState(t, fm, key, fileSize(t, p))

	tmp := filepath.Join(dir, `app.tmp`)
	appendFile(t, tmp, "three\nfour\nfive\n")
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
	// the watch routine sees a Create for the replaced path
	if ok, err := fm.NewFollower(p); err != nil || !ok {
		t.Fatal("failed to follow replacement", ok, err)
	}
	sz := fileSize(t, p)
	waitForState(t, fm, key, sz)
	if v, ok := flushedState(t, fm, stateFile, key); !ok || v != sz {
		t.Fatalf("state file has %d (present %v), want %d", v, ok, sz)
	}
}

// Moving a file into a directory covered by a different filter with the same
// base name (a recursive watch) restarts its follower; the state must follow it.
func TestRenameFollowerToOtherFilterKeepsState(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, `sub`)
	if err := os.Mkdir(sub, 0750); err != nil {
		t.Fatal(err)
	}
	fm, stateFile, lh := newStateTestManager(t)
	for _, loc := range []string{dir, sub} {
		if err := fm.AddFilter(stateTestBase, loc, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
			t.Fatal(err)
		}
	}
	oldp := filepath.Join(dir, `f.log`)
	newp := filepath.Join(sub, `f.log`)
	oldKey := FileName{BaseName: stateTestBase, FilePath: oldp}
	newKey := FileName{BaseName: stateTestBase, FilePath: newp}
	appendFile(t, oldp, "a\nb\n")
	if ok, err := fm.NewFollower(oldp); err != nil || !ok {
		t.Fatal("failed to follow", ok, err)
	}
	waitForState(t, fm, oldKey, fileSize(t, oldp))

	if err := os.Rename(oldp, newp); err != nil {
		t.Fatal(err)
	}
	if err := fm.RenameFollower(oldp); err != nil {
		t.Fatal(err)
	}
	if _, tracked, _ := trackedState(fm, oldKey); tracked {
		t.Fatal("old path still has a state entry")
	}
	appendFile(t, newp, "c\n")
	sz := fileSize(t, newp)
	waitForState(t, fm, newKey, sz)
	if v, ok := flushedState(t, fm, stateFile, newKey); !ok || v != sz {
		t.Fatalf("state file has %d (present %v), want %d", v, ok, sz)
	}
	if got, _ := lh.pathFor(`a`); got != oldp {
		t.Fatalf("line a reported under %q, want %q", got, oldp)
	}
	if got, _ := lh.pathFor(`c`); got != newp {
		t.Fatalf("line c reported under %q, want %q", got, newp)
	}
}

// A rename within the same filter must update the follower's own name, so new
// lines carry the new path and the following Create does not reset the state.
func TestRenameFollowerUpdatesName(t *testing.T) {
	dir := t.TempDir()
	fm, stateFile, lh := newStateTestManager(t)
	if err := fm.AddFilter(stateTestBase, dir, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	oldp := filepath.Join(dir, `a.log`)
	newp := filepath.Join(dir, `b.log`)
	newKey := FileName{BaseName: stateTestBase, FilePath: newp}
	appendFile(t, oldp, "one\n")
	if ok, err := fm.NewFollower(oldp); err != nil || !ok {
		t.Fatal("failed to follow", ok, err)
	}
	waitForState(t, fm, FileName{BaseName: stateTestBase, FilePath: oldp}, fileSize(t, oldp))

	if err := os.Rename(oldp, newp); err != nil {
		t.Fatal(err)
	}
	if err := fm.RenameFollower(oldp); err != nil {
		t.Fatal(err)
	}
	fm.mtx.Lock()
	fl, ok := fm.followers[newKey]
	fm.mtx.Unlock()
	if !ok {
		t.Fatal("follower not re-keyed to new path")
	}
	if got := fl.filePath(); got != newp {
		t.Fatalf("follower name %q, want %q", got, newp)
	}

	// the watch routine sees a Create for the new name after the Rename
	if _, err := fm.NewFollower(newp); err != nil {
		t.Fatal(err)
	}
	waitForState(t, fm, newKey, fileSize(t, newp))

	appendFile(t, newp, "two\n")
	sz := fileSize(t, newp)
	waitForState(t, fm, newKey, sz)
	if got, _ := lh.pathFor(`two`); got != newp {
		t.Fatalf("line two reported under %q, want %q", got, newp)
	}
	if v, ok := flushedState(t, fm, stateFile, newKey); !ok || v != sz {
		t.Fatalf("state file has %d (present %v), want %d", v, ok, sz)
	}
}

// Run with -race: flushing states while a follower advances its offset.
func TestFlushStatesWhileFollowing(t *testing.T) {
	dir := t.TempDir()
	fm, stateFile, lh := newStateTestManager(t)
	if err := fm.AddFilter(stateTestBase, dir, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, `flush.log`)
	key := FileName{BaseName: stateTestBase, FilePath: p}
	appendFile(t, p, "start\n")
	if ok, err := fm.NewFollower(p); err != nil || !ok {
		t.Fatal("failed to follow", ok, err)
	}

	fout, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0640)
	if err != nil {
		t.Fatal(err)
	}
	defer fout.Close()
	const lines = 500
	done := make(chan error, 1)
	go func() { done <- appendLines(fout, lines) }()
	for flushing := true; flushing; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			flushing = false
		default:
			if err := fm.FlushStates(); err != nil {
				t.Fatal(err)
			}
		}
	}

	sz := fileSize(t, p)
	waitForState(t, fm, key, sz)
	if v, ok := flushedState(t, fm, stateFile, key); !ok || v != sz {
		t.Fatalf("state file has %d (present %v), want %d", v, ok, sz)
	}
	if n := lh.count(); n != lines+1 {
		t.Fatalf("handled %d lines, want %d", n, lines+1)
	}
}

// Run with -race: renaming a follower and checking its idle time while it reads.
func TestRenameWhileFollowing(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	fm, stateFile, lh := newStateTestManager(t)
	if err := fm.AddFilter(stateTestBase, dir, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	names := []string{filepath.Join(dir, `x.log`), filepath.Join(dir, `y.log`)}
	appendFile(t, names[0], "start\n")
	if ok, err := fm.NewFollower(names[0]); err != nil || !ok {
		t.Fatal("failed to follow", ok, err)
	}

	// write through one handle so renames don't affect the writer
	fout, err := os.OpenFile(names[0], os.O_WRONLY|os.O_APPEND, 0640)
	if err != nil {
		t.Fatal(err)
	}
	defer fout.Close()
	const lines = 500
	done := make(chan error, 1)
	go func() { done <- appendLines(fout, lines) }()

	cur := 0
	for renaming := true; renaming; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			renaming = false
		default:
			next := 1 - cur
			if err := os.Rename(names[cur], names[next]); err != nil {
				t.Fatal(err)
			}
			if err := fm.RenameFollower(names[cur]); err != nil {
				t.Fatal(err)
			}
			cur = next
			fm.mtx.Lock()
			for _, fl := range fm.followers {
				_ = fl.IdleDuration()
			}
			fm.mtx.Unlock()
		}
	}

	key := FileName{BaseName: stateTestBase, FilePath: names[cur]}
	sz := fileSize(t, names[cur])
	waitForState(t, fm, key, sz)
	if v, ok := flushedState(t, fm, stateFile, key); !ok || v != sz {
		t.Fatalf("state file has %d (present %v), want %d", v, ok, sz)
	}
	if n := lh.count(); n != lines+1 {
		t.Fatalf("handled %d lines, want %d", n, lines+1)
	}
}

// Two filters with different base names that match the same file must each
// catch up into their own handler and advance their own state.
func TestCatchupFileMultipleFilters(t *testing.T) {
	dir := t.TempDir()
	fm, _, lhA := newStateTestManager(t)
	lhB := newPathRecordingLH()
	if err := fm.AddFilter(`A`, dir, []string{`*.log`}, lhA, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := fm.AddFilter(`B`, dir, []string{`*.log`}, lhB, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, `c.log`)
	appendFile(t, p, "one\ntwo\nthree\n")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if quit, err := fm.CatchupFile(watchedFile{pth: p, size: fi.Size(), modTime: fi.ModTime()}, nil); err != nil || quit {
		t.Fatal("catchup failed", quit, err)
	}
	for _, tc := range []struct {
		bname string
		lh    *pathRecordingLH
	}{{`A`, lhA}, {`B`, lhB}} {
		if n := tc.lh.count(); n != 3 {
			t.Errorf("filter %s handled %d lines, want 3", tc.bname, n)
		}
		key := FileName{BaseName: tc.bname, FilePath: p}
		if off, tracked, _ := trackedState(fm, key); !tracked || off != fi.Size() {
			t.Errorf("filter %s state %d (tracked %v), want %d", tc.bname, off, tracked, fi.Size())
		}
	}
}

// Renaming a file followed by two filters with different base names must
// re-key both followers, not only the first.
func TestRenameFollowerMultipleFilters(t *testing.T) {
	dir := t.TempDir()
	fm, stateFile, lhA := newStateTestManager(t)
	lhB := newPathRecordingLH()
	if err := fm.AddFilter(`A`, dir, []string{`*.log`}, lhA, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := fm.AddFilter(`B`, dir, []string{`*.log`}, lhB, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	oldp := filepath.Join(dir, `x.log`)
	newp := filepath.Join(dir, `y.log`)
	appendFile(t, oldp, "first\n")
	if ok, err := fm.NewFollower(oldp); err != nil || !ok {
		t.Fatal("failed to follow", ok, err)
	}
	for _, b := range []string{`A`, `B`} {
		waitForState(t, fm, FileName{BaseName: b, FilePath: oldp}, fileSize(t, oldp))
	}

	if err := os.Rename(oldp, newp); err != nil {
		t.Fatal(err)
	}
	if err := fm.RenameFollower(oldp); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{`A`, `B`} {
		if _, tracked, _ := trackedState(fm, FileName{BaseName: b, FilePath: oldp}); tracked {
			t.Errorf("filter %s still tracks the old path", b)
		}
	}

	appendFile(t, newp, "second\n")
	sz := fileSize(t, newp)
	for _, tc := range []struct {
		bname string
		lh    *pathRecordingLH
	}{{`A`, lhA}, {`B`, lhB}} {
		key := FileName{BaseName: tc.bname, FilePath: newp}
		waitForState(t, fm, key, sz)
		if got, _ := tc.lh.pathFor(`second`); got != newp {
			t.Errorf("filter %s reported line under %q, want %q", tc.bname, got, newp)
		}
		if v, ok := flushedState(t, fm, stateFile, key); !ok || v != sz {
			t.Errorf("filter %s state file has %d (present %v), want %d", tc.bname, v, ok, sz)
		}
	}
}

// A file replaced at the same path and picked up by LoadFile (which keeps
// existing state) must be read from the start, not from the old file's offset.
func TestLoadFileReplacedFileStartsAtZero(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	fm, stateFile, lh := newStateTestManager(t)
	if err := fm.AddFilter(stateTestBase, dir, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, `app.log`)
	key := FileName{BaseName: stateTestBase, FilePath: p}
	appendFile(t, p, "a long first line\nand another one\n")
	if ok, err := fm.LoadFile(p); err != nil || !ok {
		t.Fatal("failed to follow", ok, err)
	}
	waitForState(t, fm, key, fileSize(t, p))

	// the replacement is shorter than the old offset
	tmp := filepath.Join(dir, `app.tmp`)
	appendFile(t, tmp, "a\nb\nc\n")
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
	if ok, err := fm.LoadFile(p); err != nil || !ok {
		t.Fatal("failed to follow replacement", ok, err)
	}
	sz := fileSize(t, p)
	waitForState(t, fm, key, sz)
	for _, ln := range []string{`a`, `b`, `c`} {
		if _, ok := lh.pathFor(ln); !ok {
			t.Errorf("line %q of the replacement was not handled", ln)
		}
	}
	if v, ok := flushedState(t, fm, stateFile, key); !ok || v != sz {
		t.Fatalf("state file has %d (present %v), want %d", v, ok, sz)
	}
}

type lineCountLH struct {
	testTagger
	mtx sync.Mutex
	n   map[string]int
}

func (h *lineCountLH) HandleLog(b []byte, ts time.Time, fname string) error {
	h.mtx.Lock()
	h.n[string(b)]++
	h.mtx.Unlock()
	return nil
}

func (h *lineCountLH) get(s string) int { h.mtx.Lock(); defer h.mtx.Unlock(); return h.n[s] }

// A file renamed into another filter over a followed file must keep its own offset.
func TestRenameFollowerOverFollowedFileKeepsState(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	sub := filepath.Join(dir, `sub`)
	if err := os.Mkdir(sub, 0750); err != nil {
		t.Fatal(err)
	}
	fm, _, _ := newStateTestManager(t)
	lh := &lineCountLH{n: map[string]int{}}
	for _, loc := range []string{dir, sub} {
		if err := fm.AddFilter(stateTestBase, loc, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(dir, `f.log`)
	dst := filepath.Join(sub, `g.log`)
	appendFile(t, src, "a\nb\n")
	appendFile(t, dst, "old\n")
	for _, p := range []string{src, dst} {
		if ok, err := fm.NewFollower(p); err != nil || !ok {
			t.Fatal("failed to follow", ok, err)
		}
		waitForState(t, fm, FileName{BaseName: stateTestBase, FilePath: p}, fileSize(t, p))
	}
	if err := os.Rename(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := fm.RenameFollower(src); err != nil {
		t.Fatal(err)
	}
	appendFile(t, dst, "c\n")
	waitForState(t, fm, FileName{BaseName: stateTestBase, FilePath: dst}, fileSize(t, dst))
	if n := lh.get(`a`); n != 1 {
		t.Fatalf("line a handled %d times, want 1", n)
	}
}

// A file renamed over a followed file in the same directory must close the
// replaced file's follower instead of dropping it from the map while it runs.
func TestRenameFollowerOverFollowedFileClosesReplaced(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	fm, _, lh := newStateTestManager(t)
	if err := fm.AddFilter(stateTestBase, dir, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, `a.log`)
	dst := filepath.Join(dir, `b.log`)
	appendFile(t, src, "a\n")
	appendFile(t, dst, "b\n")
	for _, p := range []string{src, dst} {
		if ok, err := fm.NewFollower(p); err != nil || !ok {
			t.Fatal("failed to follow", ok, err)
		}
		waitForState(t, fm, FileName{BaseName: stateTestBase, FilePath: p}, fileSize(t, p))
	}
	dstKey := FileName{BaseName: stateTestBase, FilePath: dst}
	fm.mtx.Lock()
	replaced := fm.followers[dstKey]
	fm.mtx.Unlock()

	if err := os.Rename(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := fm.RenameFollower(src); err != nil {
		t.Fatal(err)
	}
	if replaced.Running() {
		t.Fatal("follower of the replaced file is still running")
	}
	if n := fm.Followed(); n != 1 {
		t.Fatalf("following %d files, want 1", n)
	}
	appendFile(t, dst, "c\n")
	waitForState(t, fm, dstKey, fileSize(t, dst))
}

// When the Create for the new name arrives before RenameFollower handles the
// rename (e.g. a dropped event), checkRename must close the replaced follower.
func TestCheckRenameOverFollowedFileClosesReplaced(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	fm, _, lh := newStateTestManager(t)
	if err := fm.AddFilter(stateTestBase, dir, []string{`*.log`}, lh, FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, `a.log`)
	dst := filepath.Join(dir, `b.log`)
	appendFile(t, src, "a\n")
	appendFile(t, dst, "b\n")
	for _, p := range []string{src, dst} {
		if ok, err := fm.NewFollower(p); err != nil || !ok {
			t.Fatal("failed to follow", ok, err)
		}
		waitForState(t, fm, FileName{BaseName: stateTestBase, FilePath: p}, fileSize(t, p))
	}
	dstKey := FileName{BaseName: stateTestBase, FilePath: dst}
	fm.mtx.Lock()
	replaced := fm.followers[dstKey]
	fm.mtx.Unlock()

	if err := os.Rename(src, dst); err != nil {
		t.Fatal(err)
	}
	// the Create for dst, with no RenameFollower call for src first
	if ok, err := fm.NewFollower(dst); err != nil || !ok {
		t.Fatal("failed to handle create", ok, err)
	}
	if replaced.Running() {
		t.Fatal("follower of the replaced file is still running")
	}
	if n := fm.Followed(); n != 1 {
		t.Fatalf("following %d files, want 1", n)
	}
	appendFile(t, dst, "c\n")
	waitForState(t, fm, dstKey, fileSize(t, dst))
	if got, _ := lh.pathFor(`c`); got != dst {
		t.Fatalf("line c reported under %q, want %q", got, dst)
	}
}
