//go:build windows
// +build windows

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
	"sort"
	"sync/atomic"
	"testing"
	"time"
)

func (h *safeTrackingLH) missing(prefix string, n int) (miss int) {
	h.Lock()
	defer h.Unlock()
	for i := 0; i < n; i++ {
		if _, ok := h.mp[fmt.Sprintf("%s-%d", prefix, i)]; !ok {
			miss++
		}
	}
	return
}

// TestRotation renames the live log and starts a new one under the old name, the way services rotate
func TestRotation(t *testing.T) {
	cases := []struct {
		name    string
		rotated string // name the current log is renamed to
		matches bool   // rotated name still matches the filter
		closed  bool   // rotate while Close-Inactive has the follower closed
	}{
		{"open-rotated-matches", "app.1.log", true, false},
		{"open-rotated-ignored", "app.log.1", false, false},
		{"closed-rotated-matches", "app.1.log", true, true},
		{"closed-rotated-ignored", "app.log.1", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lh := newSafeTrackingLH()
			dir, w := startTestWatcher(t, lh, func(w *WatchManager) {
				if c.closed {
					w.SetCloseInactive(1500 * time.Millisecond)
				}
			})
			cur := filepath.Join(dir, "app.log")
			appendNamed(t, cur, "a", 20)
			waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 20 })
			if c.closed {
				waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })
			}

			// lines written right before the rename, possibly not read yet
			appendNamed(t, cur, "late", 5)
			if err := os.Rename(cur, filepath.Join(dir, c.rotated)); err != nil {
				t.Fatal(err)
			}
			appendNamed(t, cur, "new", 20)
			want := 45
			if c.matches {
				// a service flushing its old handle after the rename
				appendNamed(t, filepath.Join(dir, c.rotated), "after", 5)
				want = 50
			}
			waitWithin(t, 5*time.Second, "new file lines", func() bool { return lh.missing("new", 20) == 0 })
			//the follower's own watch drops after a rename, so these can wait for its poll tick
			waitWithin(t, 3*tickInterval, "rotated file lines", func() bool { return lh.count() >= want })
			time.Sleep(500 * time.Millisecond)

			if dups := lh.count() - lh.Len(); dups != 0 {
				t.Fatalf("%d duplicate lines (%d total, %d unique)", dups, lh.count(), lh.Len())
			}
			if m := lh.missing("a", 20) + lh.missing("new", 20); m != 0 {
				t.Fatalf("missing %d lines from before the rotation or from the new file", m)
			}
			if m := lh.missing("late", 5); m != 0 {
				t.Fatalf("missing %d lines written just before the rotation", m)
			}
			if c.matches {
				if m := lh.missing("after", 5); m != 0 {
					t.Fatalf("missing %d lines written to the rotated file", m)
				}
			}
		})
	}
}

// TestNewFileDelayRotation rotates a new log to an ignored name before New-File-Delay lets us open it
func TestNewFileDelayRotation(t *testing.T) {
	lh := newSafeTrackingLH()
	dir, _ := startTestWatcher(t, lh, func(w *WatchManager) { w.SetNewFileDelay(2 * time.Second) })
	cur := filepath.Join(dir, "app.log")
	appendNamed(t, cur, "p", 10)
	time.Sleep(300 * time.Millisecond)
	if err := os.Rename(cur, filepath.Join(dir, "app.log.1")); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, cur, "q", 10)
	waitWithin(t, 6*time.Second, "lines from both files", func() bool { return lh.count() >= 20 })
	time.Sleep(300 * time.Millisecond)
	if m := lh.missing("p", 10) + lh.missing("q", 10); m != 0 || lh.count() != 20 {
		t.Fatalf("got %d lines, %d missing, want 20", lh.count(), m)
	}
}

// TestNewFileDelayAcrossRenames rotates a new log through matching names, each living less than New-File-Delay,
// then deletes it; the delay must count from when the file was created, not from its latest name
func TestNewFileDelayAcrossRenames(t *testing.T) {
	lh := newSafeTrackingLH()
	dir, _ := startTestWatcher(t, lh, func(w *WatchManager) { w.SetNewFileDelay(2 * time.Second) })
	name := filepath.Join(dir, "app.log")
	appendNamed(t, name, "r", 10)
	for i := 1; i <= 3; i++ {
		time.Sleep(700 * time.Millisecond)
		to := filepath.Join(dir, fmt.Sprintf("app.%d.log", i))
		if err := os.Rename(name, to); err != nil {
			t.Fatal(err)
		}
		name = to
	}
	time.Sleep(1500 * time.Millisecond) //3.6s after creation, but only 1.5s after the last rename
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if lh.count() != 10 || lh.missing("r", 10) != 0 {
		t.Fatalf("got %d lines, %d missing, want 10", lh.count(), lh.missing("r", 10))
	}
}

// traceLH counts every line it gets and where it came from, so a duplicate can be traced
type traceLH struct {
	safeTrackingLH
	seen map[string][]string
}

func newTraceLH() *traceLH {
	return &traceLH{safeTrackingLH: safeTrackingLH{mp: map[string]time.Time{}}, seen: map[string][]string{}}
}

func (h *traceLH) HandleLog(b []byte, ts time.Time, fname string) error {
	if err := h.safeTrackingLH.HandleLog(b, ts, fname); err != nil {
		return err
	}
	h.Lock()
	defer h.Unlock()
	h.seen[string(b)] = append(h.seen[string(b)], filepath.Base(fname))
	return nil
}

func (h *traceLH) dups() (out []string) {
	h.Lock()
	defer h.Unlock()
	for ln, from := range h.seen {
		if len(from) > 1 {
			out = append(out, fmt.Sprintf("%s:%v", ln, from))
		}
	}
	sort.Strings(out)
	return
}

func checkOnce(t *testing.T, lh *traceLH, want map[string]int) {
	t.Helper()
	if d := lh.dups(); len(d) != 0 {
		t.Fatalf("%d duplicate lines: %v", len(d), d)
	}
	for p, n := range want {
		if m := lh.missing(p, n); m != 0 {
			t.Fatalf("missing %d of %d %q lines", m, n, p)
		}
	}
}

// TestRotationOntoExisting renames the live log over the previous rotation, which Windows replaces in place.
// Windows refuses to replace a file we hold open, so this only works once Close-Inactive has closed it.
func TestRotationOntoExisting(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late=%v", late), func(t *testing.T) {
			lh := newTraceLH()
			dir, w := startTestWatcher(t, lh, func(w *WatchManager) { w.SetCloseInactive(1500 * time.Millisecond) })
			cur, old := filepath.Join(dir, "app.log"), filepath.Join(dir, "app.1.log")
			appendNamed(t, old, "old", 10)
			appendNamed(t, cur, "a", 20)
			waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 30 })
			oldID, err := getFileIdFromName(old)
			if err != nil {
				t.Fatal(err)
			}
			waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })

			nLate := 0
			if late {
				nLate = 5 //a write right before the rename, its event is handled after the rotation
				appendNamed(t, cur, "late", nLate)
			}
			if err := os.Rename(cur, old); err != nil {
				t.Fatal(err)
			}
			appendNamed(t, cur, "new", 20)
			appendNamed(t, old, "after", 5)
			waitWithin(t, 3*tickInterval, "all lines", func() bool { return lh.count() >= 55+nLate })
			time.Sleep(500 * time.Millisecond)
			checkOnce(t, lh, map[string]int{"old": 10, "a": 20, "late": nLate, "new": 20, "after": 5})

			w.fman.mtx.Lock()
			_, stale := w.fman.closedByID[oldID]
			w.fman.mtx.Unlock()
			if stale {
				t.Fatal("kept a closed record for the file the rename replaced")
			}
		})
	}
}

// TestCloseInactiveTwoFilters rotates a closed file that two filters follow, each must resume at its own offset
func TestCloseInactiveTwoFilters(t *testing.T) {
	lh1, lh2 := newTraceLH(), newTraceLH()
	dir := t.TempDir()
	w, err := NewWatcher(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	w.SetCloseInactive(1500 * time.Millisecond)
	if err = w.Add(WatchConfig{ConfigName: bName, BaseDir: dir, FileFilter: `*.log`, Hnd: lh1}); err != nil {
		t.Fatal(err)
	}
	if err = w.Add(WatchConfig{ConfigName: "second", BaseDir: dir, FileFilter: `app*`, Hnd: lh2}); err != nil {
		t.Fatal(err)
	}
	if err = w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })

	cur := filepath.Join(dir, "app.log")
	appendNamed(t, cur, "a", 20)
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh1.count() == 20 && lh2.count() == 20 })
	waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })

	appendNamed(t, cur, "late", 5)
	if err := os.Rename(cur, filepath.Join(dir, "app.1.log")); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, cur, "new", 20)
	appendNamed(t, filepath.Join(dir, "app.1.log"), "after", 5)
	waitWithin(t, 3*tickInterval, "all lines", func() bool { return lh1.count() >= 50 && lh2.count() >= 50 })
	time.Sleep(500 * time.Millisecond)
	want := map[string]int{"a": 20, "late": 5, "new": 20, "after": 5}
	checkOnce(t, lh1, want)
	checkOnce(t, lh2, want)
}

// TestCloseInactiveTruncated truncates a closed file in place, the copytruncate rotation style
func TestCloseInactiveTruncated(t *testing.T) {
	lh := newTraceLH()
	dir, w := startTestWatcher(t, lh, func(w *WatchManager) { w.SetCloseInactive(1500 * time.Millisecond) })
	cur := filepath.Join(dir, "app.log")
	appendNamed(t, cur, "a", 50)
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 50 })
	waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })

	if err := os.Truncate(cur, 0); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, cur, "t", 5) //shorter than the saved offset
	waitWithin(t, 3*tickInterval, "lines after truncate", func() bool { return lh.missing("t", 5) == 0 })
	time.Sleep(500 * time.Millisecond)
	checkOnce(t, lh, map[string]int{"a": 50, "t": 5})
}

// TestCloseInactiveRecreated deletes a closed file and creates a new one under its name
func TestCloseInactiveRecreated(t *testing.T) {
	lh := newTraceLH()
	dir, w := startTestWatcher(t, lh, func(w *WatchManager) { w.SetCloseInactive(1500 * time.Millisecond) })
	cur := filepath.Join(dir, "app.log")
	appendNamed(t, cur, "a", 20)
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 20 })
	waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })

	if err := os.Remove(cur); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, cur, "n", 30) //longer than the old file, a stale offset would skip lines
	waitWithin(t, 5*time.Second, "new file lines", func() bool { return lh.count() >= 50 })
	time.Sleep(500 * time.Millisecond)
	checkOnce(t, lh, map[string]int{"a": 20, "n": 30})
}

func startRecursiveWatcher(t *testing.T, lh handler) (string, *WatchManager) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0750); err != nil {
		t.Fatal(err)
	}
	w, err := NewWatcher(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	w.SetCloseInactive(1500 * time.Millisecond)
	if err = w.Add(WatchConfig{ConfigName: bName, BaseDir: dir, FileFilter: `*.log`, Hnd: lh, Recursive: true}); err != nil {
		t.Fatal(err)
	}
	if err = w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return dir, w
}

// TestRecursiveClosedRotation rotates a closed file in a subdirectory; every directory's filter shares the base name
func TestRecursiveClosedRotation(t *testing.T) {
	for _, rotated := range []string{"app.1.log", "app.log.1"} {
		t.Run(rotated, func(t *testing.T) {
			lh := newTraceLH()
			dir, w := startRecursiveWatcher(t, lh)
			top := filepath.Join(dir, "top.log")
			appendNamed(t, top, "top", 5) //a follower in the parent directory too
			cur := filepath.Join(dir, "sub", "app.log")
			appendNamed(t, cur, "a", 20)
			waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 25 })
			waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })

			appendNamed(t, cur, "late", 5)
			if err := os.Rename(cur, filepath.Join(dir, "sub", rotated)); err != nil {
				t.Fatal(err)
			}
			appendNamed(t, cur, "new", 20)
			want := map[string]int{"top": 5, "a": 20, "late": 5, "new": 20}
			if rotated == "app.1.log" {
				appendNamed(t, filepath.Join(dir, "sub", rotated), "after", 5)
				want["after"] = 5
			}
			total := 0
			for _, n := range want {
				total += n
			}
			waitWithin(t, 3*tickInterval, "all lines", func() bool { return lh.count() >= total })
			time.Sleep(500 * time.Millisecond)
			checkOnce(t, lh, want)
		})
	}
}

// TestRemovedDirForgetsClosed deletes a watched subdirectory holding a closed file
func TestRemovedDirForgetsClosed(t *testing.T) {
	lh := newTraceLH()
	dir, w := startRecursiveWatcher(t, lh)
	sub := filepath.Join(dir, "sub")
	appendNamed(t, filepath.Join(sub, "app.log"), "a", 10)
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 10 })
	waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })
	closedIn := func() (n int) {
		w.fman.mtx.Lock()
		defer w.fman.mtx.Unlock()
		for p, lst := range w.fman.closedByPath {
			if filepath.Dir(p) == sub {
				n += len(lst)
			}
		}
		return
	}
	if closedIn() == 0 {
		t.Fatal("no closed record before the removal")
	}
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 5*time.Second, "closed records dropped", func() bool { return closedIn() == 0 })

	//the directory comes back with a new file under the old name, it starts from the top
	if err := os.Mkdir(sub, 0750); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) //let the parent's Create event re-add the directory watch
	appendNamed(t, filepath.Join(sub, "app.log"), "n", 15)
	waitWithin(t, 3*tickInterval, "new file lines", func() bool { return lh.count() >= 25 })
	time.Sleep(500 * time.Millisecond)
	checkOnce(t, lh, map[string]int{"a": 10, "n": 15})
}

// TestClosedReopenOneFilterFails reopens a closed file while one of its two filters can't open it,
// the next write must start that filter at its own saved offset
func TestClosedReopenOneFilterFails(t *testing.T) {
	dir := t.TempDir()
	fail := failFollowers(t, "fa")
	fail.Store(false)
	w, err := NewWatcher(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	w.SetCloseInactive(1500 * time.Millisecond)
	lhs := [2]*traceLH{newTraceLH(), newTraceLH()}
	for i, n := range []string{"fa", "fb"} {
		if err = w.Add(WatchConfig{ConfigName: n, BaseDir: dir, FileFilter: `*.log`, Hnd: lhs[i]}); err != nil {
			t.Fatal(err)
		}
	}
	if err = w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })

	p := filepath.Join(dir, "app.log")
	appendNamed(t, p, "a", 10)
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lhs[0].count() == 10 && lhs[1].count() == 10 })
	waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })

	fail.Store(true)
	appendNamed(t, p, "b", 10)
	waitWithin(t, 5*time.Second, "fb lines", func() bool { return lhs[1].count() == 20 })
	fail.Store(false)
	appendNamed(t, p, "c", 10)
	waitWithin(t, 3*tickInterval, "fa catches up", func() bool { return lhs[0].count() >= 30 && lhs[1].count() >= 30 })
	time.Sleep(500 * time.Millisecond)
	for _, lh := range lhs {
		checkOnce(t, lh, map[string]int{"a": 10, "b": 10, "c": 10})
	}
}

// TestRenameLookupRacesNextRename renames a followed file again while the rename lookup is reading IDs, so the
// directory listing has neither the name it was renamed to nor the name it ends up with
func TestRenameLookupRacesNextRename(t *testing.T) {
	dir := t.TempDir()
	fm, lh := newTestFilterManager(t, dir)
	pa, pb, pc := filepath.Join(dir, "testa"), filepath.Join(dir, "testb"), filepath.Join(dir, "testc")
	cnt, _, err := writeLines(pa)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fm.LoadFile(pa); err != nil {
		t.Fatal(err)
	}
	waitForCount(t, lh, cnt)
	fm.mtx.Lock()
	orig := fm.followers[FileName{BaseName: bName, FilePath: pa}]
	fm.mtx.Unlock()

	var moved atomic.Bool
	fileIdLookup = func(p string) (FileId, error) {
		if p == pb && moved.CompareAndSwap(false, true) {
			if err := os.Rename(pb, pc); err != nil {
				t.Error(err)
			}
		}
		return getFileIdFromName(p)
	}
	t.Cleanup(func() { fileIdLookup = getFileIdFromName })

	if err := os.Rename(pa, pb); err != nil {
		t.Fatal(err)
	}
	if err := fm.RenameFollower(pa); err != nil {
		t.Fatal(err)
	}
	if !moved.Load() {
		t.Fatal("the second rename did not happen during the lookup")
	}
	if err := fm.RenameFollower(pb); err != nil {
		t.Fatal(err)
	}
	if _, err := fm.NewFollower(pc); err != nil {
		t.Fatal(err)
	}
	fm.mtx.Lock()
	cur, n := fm.followers[FileName{BaseName: bName, FilePath: pc}], len(fm.followers)
	fm.mtx.Unlock()
	if orig == nil || cur != orig || n != 1 {
		t.Fatalf("original follower was not kept under its final name (%d followers)", n)
	}
	time.Sleep(250 * time.Millisecond)
	if got := lh.Count(); got != cnt {
		t.Fatalf("renamed file was re-read: got %d lines, want %d", got, cnt)
	}
}

// TestPendingLaunchAfterNameReused fires New-File-Delay's timer between a rotation on disk and its events: the
// queued name now holds another followed file, which must not take over the name and close the first file's follower
func TestPendingLaunchAfterNameReused(t *testing.T) {
	dir := t.TempDir()
	lh := newTraceLH()
	w, err := NewWatcher(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	w.SetNewFileDelay(time.Second)
	if err = w.Add(WatchConfig{ConfigName: bName, BaseDir: dir, FileFilter: `*.log`, Hnd: lh}); err != nil {
		t.Fatal(err)
	}
	//not started: events queue up, and the test hands them to the manager in order
	p1, p2, p3 := filepath.Join(dir, "app.1.log"), filepath.Join(dir, "app.2.log"), filepath.Join(dir, "app.3.log")
	appendNamed(t, p2, "x", 20)
	appendNamed(t, p1, "y", 20)
	for _, p := range []string{p2, p1} {
		if _, err := w.fman.LoadFile(p); err != nil {
			t.Fatal(err)
		}
	}
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 40 })
	xid, err := getFileIdFromName(p2)
	if err != nil {
		t.Fatal(err)
	}
	if w.deferNewFile(p2) {
		t.Fatal("held back a Create for a file we already follow")
	}

	//a Create for p2 queued earlier, whose delay ran out just as the next rotation landed
	if w.pending == nil {
		w.pending, w.moved = map[string]pendingFile{}, map[FileId]movedFile{}
	}
	w.pending[p2] = pendingFile{since: time.Now().Add(-time.Minute), id: xid}
	if err := os.Rename(p2, p3); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p1, p2); err != nil {
		t.Fatal(err)
	}
	w.launchPending()

	//now the events for that rotation, in order
	if err := w.renameWatchedFile(p2); err != nil {
		t.Fatal(err)
	}
	if _, err := w.watchNewFile(p3); err != nil {
		t.Fatal(err)
	}
	if err := w.renameWatchedFile(p1); err != nil {
		t.Fatal(err)
	}
	if _, err := w.watchNewFile(p2); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	checkOnce(t, lh, map[string]int{"x": 20, "y": 20})
	if lh.count() != 40 {
		t.Fatalf("got %d lines, want 40", lh.count())
	}
}
