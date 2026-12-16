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
	"strconv"
	"syscall"
	"testing"
)

// At Max-Files-Watched with no file descriptors left, eviction must free what the new follower needs.
func TestAddFollowerAtCapWhenFdsExhausted(t *testing.T) {
	dir := t.TempDir()
	fm, _ := newTestFilterManager(t, dir)
	fm.SetMaxFilesWatched(2)
	for _, n := range []string{`testa`, `testb`, `testc`} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x\n"), 0660); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{`testa`, `testb`} {
		if _, err := fm.LoadFile(filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}

	// lower the fd limit to what is open now, then fill any holes so the next open fails with EMFILE
	var orig syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &orig); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	maxfd := 0
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil && n > maxfd {
			maxfd = n
		}
	}
	lim := orig
	lim.Cur = uint64(maxfd + 1)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		t.Fatal(err)
	}
	var fill []*os.File
	defer func() {
		for _, f := range fill {
			f.Close()
		}
		syscall.Setrlimit(syscall.RLIMIT_NOFILE, &orig)
	}()
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			break
		}
		fill = append(fill, f)
	}

	c := filepath.Join(dir, `testc`)
	if _, err := fm.LoadFile(c); err != nil {
		t.Fatal(err)
	}
	if !fm.IsWatched(c) || fm.Followed() != 2 {
		t.Fatalf("testc not followed in place of an old file; %d followers", fm.Followed())
	}
}
