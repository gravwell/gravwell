//go:build !windows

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
	"testing"
)

// makeUnreadable removes all permissions from p, skipping the test where that doesn't stop reads.
func makeUnreadable(t *testing.T, p string) {
	t.Helper()
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if fin, err := openDeletableFile(p); err == nil {
		fin.Close()
		t.Skip("file is still readable after chmod 000 (root or CAP_DAC_OVERRIDE)")
	}
}
