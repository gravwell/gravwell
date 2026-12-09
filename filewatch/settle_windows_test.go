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
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func appendNamed(t *testing.T, pth, prefix string, n int) {
	t.Helper()
	fout, err := os.OpenFile(pth, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		fmt.Fprintf(fout, "%s-%d\n", prefix, i)
	}
	if err = fout.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitWithin(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (h *safeTrackingLH) count() int {
	h.Lock()
	defer h.Unlock()
	return h.cnt
}

func (h *safeTrackingLH) hasPrefix(p string) bool {
	h.Lock()
	defer h.Unlock()
	for k := range h.mp {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

func startTestWatcher(t *testing.T, lh handler, setup func(*WatchManager)) (string, *WatchManager) {
	t.Helper()
	dir := t.TempDir()
	w, err := NewWatcher(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	setup(w)
	if err = w.Add(WatchConfig{ConfigName: bName, BaseDir: dir, FileFilter: `*.log`, Hnd: lh}); err != nil {
		t.Fatal(err)
	}
	if err = w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return dir, w
}

func TestLaunchSkipsUnwantedAndMissing(t *testing.T) {
	dir := t.TempDir()
	fm, err := NewFilterManager(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer fm.Close()
	if err = fm.AddFilter(bName, dir, []string{`*.log`}, newSafeTrackingLH(), FollowerEngineConfig{}); err != nil {
		t.Fatal(err)
	}
	appendNamed(t, filepath.Join(dir, "capture.tmp"), "tmp", 1)
	for _, name := range []string{"capture.tmp", "missing.tmp", "gone.log"} {
		if ok, err := fm.LoadFile(filepath.Join(dir, name)); err != nil || ok {
			t.Fatalf("%s: got ok=%v err=%v, want false, nil", name, ok, err)
		}
	}
	if len(fm.states) != 0 || len(fm.followers) != 0 {
		t.Fatalf("expected no states or followers, got %d / %d", len(fm.states), len(fm.followers))
	}
}

func TestCloseInactiveReopensOnWrite(t *testing.T) {
	lh := newSafeTrackingLH()
	dir, w := startTestWatcher(t, lh, func(w *WatchManager) { w.SetCloseInactive(1500 * time.Millisecond) })
	pth := filepath.Join(dir, "job.log")

	appendNamed(t, pth, "a", 10)
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 10 })
	waitWithin(t, 5*time.Second, "inactive close", func() bool { return w.Followers() == 0 })

	fi, err := os.Stat(pth)
	if err != nil {
		t.Fatal(err)
	}
	w.fman.mtx.Lock()
	st := w.fman.seekInfo(bName, pth)
	w.fman.mtx.Unlock()
	if st == nil || atomic.LoadInt64(st) != fi.Size() {
		t.Fatalf("offset not kept after close: %v, want %d", st, fi.Size())
	}

	appendNamed(t, pth, "b", 10)
	waitWithin(t, 5*time.Second, "lines after reopen", func() bool { return lh.count() >= 20 })
	time.Sleep(200 * time.Millisecond)
	if c := lh.count(); c != 20 || lh.Len() != 20 {
		t.Fatalf("got %d lines (%d unique), want 20 with no duplicates", c, lh.Len())
	}
}

func TestNewFileDelay(t *testing.T) {
	lh := newSafeTrackingLH()
	dir, w := startTestWatcher(t, lh, func(w *WatchManager) { w.SetNewFileDelay(2 * time.Second) })

	short := filepath.Join(dir, "short.log")
	appendNamed(t, short, "short", 5)
	appendNamed(t, filepath.Join(dir, "keep.log"), "keep", 5)
	empty := filepath.Join(dir, "empty.log")
	if err := os.WriteFile(empty, nil, 0640); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := os.Remove(short); err != nil {
		t.Fatal(err)
	}

	time.Sleep(time.Second)
	if n := w.Followers(); n != 0 || lh.count() != 0 {
		t.Fatalf("opened files before the delay: %d followers, %d lines", n, lh.count())
	}
	waitWithin(t, 5*time.Second, "keep.log lines", func() bool { return lh.count() == 5 })
	if lh.hasPrefix("short") {
		t.Fatal("read a file deleted before the delay ran out")
	}
	if w.Followers() != 1 {
		t.Fatalf("got %d followers, want only keep.log (empty.log should still be pending)", w.Followers())
	}

	appendNamed(t, empty, "late", 3)
	waitWithin(t, 5*time.Second, "empty.log lines once written", func() bool { return lh.count() == 8 })
}

func TestStateSavedOnClose(t *testing.T) {
	lh := newSafeTrackingLH()
	dir := t.TempDir()
	stPath := filepath.Join(t.TempDir(), "state")
	w, err := NewWatcher(stPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Add(WatchConfig{ConfigName: bName, BaseDir: dir, FileFilter: `*.log`, Hnd: lh}); err != nil {
		t.Fatal(err)
	}
	if err = w.Start(); err != nil {
		t.Fatal(err)
	}
	const files = 50
	for i := 0; i < files; i++ {
		appendNamed(t, filepath.Join(dir, fmt.Sprintf("job_%03d.log", i)), fmt.Sprintf("job%d", i), 3)
	}
	waitWithin(t, 10*time.Second, "all lines", func() bool { return lh.count() == files*3 })
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := ReadStateFile(stPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != files {
		t.Fatalf("state file has %d files after close, want %d", len(st), files)
	}
	for k, v := range st {
		if v == 0 {
			t.Fatalf("%s saved with offset 0", k)
		}
	}
}

func TestPruneDeleted(t *testing.T) {
	lh := newSafeTrackingLH()
	dir, w := startTestWatcher(t, lh, func(*WatchManager) {})
	pth := filepath.Join(dir, "gone.log")
	appendNamed(t, pth, "g", 3)
	waitWithin(t, 5*time.Second, "lines", func() bool { return lh.count() == 3 })
	w.fman.mtx.Lock()
	for _, flw := range w.fman.followers {
		flw.deleted.Store(true) //what the routine does when it sees DeletePending on windows
	}
	w.fman.mtx.Unlock()
	w.fman.PruneDeleted()
	w.fman.mtx.Lock()
	st := w.fman.seekInfo(bName, pth)
	w.fman.mtx.Unlock()
	if n := w.Followers(); n != 0 || st != nil {
		t.Fatalf("got %d followers and state %v after prune, want none", n, st)
	}
}
