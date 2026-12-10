//go:build !windows
// +build !windows

/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import "testing"

// keepsDeletedNames is false: a deleted name is free at once
func keepsDeletedNames(*testing.T) bool { return false }
