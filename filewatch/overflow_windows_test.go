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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// floodDir creates and deletes n long-named files, far more change records than a 64 KB watch buffer holds
func floodDir(t *testing.T, dir string, n int) {
	t.Helper()
	pad := strings.Repeat("x", 80)
	for i := 0; i < n; i++ {
		x := filepath.Join(dir, fmt.Sprintf("churn-%05d-%s.tmp", i, pad))
		if err := os.WriteFile(x, []byte("x"), 0640); err != nil {
			t.Fatal(err)
		}
		os.Remove(x)
	}
}

func closeWithin(t *testing.T, fl *follower, d time.Duration) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fl.Close() }()
	select {
	case err := <-done:
		if errors.Is(err, errWatcherCloseTimeout) {
			t.Fatal("follower Close gave up on its watcher")
		}
	case <-time.After(d):
		t.Fatal("follower Close hung")
	}
}

// TestFollowerHasNoWatcher checks a follower here has no directory watcher of its own, so a busy folder can't
// overflow it or hang its Close, and that it still reads new lines
func TestFollowerHasNoWatcher(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.log")
	appendNamed(t, p, "a", 10)
	lh := newTraceLH()
	fl, err := NewFollower(FollowerConfig{BaseName: bName, FilePath: p, State: new(int64), Handler: lh})
	if err != nil {
		t.Fatal(err)
	}
	if fl.fsn != nil {
		t.Fatal("follower has its own watcher")
	}
	if err = fl.Start(); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 10 })
	floodDir(t, dir, 4000)
	appendNamed(t, p, "b", 10)
	waitWithin(t, 3*tickInterval, "lines after the flood", func() bool { return lh.missing("b", 10) == 0 })
	closeWithin(t, fl, 5*time.Second)
}

// TestFollowerPoke reads new lines as soon as the WatchManager pokes, not at the next tick
func TestFollowerPoke(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.log")
	appendNamed(t, p, "a", 1)
	lh := newTraceLH()
	fl, err := NewFollower(FollowerConfig{BaseName: bName, FilePath: p, State: new(int64), Handler: lh})
	if err != nil {
		t.Fatal(err)
	}
	if err = fl.Start(); err != nil {
		t.Fatal(err)
	}
	defer fl.Close()
	waitWithin(t, 5*time.Second, "first line", func() bool { return lh.count() == 1 })
	time.Sleep(200 * time.Millisecond) //just after the routine's first read, its tick is ~5s away
	appendNamed(t, p, "b", 5)
	fl.Poke()
	waitWithin(t, tickInterval/2, "lines after a poke", func() bool { return lh.missing("b", 5) == 0 })
}

// TestTickNoticesTruncation truncates a followed file and rewrites less than was there, with no poke as when an
// overflow drops the write: the tick must start over at 0 instead of waiting past the old offset (#3513)
func TestTickNoticesTruncation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.log")
	appendNamed(t, p, "a", 20)
	lh := newTraceLH()
	fl, err := NewFollower(FollowerConfig{BaseName: bName, FilePath: p, State: new(int64), Handler: lh})
	if err != nil {
		t.Fatal(err)
	}
	if err = fl.Start(); err != nil {
		t.Fatal(err)
	}
	defer fl.Close()
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 20 })
	if err = os.Truncate(p, 0); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, p, "b", 3)
	waitWithin(t, 5*followerTick, "lines after the truncation", func() bool { return lh.missing("b", 3) == 0 })
	time.Sleep(2 * followerTick)
	if n := lh.count(); n != 23 {
		t.Fatalf("got %d lines, want 23", n)
	}
}

// rescanWatcher is a watch manager whose routine never runs, so its directory events go unhandled as in an overflow
func rescanWatcher(t *testing.T, recursive bool) (string, *WatchManager, *traceLH) {
	t.Helper()
	dir := t.TempDir()
	w, err := NewWatcher(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	lh := newTraceLH()
	if err = w.Add(WatchConfig{ConfigName: bName, BaseDir: dir, FileFilter: `*.log`, Hnd: lh, Recursive: recursive}); err != nil {
		t.Fatal(err)
	}
	w.rescanFrom = time.Now().Add(-rescanSlack)
	return dir, w, lh
}

// rescan reports missed events and runs housekeeping, as the routine would
func rescan(w *WatchManager) {
	w.eventsMissed()
	w.housekeeping()
}

// steady waits for want lines, then checks no more arrive
func steady(t *testing.T, lh *traceLH, want int) {
	t.Helper()
	waitWithin(t, 3*tickInterval, fmt.Sprintf("%d lines", want), func() bool { return lh.count() >= want })
	time.Sleep(time.Second)
	if n := lh.count(); n != want {
		t.Fatalf("got %d lines, want %d", n, want)
	}
}

// TestRescanStartsMissedFiles drops the Create events of new files: the rescan must start the new log files and
// nothing else, and the late Creates must not read them again even after Max-Files-Watched expunged them
func TestRescanStartsMissedFiles(t *testing.T) {
	dir, w, lh := rescanWatcher(t, false)
	w.SetMaxFilesWatched(5)
	appendNamed(t, filepath.Join(dir, "seen.log"), "s", 5)
	if _, err := w.fman.LoadFile(filepath.Join(dir, "seen.log")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		appendNamed(t, filepath.Join(dir, fmt.Sprintf("job_%d.log", i)), fmt.Sprintf("j%d-", i), 3)
	}
	appendNamed(t, filepath.Join(dir, "capture.tmp"), "x", 1)
	w.housekeeping()
	if n := w.Followers(); n != 1 {
		t.Fatalf("followers before missed events: %d, want 1", n)
	}
	rescan(w)
	if n := w.Followers(); n != 5 {
		t.Fatalf("followers after the rescan: %d, want 5 (Max-Files-Watched)", n)
	}
	for i := 0; i < 20; i++ { //the queued Creates arrive late
		if _, err := w.watchNewFile(filepath.Join(dir, fmt.Sprintf("job_%d.log", i))); err != nil {
			t.Fatal(err)
		}
	}
	steady(t, lh, 5+20*3)
	rescan(w) //nothing new
	steady(t, lh, 65)
}

// TestRescanMovedInFile skips a file older than the routine but finds one moved in later: a move keeps the
// creation and write times, only the change time says it is new here
func TestRescanMovedInFile(t *testing.T) {
	dir, w, lh := rescanWatcher(t, false)
	stage := t.TempDir()
	appendNamed(t, filepath.Join(dir, "old.log"), "o", 2)
	appendNamed(t, filepath.Join(stage, "moved.log"), "m", 3)
	time.Sleep(1500 * time.Millisecond)
	w.rescanFrom = time.Now()
	if err := os.Rename(filepath.Join(stage, "moved.log"), filepath.Join(dir, "moved.log")); err != nil {
		t.Fatal(err)
	}
	rescan(w)
	if n := w.Followers(); n != 1 {
		t.Fatalf("followers: %d, want 1, the moved file only", n)
	}
	steady(t, lh, 3)
}

// TestRescanLostRenameAndRotation drops the events of a rename to a name the filter matches and of a rotation:
// the renamed file keeps its follower and offset, and the new file under the rotated name is followed from the top
func TestRescanLostRenameAndRotation(t *testing.T) {
	dir, w, lh := rescanWatcher(t, false)
	a, app := filepath.Join(dir, "a.log"), filepath.Join(dir, "app.log")
	appendNamed(t, a, "a", 5)
	appendNamed(t, app, "p", 5)
	for _, p := range []string{a, app} {
		if _, err := w.fman.LoadFile(p); err != nil {
			t.Fatal(err)
		}
	}
	steady(t, lh, 10)
	b := filepath.Join(dir, "b.log")
	if err := os.Rename(a, b); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, b, "b", 3)
	if err := os.Rename(app, app+".1"); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, app, "q", 4)
	rescan(w)
	if !w.fman.fullyFollowed(b) || !w.fman.fullyFollowed(app) || w.fman.fullyFollowed(a) {
		t.Fatalf("followed: b.log %v, app.log %v, a.log %v", w.fman.fullyFollowed(b), w.fman.fullyFollowed(app), w.fman.fullyFollowed(a))
	}
	steady(t, lh, 10+3+4)
	if miss := lh.missing("q", 4) + lh.missing("b", 3); miss != 0 {
		t.Fatalf("%d lines missing", miss)
	}
}

// TestRescanRecursiveSubdir drops the Create of a subdirectory under a recursive watch
func TestRescanRecursiveSubdir(t *testing.T) {
	dir, w, lh := rescanWatcher(t, true)
	sub := filepath.Join(dir, "2026-12-12")
	if err := os.Mkdir(sub, 0750); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, filepath.Join(sub, "x.log"), "x", 4)
	rescan(w)
	steady(t, lh, 4)
}

// TestLateCreateKeepsOffset handles a Create that arrives after the file was already read and expunged, as when the
// routine falls behind: it must not read the file again. A new file under the same name still starts at the top
func TestLateCreateKeepsOffset(t *testing.T) {
	dir, w, lh := rescanWatcher(t, false)
	p := filepath.Join(dir, "job.log")
	appendNamed(t, p, "a", 5)
	if _, err := w.fman.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	steady(t, lh, 5)
	w.fman.mtx.Lock()
	_, err := w.fman.nolockRemoveFollower(p, false) //expunged over Max-Files-Watched, offset kept
	w.fman.mtx.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.watchNewFile(p); err != nil { //its late Create
		t.Fatal(err)
	}
	appendNamed(t, p, "b", 2)
	steady(t, lh, 7)
	if err = os.Remove(p); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 5*time.Second, "deleted file released", func() bool { //legacy delete keeps the name until then
		w.fman.PruneDeleted()
		return w.Followers() == 0
	})
	appendNamed(t, p, "c", 3) //a new file took the name
	if _, err = w.watchNewFile(p); err != nil {
		t.Fatal(err)
	}
	steady(t, lh, 10)
	if miss := lh.missing("c", 3); miss != 0 {
		t.Fatalf("%d lines of the new file missing", miss)
	}
}

// TestAddDirWaitsForBusyQueue puts off a new subdirectory while the event queue is over half full: adding a watch
// waits on the watcher's reader, which a full queue blocks, so adding it from the routine then would deadlock
func TestAddDirWaitsForBusyQueue(t *testing.T) {
	dir, w, lh := rescanWatcher(t, true)
	sub := filepath.Join(dir, "2026-12-13")
	if err := os.Mkdir(sub, 0750); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, filepath.Join(sub, "x.log"), "x", 3)
	for len(w.watcher.Events) <= cap(w.watcher.Events)/2 {
		w.watcher.Events <- fsnotify.Event{Name: filepath.Join(dir, "noise.tmp"), Op: fsnotify.Write}
	}
	c := WatchConfig{ConfigName: bName, BaseDir: sub, FileFilter: `*.log`, Hnd: lh, Recursive: true}
	if err := w.addDir(c); err != nil {
		t.Fatal(err)
	}
	w.housekeeping()
	if w.Followers() != 0 {
		t.Fatal("added a watch while the event queue was busy")
	}
	for len(w.watcher.Events) > 0 {
		<-w.watcher.Events
	}
	w.housekeeping()
	steady(t, lh, 3)
}

// TestRemoveDirWithFullQueue unwatches a deleted subdirectory while the event queue is full and the watcher's reader
// is blocked sending to it, as the routine does on its Remove event; a round trip through the reader would hang
func TestRemoveDirWithFullQueue(t *testing.T) {
	dir, w, lh := rescanWatcher(t, true)
	sub := filepath.Join(dir, "2026-12-13")
	if err := os.Mkdir(sub, 0750); err != nil {
		t.Fatal(err)
	}
	if err := w.Add(WatchConfig{ConfigName: bName, BaseDir: sub, FileFilter: `*.log`, Hnd: lh, Recursive: true}); err != nil {
		t.Fatal(err)
	}
fill:
	for {
		select {
		case w.watcher.Events <- fsnotify.Event{Name: filepath.Join(dir, "noise.tmp"), Op: fsnotify.Write}:
		default:
			break fill
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "churn.tmp"), []byte("x"), 0640); err != nil { //the reader blocks sending this
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- w.Remove(sub) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		go func() { //unstick the reader so cleanup can close the watcher
			for range w.watcher.Events {
			}
		}()
		<-done
		t.Fatal("unwatching a removed subdirectory hung while the event queue was full")
	}
}

// TestScanRemovedWaitsForBusyQueue recreates a removed directory while the event queue is busy: scanRemoved must
// leave it for a later tick rather than add a watch, then add it and its files once the queue drains
func TestScanRemovedWaitsForBusyQueue(t *testing.T) {
	dir, w, lh := rescanWatcher(t, false)
	sub := filepath.Join(dir, "2026-12-13")
	if err := os.Mkdir(sub, 0750); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, filepath.Join(sub, "x.log"), "x", 3)
	w.mtx.Lock()
	w.removed[sub] = []WatchConfig{{ConfigName: bName, BaseDir: sub, FileFilter: `*.log`, Hnd: lh}}
	w.mtx.Unlock()
	for len(w.watcher.Events) <= cap(w.watcher.Events)/2 {
		w.watcher.Events <- fsnotify.Event{Name: filepath.Join(dir, "noise.tmp"), Op: fsnotify.Write}
	}
	if err := w.scanRemoved(); err != nil {
		t.Fatal(err)
	}
	w.mtx.Lock()
	_, kept := w.removed[sub]
	w.mtx.Unlock()
	if !kept {
		t.Fatal("re-added a removed directory while the event queue was busy")
	}
	for len(w.watcher.Events) > 0 {
		<-w.watcher.Events
	}
	if err := w.scanRemoved(); err != nil {
		t.Fatal(err)
	}
	steady(t, lh, 3)
}
