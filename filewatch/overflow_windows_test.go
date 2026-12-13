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

// parkOnError leaves a stopped follower's watcher reader blocked sending an overflow error nobody reads, as after
// the routine exits in a busy directory: a rename parks the reader on an event, the flood overflows the directory
// buffer meanwhile, and taking the events lets the reader reach the overflow
func parkOnError(t *testing.T, fl *follower, dir string) {
	t.Helper()
	if err := os.Rename(fl.FilePath, filepath.Join(dir, "g.log")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	floodDir(t, dir, 4000)
	for n := 0; ; n++ {
		select {
		case <-fl.fsn.Events:
			continue
		case <-time.After(500 * time.Millisecond):
		}
		if n == 0 {
			t.Fatal("no event from the rename")
		}
		return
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

// TestFollowerCloseWithUnreadOverflow closes a follower whose watcher is stuck sending an overflow error; fsnotify's
// reader takes Close's signal there and plain Close never returns
func TestFollowerCloseWithUnreadOverflow(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.log")
	appendNamed(t, p, "a", 10)
	lh := newSafeTrackingLH()
	fl, err := NewFollower(FollowerConfig{BaseName: bName, FilePath: p, State: new(int64), Handler: lh})
	if err != nil {
		t.Fatal(err)
	}
	if err = fl.Start(); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 10 })
	if err = fl.Stop(); err != nil {
		t.Fatal(err)
	}
	parkOnError(t, fl, dir)
	closeWithin(t, fl, 20*time.Second)
}

// TestFollowerKeepsReadingAfterOverflow overflows a running follower's watcher while its handler is blocked; the
// follower must keep reading the file afterwards instead of ending on the overflow error
func TestFollowerKeepsReadingAfterOverflow(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.log")
	lh := &gateLH{traceLH: newTraceLH(), slow: "f.log", gate: make(chan struct{})}
	appendNamed(t, p, "a", 1)
	fl, err := NewFollower(FollowerConfig{BaseName: bName, FilePath: p, State: new(int64), Handler: lh})
	if err != nil {
		t.Fatal(err)
	}
	if err = fl.Start(); err != nil {
		close(lh.gate)
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) //blocked on the first line
	q := filepath.Join(dir, "g.log")
	if err = os.Rename(p, q); err != nil { //events the blocked routine can't take, so the reader parks on them
		t.Fatal(err)
	}
	if err = os.Rename(q, p); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	floodDir(t, dir, 4000)
	close(lh.gate)
	time.Sleep(time.Second) //the routine takes the event, then the overflow
	if !fl.Running() {
		t.Fatalf("follower routine ended: %v", fl.err)
	}
	appendNamed(t, p, "b", 10)
	waitWithin(t, 3*tickInterval, "lines after the overflow", func() bool { return lh.missing("b", 10) == 0 })
	closeWithin(t, fl, 20*time.Second)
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

// TestWatchErrorsRecoverable keeps a follower going on any watcher error, not just ErrEventOverflow
func TestWatchErrorsRecoverable(t *testing.T) {
	for _, err := range []error{fsnotify.ErrEventOverflow, errors.New("Windows system assumed buffer larger than it is, events have likely been missed")} {
		if !watchErrRecoverable(err) {
			t.Errorf("%v ends the follower", err)
		}
	}
}
