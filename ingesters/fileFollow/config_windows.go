//go:build windows
// +build windows

/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"errors"
	"fmt"
	"time"
)

const minCloseInactive = 10 * time.Second //anything shorter can cut off lines still being written

type platformGlobal struct {
	Close_Inactive string //close followed files idle this long, reopen on the next write
	New_File_Delay string //wait this long before opening a newly created file

	closeInactive time.Duration
	newFileDelay  time.Duration
}

func (g *platformGlobal) verifyPlatform() (err error) {
	if g.Close_Inactive != `` {
		if g.closeInactive, err = time.ParseDuration(g.Close_Inactive); err != nil {
			return fmt.Errorf("invalid Close-Inactive %q: %w", g.Close_Inactive, err)
		} else if g.closeInactive != 0 && g.closeInactive < minCloseInactive {
			return fmt.Errorf("Close-Inactive must be 0 or at least %v", minCloseInactive)
		}
	}
	if g.New_File_Delay != `` {
		if g.newFileDelay, err = time.ParseDuration(g.New_File_Delay); err != nil {
			return fmt.Errorf("invalid New-File-Delay %q: %w", g.New_File_Delay, err)
		} else if g.newFileDelay < 0 {
			return errors.New("New-File-Delay cannot be negative")
		}
	}
	return nil
}
