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
	"errors"
	"io/fs"
	"os"
	"syscall"
	"unsafe"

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
		attrib, syscall.CREATE_NEW|syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if os.IsNotExist(err) {
			err = os.ErrNotExist
		}
		return nil, &os.PathError{Op: "open", Path: fpath, Err: err}
	}

	return os.NewFile(uintptr(h), fpath), nil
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
	f.lnr.Close()
	f.deleted.Store(true)
	return true
}

// releasedOnDelete reports a reader that releaseIfDeleted already closed
func releasedOnDelete(err error) bool {
	return errors.Is(err, fs.ErrClosed)
}

// Deleted reports whether the routine stopped because the file was deleted while we held it
func (f *follower) Deleted() bool {
	return f.deleted.Load()
}
