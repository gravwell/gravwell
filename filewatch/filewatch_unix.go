//go:build linux || darwin
// +build linux darwin

/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import "time"

// New-File-Delay and Close-Inactive are windows only, these keep the watch routine unchanged elsewhere

type wmPlatform struct{}

func (wm *WatchManager) houseTicker() (<-chan time.Time, func()) { return nil, func() {} }
func (wm *WatchManager) housekeeping()                           {}
func (wm *WatchManager) minuteTick()                             {}
func (wm *WatchManager) deferNewFile(string) bool                { return false }
func (wm *WatchManager) isPending(string) bool                   { return false }
func (wm *WatchManager) dropPending(string)                      {}
func (wm *WatchManager) pendingRenamed(string)                   {}

// removedFile stops following a removed file
func (wm *WatchManager) removedFile(name string) (bool, error) { return wm.deleteWatchedFile(name) }
