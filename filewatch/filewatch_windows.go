//go:build windows
// +build windows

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
	"time"

	"github.com/gravwell/gravwell/v3/ingest/log"
)

// wmPlatform is the WatchManager state for New-File-Delay and Close-Inactive, the maps are only touched by the routine
type wmPlatform struct {
	newFileDelay  time.Duration
	closeInactive time.Duration
	pending       map[string]pendingFile //new files waiting out newFileDelay
	moved         map[FileId]movedFile   //pending files that were renamed
}

// pendingFile is a new file waiting out newFileDelay, its ID finds it again if it is renamed before we open it
type pendingFile struct {
	since time.Time
	id    FileId
	err   error
}

// movedFile is a pending file that was renamed: when it was created and when it moved
type movedFile struct {
	since time.Time
	at    time.Time
}

// SetNewFileDelay holds off opening newly created files until they are this old and not empty, 0 disables.
// Must be called before Start.
func (wm *WatchManager) SetNewFileDelay(d time.Duration) {
	wm.mtx.Lock()
	defer wm.mtx.Unlock()
	wm.newFileDelay = d
}

// SetCloseInactive closes followed files that have been idle this long, 0 disables.
// Must be called before Start.
func (wm *WatchManager) SetCloseInactive(d time.Duration) {
	wm.mtx.Lock()
	defer wm.mtx.Unlock()
	wm.closeInactive = d
	wm.fman.SetCloseInactive(d)
}

// houseTicker drives launchPending, PruneDeleted and CloseInactive. Pruning runs even with both options off, so a
// follower of a deleted file can't keep its name looking followed for long
func (wm *WatchManager) houseTicker() (<-chan time.Time, func()) {
	hk := time.NewTicker(time.Second)
	return hk.C, hk.Stop
}

func (wm *WatchManager) housekeeping() {
	wm.launchPending()
	wm.fman.PruneDeleted()
	wm.fman.CloseInactive()
}

func (wm *WatchManager) minuteTick() {
	wm.fman.PruneDeleted()
	wm.fman.ReopenGrown()
}

// deferNewFile parks a new file until it has waited out newFileDelay, reporting whether it did
func (wm *WatchManager) deferNewFile(name string) bool {
	if wm.newFileDelay <= 0 || !wm.fman.Wanted(name) {
		return false
	}
	if wm.pending == nil {
		wm.pending = map[string]pendingFile{}
		wm.moved = map[FileId]movedFile{}
	}
	pf := pendingFile{since: time.Now()}
	pf.id, pf.err = getFileIdFromName(name) //attribute-only, can't block anyone
	if pf.err == nil && wm.fman.KnownID(pf.id) {
		return false //a followed or closed file renamed here, not a new one
	}
	if mf, ok := wm.moved[pf.id]; ok && pf.err == nil {
		delete(wm.moved, pf.id)
		//a file written after the move may be a new one reusing the ID, restart its delay
		if fi, err := os.Stat(name); err == nil && !fi.ModTime().After(mf.at) {
			pf.since = mf.since //renamed while pending, the delay runs from creation
		}
	}
	wm.pending[name] = pf
	return true
}

func (wm *WatchManager) isPending(name string) bool {
	_, ok := wm.pending[name]
	return ok
}

func (wm *WatchManager) dropPending(name string) {
	delete(wm.pending, name)
}

// pendingRenamed remembers when a pending file was created and reads it if its new name is not wanted
func (wm *WatchManager) pendingRenamed(name string) {
	pf, ok := wm.pending[name]
	if !ok {
		return
	}
	delete(wm.pending, name)
	if pf.err == nil {
		wm.moved[pf.id] = movedFile{since: pf.since, at: time.Now()}
		wm.fman.DrainRenamedPending(name, pf.id)
	}
}

// launchPending starts followers for new files that have waited out newFileDelay and have data
func (wm *WatchManager) launchPending() {
	for id, mf := range wm.moved {
		if time.Since(mf.since) > wm.newFileDelay+time.Minute {
			delete(wm.moved, id) //renamed out of the watched set, or never created again
		}
	}
	for p, pf := range wm.pending {
		if time.Since(pf.since) < wm.newFileDelay {
			continue
		}
		//events can lag the disk: if the file moved or was deleted, its Rename or Remove event settles the entry
		fi, err := os.Stat(p)
		if err == nil && pf.err == nil {
			if id, lerr := getFileIdFromName(p); lerr != nil {
				err = lerr
			} else if id != pf.id {
				//another file took the name, which Server 2016 reports with a Write alone: settle the old one as
				//renamed, and hold the new one back unless we already follow it under another name
				wm.pendingRenamed(p)
				if !wm.fman.KnownID(id) {
					wm.pending[p] = pendingFile{since: time.Now(), id: id}
				}
				continue
			}
		}
		if err != nil {
			if time.Since(pf.since) > wm.newFileDelay+time.Minute {
				delete(wm.pending, p) //its event never came
			}
			continue
		} else if fi.Size() == 0 {
			continue
		}
		delete(wm.pending, p)
		if ok, err := wm.watchNewFile(p); err != nil {
			wm.logger.Error("failed to watch new file", log.KV("path", p), log.KVErr(err))
		} else if ok {
			wm.logger.Info("watching new file", log.KV("path", p))
		}
	}
}

// removedFile handles a Remove event. Events can lag the disk, and Server 2016 reports a rename over an existing
// file as a Remove of the old name with no Rename, so check what became of the file first
func (wm *WatchManager) removedFile(name string) (bool, error) {
	switch wm.fman.RemovalOf(name) {
	case removalStale:
		wm.fman.ForgetClosedAt(name)
		return false, nil
	case removalMoved:
		return false, wm.renameWatchedFile(name)
	}
	return wm.deleteWatchedFile(name)
}
