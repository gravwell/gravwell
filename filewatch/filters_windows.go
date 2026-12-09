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
	"sync"
	"sync/atomic"
	"time"

	"github.com/gravwell/gravwell/v3/ingest"
	"github.com/gravwell/gravwell/v3/ingest/log"
)

const (
	findIdTries    = 3
	findIdRetryGap = 5 * time.Millisecond
)

// fmPlatform is the FilterManager state for Close-Inactive and rotation tracking
type fmPlatform struct {
	closeInactive time.Duration
	closedByID    map[FileId][]*closedFile
	closedByKey   map[FileName]*closedFile
	closedByPath  map[string][]*closedFile //last path each was seen at, kept after a new file takes the name
	drains        sync.WaitGroup
}

// closedFile remembers a file that Close-Inactive closed, so a rename or a new file under its name is recognized
type closedFile struct {
	key   FileName
	id    FileId
	state *int64
	seen  string //path it was last seen at, its key in closedByPath
}

// drainJob reads what is left of a rotated file that no filter follows any more
type drainJob struct {
	cfg FollowerConfig
	was string
}

// skipUnwanted keeps us from opening files no filter wants, even just to read their ID. Caller MUST HOLD THE LOCK
func (f *FilterManager) skipUnwanted(fpath string) bool {
	return !f.wanted(fpath)
}

// ignoreMissing treats a file that vanished before we opened it as short lived, not an error
func ignoreMissing(err error) bool {
	return os.IsNotExist(err)
}

// wantIDFor makes addFollower check the opened handle is still the file we looked up
func wantIDFor(id FileId) *FileId {
	return &id
}

// KnownID reports whether a file is followed or was closed by Close-Inactive, under any name
func (f *FilterManager) KnownID(id FileId) bool {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if len(f.closedByID[id]) > 0 {
		return true
	}
	for _, flw := range f.followers {
		if flw.FileId() == id {
			return true
		}
	}
	return false
}

// Wanted reports whether any filter matches fpath
func (f *FilterManager) Wanted(fpath string) bool {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return f.wanted(fpath)
}

// wanted reports whether any filter matches fpath, caller MUST hold the lock
func (f *FilterManager) wanted(fpath string) bool {
	fname, fdir := filepath.Base(fpath), filepath.Dir(fpath)
	for _, v := range f.filters {
		if v.loc == fdir && f.matchFile(v.mtchs, fname) {
			return true
		}
	}
	return false
}

// SetCloseInactive sets how long a followed file may sit idle before we close it, 0 disables
func (f *FilterManager) SetCloseInactive(d time.Duration) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.closeInactive = d
}

// CloseInactive closes idle followers but keeps their offsets, the next write reopens them
func (f *FilterManager) CloseInactive() {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.closeInactive <= 0 {
		return
	}
	if f.closedByID == nil {
		f.closedByID = map[FileId][]*closedFile{}
		f.closedByKey = map[FileName]*closedFile{}
		f.closedByPath = map[string][]*closedFile{}
	}
	for k, flw := range f.followers {
		if flw.Deleted() || flw.IdleDuration() < f.closeInactive {
			continue //PruneDeleted handles deleted files
		}
		if st, ok := f.states[k]; ok {
			cf := &closedFile{key: k, id: flw.FileId(), state: st, seen: k.FilePath}
			f.closedByID[cf.id] = append(f.closedByID[cf.id], cf)
			f.closedByKey[k] = cf
			f.closedByPath[k.FilePath] = append(f.closedByPath[k.FilePath], cf)
		}
		delete(f.followers, k)
		if err := flw.Close(); err != nil {
			f.logger.Warn("error closing inactive file", log.KV("path", k.FilePath), log.KVErr(err))
		} else {
			f.logger.Info("closed inactive file", log.KV("path", k.FilePath), log.KV("follower", k.BaseName))
		}
	}
}

// closedFor checks a file against those Close-Inactive closed. A record with the same file ID is returned by base name
// so the caller can resume it at its saved offset, even under a new name. A different file under a closed file's
// name drops that name's state so it starts over. Caller MUST HOLD THE LOCK
func (f *FilterManager) closedFor(fpath string, id FileId) (resume map[string]*closedFile) {
	f.drainRenamedClosed(fpath) //settle records left here by a rename-over or a lost rename event
	for _, cf := range f.closedByID[id] {
		if resume == nil {
			resume = map[string]*closedFile{}
		}
		resume[cf.key.BaseName] = cf
		//truncated while closed: the follower only checks for that on its own write events
		if fi, err := os.Stat(fpath); err == nil && f.byteOffsetState(cf.key) && fi.Size() < atomic.LoadInt64(cf.state) {
			atomic.StoreInt64(cf.state, 0)
		}
	}
	for _, v := range f.filters {
		k := FileName{BaseName: v.bname, FilePath: fpath}
		if cf, ok := f.closedByKey[k]; ok && cf.id != id {
			//a new file took the name, keep the old one by ID in case it shows up renamed
			delete(f.closedByKey, k)
			if f.states[k] == cf.state {
				delete(f.states, k)
			}
		}
	}
	return
}

// resumeClosed moves a closed file's state to the name it was reopened under. Caller MUST HOLD THE LOCK
func (f *FilterManager) resumeClosed(cf *closedFile, fpath string) {
	f.forgetClosed(cf)
	f.states[FileName{BaseName: cf.key.BaseName, FilePath: fpath}] = cf.state
}

func dropClosed(lst []*closedFile, cf *closedFile) []*closedFile {
	for i := range lst {
		if lst[i] == cf {
			return append(lst[:i], lst[i+1:]...)
		}
	}
	return lst
}

func (f *FilterManager) unlinkPath(cf *closedFile) {
	if lst := dropClosed(f.closedByPath[cf.seen], cf); len(lst) == 0 {
		delete(f.closedByPath, cf.seen)
	} else {
		f.closedByPath[cf.seen] = lst
	}
}

// forgetClosed drops a closed file record. Caller MUST HOLD THE LOCK
func (f *FilterManager) forgetClosed(cf *closedFile) {
	if lst := dropClosed(f.closedByID[cf.id], cf); len(lst) == 0 {
		delete(f.closedByID, cf.id)
	} else {
		f.closedByID[cf.id] = lst
	}
	f.unlinkPath(cf)
	if f.closedByKey[cf.key] == cf {
		delete(f.closedByKey, cf.key)
	}
	if f.states[cf.key] == cf.state {
		delete(f.states, cf.key)
	}
}

// forgetClosedAt forgets closed files last seen at fpath, which was just deleted. A rescan may have already moved
// another closed file here, so a record whose file is at fpath now is kept. Caller MUST HOLD THE LOCK
func (f *FilterManager) forgetClosedAt(fpath string) {
	cur, err := getFileIdFromName(fpath)
	for _, cf := range f.closedAt(fpath) {
		if err != nil || cur != cf.id {
			f.forgetClosed(cf)
		}
	}
}

// forgetClosedIn forgets closed files in a directory that is no longer watched. Caller MUST HOLD THE LOCK
func (f *FilterManager) forgetClosedIn(dir string) {
	for p := range f.closedByPath {
		if filepath.Dir(p) == dir {
			for _, cf := range f.closedAt(p) {
				f.forgetClosed(cf)
			}
		}
	}
}

// moveClosed records that a closed file now lives at p. Caller MUST HOLD THE LOCK
func (f *FilterManager) moveClosed(cf *closedFile, p string) {
	f.unlinkPath(cf)
	cf.seen = p
	f.closedByPath[p] = append(f.closedByPath[p], cf)
}

// closedAt returns a copy of the closed file records last seen at fpath. Caller MUST HOLD THE LOCK
func (f *FilterManager) closedAt(fpath string) []*closedFile {
	return append([]*closedFile(nil), f.closedByPath[fpath]...)
}

// drainRenamedClosed queues reads of what is left of closed files renamed to a name no filter wants,
// and forgets closed files that left the directory. Caller MUST HOLD THE LOCK
func (f *FilterManager) drainRenamedClosed(fpath string) {
	var jobs []drainJob
	for _, cf := range f.closedAt(fpath) {
		if id, err := getFileIdFromName(fpath); err == nil && id == cf.id {
			continue //still under its old name
		}
		var flt *filter
		var fid int
		dir := filepath.Dir(cf.seen) //recursive configs share a base name across directories
		for i := range f.filters {
			if f.filters[i].bname == cf.key.BaseName && f.filters[i].loc == dir {
				flt, fid = &f.filters[i], i
				break
			}
		}
		var p string
		var found bool
		if flt != nil {
			p, found = findIdInDir(flt.loc, cf.id)
		}
		if found && f.wanted(p) {
			f.moveClosed(cf, p) //the create event for the new name resumes it
			continue
		}
		f.forgetClosed(cf)
		if found {
			jobs = append(jobs, newDrainJob(flt, fid, p, fpath, cf.state))
		}
	}
	f.startDrains(jobs)
}

// DrainRenamedPending reads a new file that was renamed to a name no filter wants before New-File-Delay let us open it
func (f *FilterManager) DrainRenamedPending(fpath string, id FileId) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	fname, fdir := filepath.Base(fpath), filepath.Dir(fpath)
	var jobs []drainJob
	for i := range f.filters {
		v := &f.filters[i]
		if v.loc != fdir || !f.matchFile(v.mtchs, fname) {
			continue
		}
		if p, found := findIdInDir(v.loc, id); found && !f.wanted(p) {
			jobs = append(jobs, newDrainJob(v, i, p, fpath, new(int64)))
		} //a wanted new name gets its own create event
	}
	f.startDrains(jobs)
}

func newDrainJob(flt *filter, fid int, p, was string, state *int64) drainJob {
	return drainJob{was: was, cfg: FollowerConfig{FollowerEngineConfig: flt.FollowerEngineConfig, BaseName: flt.bname,
		FilePath: p, State: state, FilterID: fid, Handler: flt.lh}}
}

// startDrains reads rotated files to their end in the background, so a slow indexer can't stall file events.
// Close waits for them. Caller MUST HOLD THE LOCK
func (f *FilterManager) startDrains(jobs []drainJob) {
	if len(jobs) == 0 {
		return
	}
	lg := f.logger
	f.drains.Add(1)
	go func() {
		defer f.drains.Done()
		for _, j := range jobs {
			readRest(lg, j)
		}
	}()
}

func (f *FilterManager) waitDrains() {
	f.drains.Wait()
}

// readRest reads a file from its state to its end with a one-shot follower
func readRest(lg ingest.IngestLogger, j drainJob) {
	p := j.cfg.FilePath
	fl, err := NewFollower(j.cfg)
	if err != nil {
		lg.Warn("failed to open rotated file", log.KV("path", p), log.KVErr(err))
		return
	}
	if _, err = fl.Sync(nil); err != nil {
		lg.Warn("failed to read rotated file", log.KV("path", p), log.KVErr(err))
	}
	fl.Close()
	lg.Info("read the rest of a rotated file", log.KV("path", p), log.KV("was", j.was))
}

// refindFileId retries a rename lookup that missed. Caller MUST HOLD THE LOCK
func (f *FilterManager) refindFileId(dir string, mtchs []string, id FileId) (string, bool) {
	p, ok := findIdInDir(dir, id)
	if !ok || !f.matchFile(mtchs, filepath.Base(p)) {
		return "", false //gone, or renamed to a name this filter doesn't want
	}
	return p, true
}

// findIdInDir looks for a file with the given ID in dir under any name. A listing taken mid-rotation can miss a
// file that is renamed again before we read its ID, so a miss lists the directory again.
func findIdInDir(dir string, id FileId) (string, bool) {
	for try := 0; try < findIdTries; try++ {
		if try > 0 {
			time.Sleep(findIdRetryGap)
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			return "", false
		}
		for _, ent := range ents {
			if !ent.Type().IsRegular() {
				continue
			}
			p := filepath.Join(dir, ent.Name())
			if lid, err := getFileIdFromName(p); err == nil && lid == id {
				return p, true
			}
		}
	}
	return "", false
}

// PruneDeleted drops followers whose file was deleted while we held it, in case its Remove event never arrives
func (f *FilterManager) PruneDeleted() {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	for k, flw := range f.followers {
		if !flw.Deleted() {
			continue
		}
		delete(f.followers, k)
		delete(f.states, k)
		flw.Close()
		f.logger.Info("stopped following deleted file", log.KV("path", k.FilePath), log.KV("follower", k.BaseName))
	}
}

// ReopenGrown restarts closed files that grew without a write event reaching us
func (f *FilterManager) ReopenGrown() {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.closeInactive <= 0 {
		return
	}
	var grown []string
	for k, st := range f.states {
		if _, ok := f.followers[k]; ok || st == nil || !f.byteOffsetState(k) {
			continue
		}
		if fi, err := os.Stat(k.FilePath); err == nil && fi.Size() > atomic.LoadInt64(st) {
			grown = append(grown, k.FilePath)
		}
	}
	for _, p := range grown {
		if _, err := f.launchFollowers(p, false); err != nil {
			f.logger.Warn("failed to reopen file", log.KV("path", p), log.KVErr(err))
		}
	}
}

// byteOffsetState reports whether the state for k is a byte offset (EVTX stores a record ID), caller MUST hold the lock
func (f *FilterManager) byteOffsetState(k FileName) bool {
	dir := filepath.Dir(k.FilePath)
	for _, v := range f.filters {
		if v.bname == k.BaseName && v.loc == dir {
			return v.Engine == LineEngine || v.Engine == RegexEngine
		}
	}
	return false
}
