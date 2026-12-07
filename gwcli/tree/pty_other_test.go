//go:build !linux

/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package tree_test

import (
	"errors"
	"os"
	"testing"
)

// openPTY is only implemented for linux; tests requiring a terminal will skip elsewhere.
func openPTY(t *testing.T) (*os.File, error) {
	return nil, errors.New("pty allocation is not supported on this platform")
}
