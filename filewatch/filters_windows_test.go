/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"syscall"
	"testing"
)

// makeUnreadable holds p open with no sharing until the test ends, like a program that locks its file.
func makeUnreadable(t *testing.T, p string) {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.CloseHandle(h) })
	// with SeBackupPrivilege enabled (an elevated admin), backup-semantics opens ignore the lock
	if fin, err := openDeletableFile(p); err == nil {
		fin.Close()
		t.Skip("file is still readable while locked (SeBackupPrivilege enabled)")
	}
}
