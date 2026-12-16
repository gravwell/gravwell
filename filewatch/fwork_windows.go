//go:build windows
// +build windows

/*************************************************************************
 * Copyright 2017 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/windows"
)

const fileReadAttributes = 0x80 //FILE_READ_ATTRIBUTES, not exported by syscall

func getFileId(f *os.File) (id FileId, err error) {
	var bhfi syscall.ByHandleFileInformation
	h := syscall.Handle(f.Fd())
	if err = syscall.GetFileInformationByHandle(h, &bhfi); err != nil {
		return
	}
	id.Major = uint64(bhfi.VolumeSerialNumber)
	id.Minor = uint64(bhfi.FileIndexHigh) << 32
	id.Minor |= uint64(bhfi.FileIndexLow)
	return
}

// fileStandardInfo mirrors FILE_STANDARD_INFO
type fileStandardInfo struct {
	AllocationSize int64
	EndOfFile      int64
	NumberOfLinks  uint32
	DeletePending  bool
	Directory      bool
}

// isDeletePending reports whether f was deleted while we hold it, the name stays reserved until we close it
func isDeletePending(f *os.File) bool {
	if f == nil {
		return false
	}
	var fsi fileStandardInfo
	err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileStandardInfo,
		(*byte)(unsafe.Pointer(&fsi)), uint32(unsafe.Sizeof(fsi)))
	return err == nil && fsi.DeletePending
}

// getFileIdFromName is a windows version of stat that returns something roughly equal to a device and inode.
// there is voodoo, we all hate it... yet here we are...
func getFileIdFromName(name string) (id FileId, err error) {
	p, lerr := syscall.UTF16PtrFromString(name)
	if lerr != nil {
		err = lerr
		return
	}

	//attribute-only access skips share-mode checks, so we never block or get blocked by another process's open
	shared := uint32(syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE)
	h, lerr := syscall.CreateFile(p, fileReadAttributes, shared, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if lerr != nil {
		err = &os.PathError{Op: "open", Path: name, Err: lerr} //keeps os.IsNotExist working
		return
	}
	defer syscall.CloseHandle(h)
	var bhfi syscall.ByHandleFileInformation
	if err = syscall.GetFileInformationByHandle(h, &bhfi); err != nil {
		if os.IsNotExist(err) {
			err = os.ErrNotExist
		}
		err = &os.PathError{Op: "open", Path: name, Err: err}
		return
	}
	id.Major = uint64(bhfi.VolumeSerialNumber)
	id.Minor = uint64(bhfi.FileIndexHigh) << 32
	id.Minor |= uint64(bhfi.FileIndexLow)
	return
}

// openDeletableFile is a wrapper which ensures that the open file
// can be deleted by other processes.  The windows version of this
// call passes in some additiona SHARE flags that the golang stdlib
// does not provide.  Which is why this wrapper even exists
func openDeletableFile(fpath string) (*os.File, error) {
	if len(fpath) == 0 {
		return nil, errors.New("Empty file path, file not found")
	}

	p, err := syscall.UTF16PtrFromString(fpath)
	if err != nil {
		return nil, err
	}

	shared := uint32(syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE)
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, shared, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_ATTRIBUTE_READONLY, 0)
	if err != nil {
		if os.IsNotExist(err) {
			err = os.ErrNotExist
		}
		return nil, &os.PathError{Op: "open", Path: fpath, Err: err}
	}

	return os.NewFile(uintptr(h), fpath), nil
}

// createDeletableFile is a wrapper which ensures that the open file
// can be deleted by other processes.  The windows version of this
// call passes in some additiona SHARE flags that the golang stdlib
// does not provide.  Which is why this wrapper even exists
func createDeletableFile(fpath string) (*os.File, error) {
	var attrib *syscall.SecurityAttributes
	if len(fpath) == 0 {
		return nil, errors.New("Empty file path, file not found")
	}

	p, err := syscall.UTF16PtrFromString(fpath)
	if err != nil {
		return nil, err
	}

	shared := uint32(syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE)
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, shared,
		attrib, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0) //CREATE_NEW|OPEN_ALWAYS was TRUNCATE_EXISTING
	if err != nil {
		if os.IsNotExist(err) {
			err = os.ErrNotExist
		}
		return nil, &os.PathError{Op: "open", Path: fpath, Err: err}
	}

	return os.NewFile(uintptr(h), fpath), nil
}

// deleteCheckInterval is how often a follower checks its file for a pending delete. On Server 2019 and older the
// deleted name stays reserved until we close the file, and no event says so
const deleteCheckInterval = 250 * time.Millisecond

func deleteCheckTicker() (<-chan time.Time, func()) {
	t := time.NewTicker(deleteCheckInterval)
	return t.C, t.Stop
}

const (
	phaseIdle int32 = iota
	phaseReading
	phaseClosing
)

// enterRead marks the follower busy, or reports that Close-Inactive has claimed it
func (f *follower) enterRead() bool {
	return f.phase.CompareAndSwap(phaseIdle, phaseReading)
}

func (f *follower) leaveRead() {
	f.phase.CompareAndSwap(phaseReading, phaseIdle)
}

// claimForClose stops the follower starting another read, unless it is in one: a read blocked on a slow indexer
// looks idle, and closing it would wait on that read while holding the manager lock
func (f *follower) claimForClose() bool {
	return f.phase.CompareAndSwap(phaseIdle, phaseClosing)
}

const fileProcessIdsUsingFileInformation = 47 //FILE_INFORMATION_CLASS, not in x/sys

// openElsewhere reports whether another process has the file open, asked through our own handle. Close-Inactive
// leaves such files alone: a writer holding a file open may append without any change event reaching us
func (f *follower) openElsewhere() bool {
	if f.fin == nil {
		return false
	}
	var buf [8 + 8*32]byte //FILE_PROCESS_IDS_USING_FILE_INFORMATION: a count, then pointer-sized IDs
	var iosb windows.IO_STATUS_BLOCK
	if err := windows.NtQueryInformationFile(windows.Handle(f.fin.Fd()), &iosb, &buf[0], uint32(len(buf)),
		fileProcessIdsUsingFileInformation); err != nil {
		return err == windows.STATUS_INFO_LENGTH_MISMATCH //more holders than fit is still someone else
	}
	self := uint64(os.Getpid())
	n := binary.LittleEndian.Uint32(buf[0:])
	for i := uint32(0); i < n && 8+8*(i+1) <= uint32(len(buf)); i++ {
		if binary.LittleEndian.Uint64(buf[8+8*i:]) != self {
			return true
		}
	}
	return false
}

// releaseIfDeleted closes our handle once the file goes delete-pending, after reading what is left,
// so its name is freed for whoever wants to re-create it. Reports whether the routine should exit
func (f *follower) releaseIfDeleted() bool {
	if !isDeletePending(f.fin) {
		return false
	}
	if err := f.processLines(false, true, false); err != nil && !os.IsNotExist(err) {
		f.err = err
	}
	f.deleted.Store(true)
	f.lnr.Close()
	return true
}

// readerReleased reports that releaseIfDeleted closed the reader; an EVTX reader can't be closed twice
func (f *follower) readerReleased() bool {
	return f.deleted.Load()
}

// Deleted reports whether the routine stopped because the file was deleted while we held it
func (f *follower) Deleted() bool {
	return f.deleted.Load()
}

// findInfo is a FileInfo built from a directory listing entry
type findInfo struct {
	name string
	fd   windows.Win32finddata
}

func (fi *findInfo) Name() string { return fi.name }
func (fi *findInfo) Size() int64  { return int64(fi.fd.FileSizeHigh)<<32 | int64(fi.fd.FileSizeLow) }
func (fi *findInfo) Mode() (m os.FileMode) {
	if fi.fd.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		m |= os.ModeDir
	}
	if fi.fd.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		m |= os.ModeSymlink
	}
	return
}
func (fi *findInfo) ModTime() time.Time { return time.Unix(0, fi.fd.LastWriteTime.Nanoseconds()) }
func (fi *findInfo) IsDir() bool        { return fi.Mode().IsDir() }
func (fi *findInfo) Sys() any           { return &fi.fd }

// statEntry stats name from its directory listing, for files we may not want. os.Stat opens the file, and on older
// Windows a file deleted while anyone has it open keeps its name reserved, so the deleting program can't re-create
// it. The listing's size and time lag while a writer holds the file, so use os.Stat for those on files we follow
func statEntry(name string) (os.FileInfo, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	fi := &findInfo{name: filepath.Base(name)}
	h, err := windows.FindFirstFile(p, &fi.fd)
	if err != nil {
		return nil, &os.PathError{Op: "FindFirstFile", Path: name, Err: err}
	}
	windows.FindClose(h)
	return fi, nil
}

// dirEntryId is one entry of a directory listing with its file ID
type dirEntryId struct {
	name    string
	id      FileId
	regular bool
	changed time.Time //latest of creation, write and change time; a move or rename updates only change time
}

// FILE_ID_BOTH_DIR_INFO field offsets
const (
	fidbNextOffset  = 0
	fidbCreation    = 8
	fidbLastWrite   = 24
	fidbChange      = 32
	fidbAttributes  = 56
	fidbNameLength  = 60
	fidbFileId      = 96
	fidbName        = 104
	dirListBufBytes = 64 << 10
)

// listDirIds lists dir with each entry's file ID, read from the directory itself so no file is opened.
// partial reports a listing that took more than one read, which a concurrent rename can skew
func listDirIds(dir string) (ents []dirEntryId, partial bool, err error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, false, err
	}
	shared := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY, shared, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, false, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer windows.CloseHandle(h)
	var bhfi windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(h, &bhfi); err != nil {
		return nil, false, err
	}
	vol := uint64(bhfi.VolumeSerialNumber)
	buf := make([]byte, dirListBufBytes)
	class := uint32(windows.FileIdBothDirectoryRestartInfo)
	for reads := 0; ; reads++ {
		if err = windows.GetFileInformationByHandleEx(h, class, &buf[0], uint32(len(buf))); err != nil {
			if err == windows.ERROR_NO_MORE_FILES {
				return ents, reads > 1, nil
			}
			return nil, false, err
		}
		class = windows.FileIdBothDirectoryInfo
		for off := 0; ; {
			e := buf[off:]
			attrs := binary.LittleEndian.Uint32(e[fidbAttributes:])
			nlen := int(binary.LittleEndian.Uint32(e[fidbNameLength:]))
			name := windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&e[fidbName])), nlen/2))
			if name != "." && name != ".." {
				ent := dirEntryId{
					name:    name,
					id:      FileId{Major: vol, Minor: binary.LittleEndian.Uint64(e[fidbFileId:])},
					regular: attrs&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) == 0,
					changed: latestFiletime(e[fidbCreation:], e[fidbLastWrite:], e[fidbChange:]),
				}
				if ent.regular && (ent.id.Minor == 0 || ent.id.Minor == ^uint64(0)) {
					//FAT has no IDs in listings, and ReFS gives -1 when its 128 bit ID doesn't fit: ask the file
					if id, lerr := getFileIdFromName(filepath.Join(dir, name)); lerr == nil {
						ent.id = id
					}
				}
				ents = append(ents, ent)
			}
			next := int(binary.LittleEndian.Uint32(e[fidbNextOffset:]))
			if next == 0 {
				break
			}
			off += next
		}
	}
}

// latestFiletime returns the latest of several little endian FILETIMEs
func latestFiletime(fts ...[]byte) (t time.Time) {
	for _, b := range fts {
		ft := windows.Filetime{LowDateTime: binary.LittleEndian.Uint32(b), HighDateTime: binary.LittleEndian.Uint32(b[4:])}
		if v := time.Unix(0, ft.Nanoseconds()); v.After(t) {
			t = v
		}
	}
	return
}

// watcherCloseWait bounds closeWatcher, so a stuck fsnotify reader can't hang shutdown or the watch routine
const watcherCloseWait = 2 * time.Second

var errWatcherCloseTimeout = errors.New("timed out closing a file system watcher")

// closeBarrier never exists; adding it is a round trip through the watcher's reader and changes nothing
var closeBarrier = filepath.Join(os.TempDir(), "gravwell-filewatch-close-barrier")

// closeWatcher closes w even when nobody reads its channels. fsnotify's Windows reader drops Close's signal if it is
// sending an error at the time, then never returns, so drain both channels and let the reader clear its backlog first
func closeWatcher(w *fsnotify.Watcher) error {
	if w == nil {
		return nil
	}
	go func() {
		for range w.Events {
		}
	}()
	go func() {
		for range w.Errors {
		}
	}()
	done := make(chan error, 1)
	go func() {
		w.Add(closeBarrier)
		done <- w.Close()
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(watcherCloseWait):
		return errWatcherCloseTimeout
	}
}

// followerTick is how often a follower reads without a poke: it has no watcher, and a write's notification can
// be late or dropped in an overflow
const followerTick = 500 * time.Millisecond

// tickChecksTruncation has the tick check for truncation too; a poke is the only other check, and an overflow drops it
const tickChecksTruncation = true

// newFollowerWatcher is nil: a watcher here covers the whole directory, so each follower's would process every change
// in a busy folder, overflow, and could hang closing. The WatchManager's watcher pokes followers on writes instead
func newFollowerWatcher() (*fsnotify.Watcher, error) { return nil, nil }
