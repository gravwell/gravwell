//go:build linux || darwin

/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"fmt"
	"os"
	"time"

	"github.com/gravwell/gravwell/v3/ingest/log"
)

// New-File-Delay and Close-Inactive are windows only, these keep the watch routine unchanged elsewhere

type wmPlatform struct{}

func (wm *WatchManager) houseTicker() (<-chan time.Time, func()) { return nil, func() {} }
func (wm *WatchManager) housekeeping()                           {}
func (wm *WatchManager) minuteTick()                             {}
func (wm *WatchManager) deferNewFile(string) bool                { return false }
func (wm *WatchManager) isPending(string) bool                   { return false }
func (wm *WatchManager) dropPending(string)                      {}
func (wm *WatchManager) pendingRenamed(string)                   {}
func (wm *WatchManager) eventsMissed()                           {}
func (wm *WatchManager) addDir(c WatchConfig) error              { return wm.Add(c) }
func (wm *WatchManager) queueBusy() bool                         { return false }
func (wm *WatchManager) unwatchDir(path string)                  { wm.watcher.Remove(path) }

// removedFile stops following a removed file
func (wm *WatchManager) removedFile(name string) (bool, error) { return wm.deleteWatchedFile(name) }

// logOverflow points at the inotify queue limit
func (wm *WatchManager) logOverflow(err error) {
	// grab the current value of the queue depth
	d, rerr := os.ReadFile(MAX_QUEUED_EVENTS_PATH)
	if rerr != nil {
		// ignore the error but let us know please
		d = []byte(fmt.Sprintf("could not read from %v", MAX_QUEUED_EVENTS_PATH))
	}
	wm.logger.Error("Filesystem notification error. Events are being dropped. Increase the queued events kernel parameter or decrease the number of tracked files.",
		log.KVErr(err),
		log.KV("max_queued_events", string(d)),
		log.KV("help", "https://docs.gravwell.io/ingesters/file_follow.html#kernel-parameter-tuning"))
}
