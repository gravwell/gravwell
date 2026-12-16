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
	var flws []*follower
	for _, flw := range w.fman.followers {
		flw.deleted.Store(true) //what the routine does when it sees DeletePending on windows
		flws = append(flws, flw)
	}
	w.fman.mtx.Unlock()
	w.fman.PruneDeleted()
	for _, flw := range flws {
		flw.lnr.Close() //and the routine closes its reader, Close leaves that to it
	}
	w.fman.mtx.Lock()
	st := w.fman.seekInfo(bName, pth)
	w.fman.mtx.Unlock()
	if n := w.Followers(); n != 0 || st != nil {
		t.Fatalf("got %d followers and state %v after prune, want none", n, st)
	}
}

func TestStatEntry(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.log")
	appendNamed(t, p, "x", 10)
	for _, name := range []string{p, dir} {
		want, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := statEntry(name)
		if err != nil {
			t.Fatal(err)
		}
		if got.IsDir() != want.IsDir() || got.Name() != want.Name() || (!got.IsDir() && got.Size() != want.Size()) ||
			!got.ModTime().Equal(want.ModTime()) {
			t.Fatalf("%s: got dir=%v size=%d mod=%v, want dir=%v size=%d mod=%v", name, got.IsDir(), got.Size(),
				got.ModTime(), want.IsDir(), want.Size(), want.ModTime())
		}
	}
	if _, err := statEntry(filepath.Join(dir, "missing.log")); !os.IsNotExist(err) {
		t.Fatalf("missing file: got %v, want not exist", err)
	}
}

func TestListDirIds(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0750); err != nil {
		t.Fatal(err)
	}
	//long names so the listing takes more than one read
	want := map[string]FileId{}
	for i := 0; i < 600; i++ {
		p := filepath.Join(dir, fmt.Sprintf("%s-%04d.log", strings.Repeat("n", 100), i))
		if err := os.WriteFile(p, nil, 0640); err != nil {
			t.Fatal(err)
		}
		id, err := getFileIdFromName(p)
		if err != nil {
			t.Fatal(err)
		}
		want[filepath.Base(p)] = id
	}
	ents, partial, err := listDirIds(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !partial {
		t.Fatal("a listing this long should take more than one read")
	}
	var files int
	for _, e := range ents {
		if e.name == "sub" {
			if e.regular {
				t.Fatal("directory listed as a regular file")
			}
			continue
		}
		files++
		if id, ok := want[e.name]; !ok || id != e.id || !e.regular {
			t.Fatalf("%s: id %v regular %v, want %v", e.name, e.id, e.regular, id)
		}
	}
	if files != len(want) {
		t.Fatalf("listed %d files, want %d", files, len(want))
	}
}

// TestNoTouchOnUnwantedFiles deletes and at once re-creates names no filter matches in a watched directory. On
// Windows that keeps a deleted name reserved while anyone holds the file (Server 2019 and older), any open of
// ours makes the re-create fail, as a stat on every Create event used to
func TestNoTouchOnUnwantedFiles(t *testing.T) {
	lh := newSafeTrackingLH()
	dir, _ := startTestWatcher(t, lh, func(w *WatchManager) {})
	var failed int
	var first error
	const n = 2000
	for i := 0; i < n; i++ {
		p := filepath.Join(dir, fmt.Sprintf("capture_%d.tmp", i%10))
		for pass := 0; pass < 2; pass++ {
			fout, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
			if err != nil {
				if failed++; first == nil {
					first = err
				}
				os.Remove(p)
				continue
			}
			fout.WriteString(strings.Repeat("x", 4096))
			fout.Close()
			os.Remove(p)
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d creates failed, first: %v", failed, 2*n, first)
	}
}

// keepsDeletedNames reports whether this Windows keeps a deleted name reserved while anyone holds the file open,
// as Server 2019 and older do
func keepsDeletedNames(t *testing.T) bool {
	t.Helper()
	p := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(p, nil, 0640); err != nil {
		t.Fatal(err)
	}
	h, err := openDeletableFile(p)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if err != nil {
		return true
	}
	f.Close()
	os.Remove(p)
	return false
}

// TestFollowerCloseAfterWatchOverflow floods a followed file's directory until the follower's own watcher overflows.
// fsnotify's Windows backend loses Close's request if an error is waiting to be sent, so a follower that stops
// draining its watcher would hang Close, and with it shutdown
func TestFollowerCloseAfterWatchOverflow(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.log")
	appendNamed(t, p, "a", 10)
	lh := newSafeTrackingLH()
	st := new(int64)
	fl, err := NewFollower(FollowerConfig{BaseName: bName, FilePath: p, State: st, Handler: lh})
	if err != nil {
		t.Fatal(err)
	}
	if err = fl.Start(); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 5*time.Second, "first lines", func() bool { return lh.count() == 10 })
	for i := 0; i < 40000; i++ {
		x := filepath.Join(dir, fmt.Sprintf("churn-%d.tmp", i%500))
		if err := os.WriteFile(x, nil, 0640); err == nil {
			os.Remove(x)
		}
	}
	appendNamed(t, p, "b", 10)
	waitWithin(t, 3*tickInterval, "lines after the flood", func() bool { return lh.count() == 20 })
	done := make(chan struct{})
	go func() {
		fl.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("follower Close hung")
	}
}

// TestFollowerSurvivesWatchOverflowWhileBlocked blocks a follower on a slow handler while its directory churns, so
// its watcher overflows. The follower must keep reading afterwards, and Close must return
func TestFollowerSurvivesWatchOverflowWhileBlocked(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.log")
	lh := &gateLH{traceLH: newTraceLH(), slow: "f.log", gate: make(chan struct{})}
	appendNamed(t, p, "a", 10)
	fl, err := NewFollower(FollowerConfig{BaseName: bName, FilePath: p, State: new(int64), Handler: lh})
	if err != nil {
		t.Fatal(err)
	}
	if err = fl.Start(); err != nil {
		close(lh.gate)
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) //blocked on the first line
	for round := 0; round < 3; round++ {
		for i := 0; i < 20000; i++ {
			x := filepath.Join(dir, fmt.Sprintf("churn-%d.tmp", i%500))
			if err := os.WriteFile(x, nil, 0640); err == nil {
				os.Remove(x)
			}
		}
		if round == 0 {
			close(lh.gate)
		}
	}
	appendNamed(t, p, "b", 10)
	waitWithin(t, 3*tickInterval, "lines after the overflow", func() bool { return lh.missing("b", 10) == 0 })
	done := make(chan struct{})
	go func() {
		fl.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("follower Close hung")
	}
}
