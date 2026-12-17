//go:build linux || darwin || freebsd

/*************************************************************************
 * Copyright 2017 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"os"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
)

func getFileId(f *os.File) (id FileId, err error) {
	var sc syscall.Stat_t
	if err = syscall.Fstat(int(f.Fd()), &sc); err != nil {
		return
	}
	id.Major = uint64(sc.Dev)
	id.Minor = sc.Ino
	return
}

func getFileIdFromName(name string) (id FileId, err error) {
	var sc syscall.Stat_t
	if err = syscall.Stat(name, &sc); err != nil {
		return
	}
	id.Major = uint64(sc.Dev)
	id.Minor = sc.Ino
	return
}

// releaseIfDeleted is windows only, POSIX unlinks never hold the name
func (f *follower) releaseIfDeleted() bool {
	return false
}

func (f *follower) readerReleased() bool {
	return false
}

// openDeletableFile is a wrapper which ensures that the open file
// can be deleted by other processes.  The Linux version of this
// call doesn't really do anything, as this functionality isn't
// restricted in POSIX systems
func openDeletableFile(fpath string) (*os.File, error) {
	return os.Open(fpath)
}

// createDeletableFile is a wrapper which ensures that the open file
// can be deleted by other processes.  The Linux version of this
// call doesn't really do anything, as this functionality isn't
// restricted in POSIX systems
func createDeletableFile(fpath string) (*os.File, error) {
	return os.Create(fpath)
}

// statEntry is os.Stat; Windows reads the directory instead of opening the file
func statEntry(name string) (os.FileInfo, error) {
	return os.Stat(name)
}

// deleteCheckTicker is nil: a deleted file's name is free at once, so there is nothing to hurry
func deleteCheckTicker() (<-chan time.Time, func()) { return nil, func() {} }

// enterRead and leaveRead bracket a read; nothing closes a busy follower elsewhere
func (f *follower) enterRead() bool { return true }
func (f *follower) leaveRead()      {}

// closeWatcher is Close; the inotify backend's close signal can't be lost
func closeWatcher(w *fsnotify.Watcher) error { return w.Close() }

// followerTick is how often a follower reads without an event; its own watcher reports writes
var followerTick = tickInterval

// tickChecksTruncation is false: the follower's own watcher reports the write after a truncation
const tickChecksTruncation = false

// newFollowerWatcher gives each follower its own inotify watch on its file
func newFollowerWatcher() (*fsnotify.Watcher, error) { return fsnotify.NewWatcher() }
