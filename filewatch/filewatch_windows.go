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
	"path/filepath"
	"time"

	"github.com/gravwell/gravwell/v3/ingest/log"
)

// wmPlatform is the WatchManager state for New-File-Delay and Close-Inactive, the maps are only touched by the routine
type wmPlatform struct {
	newFileDelay  time.Duration
	closeInactive time.Duration
	pending       map[string]pendingFile //new files waiting out newFileDelay
	moved         map[FileId]movedFile   //pending files that were renamed
	rescan        bool                   //the directory watcher lost events, look for files it didn't report
	rescanFrom    time.Time              //files changed before this were seen by the routine or the last rescan
	rescanFails   int                    //failed listings, the rescan is retried a few times
	rescanLast    time.Time              //rescans are spaced out, an overflow storm would otherwise rescan nonstop
	dirsLater     []WatchConfig          //new subdirectories to add once the event queue drains, see addDir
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
	wm.rescanFrom = time.Now().Add(-rescanSlack) //the routine starts: files older than this were loaded by Start
	hk := time.NewTicker(time.Second)
	return hk.C, hk.Stop
}

func (wm *WatchManager) housekeeping() {
	wm.addDirsLater()
	wm.launchPending()
	wm.fman.PruneDeleted()
	wm.rescanMissed() //after PruneDeleted, so a dead follower doesn't keep its path looking followed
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

// eventsMissed marks a directory watcher error: an overflow or a failed read drops events, which may include the
// only Create, Rename or Remove a file gets
func (wm *WatchManager) eventsMissed() {
	wm.rescan = true
}

// logOverflow reports a directory watcher overflow; the rescan recovers what it dropped
func (wm *WatchManager) logOverflow(err error) {
	wm.logger.Warn("directory change notifications overflowed, rescanning watched directories", log.KVErr(err))
}

const (
	rescanTries = 5               //retries of a rescan whose directory listing fails
	rescanEvery = 5 * time.Second //at most one rescan this often; rescanFrom keeps them gapless
)

// rescanMissed lists the watched directories after the directory watcher lost events. It re-keys followed files
// renamed meanwhile, starts wanted files changed since the last rescan that we have never seen or whose follower
// holds another file, and adds new subdirectories of recursive watches. The listing opens no files.
func (wm *WatchManager) rescanMissed() {
	if !wm.rescan || time.Since(wm.rescanLast) < rescanEvery {
		return
	}
	start := time.Now()
	wm.rescanLast = start
	wm.mtx.Lock()
	dirs := make(map[string][]WatchConfig, len(wm.watched))
	for d, cfgs := range wm.watched {
		dirs[d] = append([]WatchConfig(nil), cfgs...)
	}
	wm.mtx.Unlock()
	var failed, deferred bool
	ids := wm.fman.FollowedIDs()
	for d, cfgs := range dirs {
		ents, _, err := listDirIds(d)
		if err != nil {
			if !os.IsNotExist(err) {
				failed = true
				wm.logger.Error("failed to list directory after missed events", log.KV("path", d), log.KVErr(err))
			}
			continue
		}
		for _, e := range ents {
			p := filepath.Join(d, e.name)
			if !e.regular {
				deferred = !wm.rescanSubdir(p, cfgs) || deferred
				continue
			}
			if old, ok := ids[e.id]; ok && old != p && wm.fman.Wanted(p) {
				if err := wm.renameWatchedFile(old); err != nil {
					wm.logger.Error("failed to track file renamed during missed events", log.KV("path", p), log.KVErr(err))
				}
			}
		}
		for _, e := range ents {
			p := filepath.Join(d, e.name)
			if !e.regular || wm.isPending(p) || !wm.fman.Wanted(p) {
				continue
			}
			missed, rotated := wm.fman.Missed(p, e.id)
			if !missed || (!rotated && e.changed.Before(wm.rescanFrom)) {
				continue //tracked, or older than the routine or the last rescan, so Start or the routine saw it
			}
			if wm.deferNewFile(p) {
				continue
			}
			if ok, err := wm.watchNewFile(p); err != nil {
				wm.logger.Error("failed to watch file missed in an overflow", log.KV("path", p), log.KVErr(err))
			} else if ok {
				wm.logger.Info("watching file missed in an overflow", log.KV("path", p))
			}
		}
	}
	if deferred || (failed && wm.rescanFails < rescanTries) {
		if failed {
			wm.rescanFails++
		}
		return //keep rescan and rescanFrom, try again later
	}
	wm.rescan, wm.rescanFails = false, 0
	wm.rescanFrom = start.Add(-rescanSlack)
}

// rescanSubdir adds a subdirectory of a recursive watch whose Create was lost. Adding a watch waits on the watcher's
// reader, which waits on this routine once the event queue is full, so it is put off while the queue is busy
func (wm *WatchManager) rescanSubdir(p string, cfgs []WatchConfig) (done bool) {
	wm.mtx.Lock()
	_, watched := wm.watched[p]
	wm.mtx.Unlock()
	if watched {
		return true
	}
	var recursive bool
	for _, c := range cfgs {
		recursive = recursive || c.Recursive
	}
	if !recursive {
		return true
	} else if wm.queueBusy() {
		return false
	}
	for _, c := range cfgs {
		if !c.Recursive {
			continue
		}
		c.BaseDir = p
		if err := wm.Add(c); err != nil {
			wm.logger.Error("failed to add watcher for new directory", log.KV("path", p), log.KVErr(err))
		} else {
			wm.logger.Info("adding watcher for subdirectory missed in an overflow", log.KV("path", p))
		}
	}
	return true
}

// rescanSlack overlaps rescans so a file changed while one runs is caught by the next
const rescanSlack = 5 * time.Second

// queueBusy reports an event queue over half full. Adding a watch waits on the watcher's reader, which blocks once the
// queue is full until this routine drains it, so the routine must not add watches then
func (wm *WatchManager) queueBusy() bool {
	return len(wm.watcher.Events) > cap(wm.watcher.Events)/2
}

// addDir adds a new subdirectory of a recursive watch, or keeps it for housekeeping while the event queue is busy;
// adding it later loads the files already in it
func (wm *WatchManager) addDir(c WatchConfig) error {
	if wm.queueBusy() {
		wm.dirsLater = append(wm.dirsLater, c)
		return nil
	}
	return wm.Add(c)
}

// unwatchDir does nothing: the routine unwatches a directory once it is gone, when fsnotify can't find its watch
// anyway, and that round trip through the reader hangs while the event queue is full. The reader drops a deleted
// directory's watch itself
func (wm *WatchManager) unwatchDir(string) {}

// addDirsLater adds the subdirectories addDir put off, once the event queue has drained
func (wm *WatchManager) addDirsLater() {
	for len(wm.dirsLater) > 0 && !wm.queueBusy() {
		c := wm.dirsLater[0]
		wm.dirsLater = wm.dirsLater[1:]
		if err := wm.Add(c); err != nil {
			wm.logger.Error("failed to add watcher for new directory", log.KV("path", c.BaseDir), log.KVErr(err))
		}
	}
}
