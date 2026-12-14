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
	drainIdleTries = 5 //seconds a drain waits for a writer still flushing its old handle
)

// fmPlatform is the FilterManager state for Close-Inactive and rotation tracking
type fmPlatform struct {
	closeInactive time.Duration
	closedByID    map[FileId][]*closedFile
	closedByKey   map[FileName]*closedFile
	closedByPath  map[string][]*closedFile //last path each was seen at, kept after a new file takes the name
	drains        sync.WaitGroup
	started       map[FileId]startedAt //where each file was last started, so a late Create for it resumes it
	startedPrune  time.Time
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

// dropUnusedState forgets the empty state made for a file that vanished before we could open it, so short lived
// files don't pile up in the state file. Caller MUST HOLD THE LOCK
func (f *FilterManager) dropUnusedState(k FileName, si *int64) {
	if _, ok := f.followers[k]; !ok && f.states[k] == si && atomic.LoadInt64(si) == 0 {
		delete(f.states, k)
	}
}

// removal says what a Remove event for a followed or closed path means
type removal int

const (
	removalGone  removal = iota //the file is gone, stop following it
	removalMoved                //still in the directory under another name; Server 2016 renames over a file this way
	removalStale                //the file we follow is still at this path, the event is for one that left earlier
)

// RemovalOf reads the directory, without opening any file, to tell what a Remove event for fpath means
func (f *FilterManager) RemovalOf(fpath string) removal {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	ids := map[FileId]bool{}
	for _, v := range f.filters {
		if flw, ok := f.followers[FileName{BaseName: v.bname, FilePath: fpath}]; ok && !flw.Deleted() {
			ids[flw.FileId()] = true //a follower whose file went delete pending is gone already
		}
	}
	for _, cf := range f.closedByPath[fpath] {
		ids[cf.id] = true
	}
	if len(ids) == 0 {
		return removalGone //nothing of ours was here, don't even list the directory
	}
	for try := 0; try < findIdTries; try++ {
		if try > 0 {
			time.Sleep(findIdRetryGap)
		}
		ents, partial, err := dirIds(filepath.Dir(fpath))
		if err != nil {
			return removalGone
		}
		r := removalGone
		for _, e := range ents {
			if !ids[e.id] || !e.regular {
				continue
			} else if e.name == filepath.Base(fpath) {
				return removalStale
			}
			r = removalMoved
		}
		if r != removalGone || !partial {
			return r //a listing read in pieces can miss a file moving during it, so only then list again
		}
	}
	return removalGone
}

// ForgetClosedAt forgets closed files that left fpath, keeping any still there
func (f *FilterManager) ForgetClosedAt(fpath string) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.forgetClosedAt(fpath)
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
		if flw.Deleted() || flw.IdleDuration() < f.closeInactive || flw.openElsewhere() || !flw.claimForClose() {
			continue //PruneDeleted handles deleted files; one still held by its writer or busy waits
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
	recs := f.closedAt(fpath)
	if len(recs) == 0 {
		return //don't touch a name we never followed, even to read its ID
	}
	cur, err := getFileIdFromName(fpath)
	for _, cf := range recs {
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
			p, found = f.findIdInDir(flt.loc, cf.id)
		}
		if found && flt.loc == filepath.Dir(p) && f.matchFile(flt.mtchs, filepath.Base(p)) { //this record's filter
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
		if p, found := f.findIdInDir(v.loc, id); found && !f.matchFile(v.mtchs, filepath.Base(p)) {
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
	//nothing more is coming under a followed name, so take a last partial line too, once the writer has gone quiet.
	//Server 2016 doesn't update the write time while the writer holds the file, so watch the size
	last := int64(-1)
	for try := 0; err == nil && try < drainIdleTries; try++ {
		if err = fl.processLines(false, false, false); err != nil {
			break
		}
		sz := fl.fileSize()
		if atomic.LoadInt64(fl.state) >= sz || sz == last {
			break //no partial line (the state only passes whole lines), or the file didn't grow for a whole wait
		}
		last = sz
		time.Sleep(maxIdleCloseTime)
	}
	if err == nil {
		err = fl.processLines(false, true, false)
	}
	if err != nil {
		lg.Warn("failed to read rotated file", log.KV("path", p), log.KVErr(err))
	}
	fl.Close()
	lg.Info("read the rest of a rotated file", log.KV("path", p), log.KV("was", j.was))
}

// renameLookup finds a renamed file among the names this filter matches. Caller MUST HOLD THE LOCK
func (f *FilterManager) renameLookup(dir string, mtchs []string, id FileId) (string, bool) {
	return f.lookupId(dir, mtchs, id)
}

// findIdInDir looks for a file with the given ID in dir under any name. Caller MUST HOLD THE LOCK
func (f *FilterManager) findIdInDir(dir string, id FileId) (string, bool) {
	return f.lookupId(dir, nil, id)
}

// lookupId lists dir once, and again only if that listing went stale while we read it, as it can mid-rotation
func (f *FilterManager) lookupId(dir string, mtchs []string, id FileId) (string, bool) {
	for try := 0; try < findIdTries; try++ {
		if try > 0 {
			time.Sleep(findIdRetryGap)
		}
		p, ok, stale := f.scanDir(dir, mtchs, id)
		if ok || !stale {
			return p, ok
		}
	}
	return "", false
}

// dirIds lists a directory with file IDs; tests swap it to change the directory mid-lookup
var dirIds = listDirIds

// scanDir looks for id among dir's regular files that match mtchs (all if nil), opening none of them. stale reports
// a listing that may have missed a moving file: one read in pieces, or a followed name now holding another file
func (f *FilterManager) scanDir(dir string, mtchs []string, id FileId) (p string, ok, stale bool) {
	ents, partial, err := dirIds(dir)
	if err != nil {
		return
	}
	stale = partial
	for _, e := range ents {
		if !e.regular || (mtchs != nil && !f.matchFile(mtchs, e.name)) {
			continue
		}
		fp := filepath.Join(dir, e.name)
		if e.id == id {
			return fp, true, false
		}
		stale = stale || f.followedAsOther(fp, e.id)
	}
	return
}

// followedAsOther reports whether a follower is keyed at fpath for a file other than id. Caller MUST HOLD THE LOCK
func (f *FilterManager) followedAsOther(fpath string, id FileId) bool {
	for _, v := range f.filters {
		if flw, ok := f.followers[FileName{BaseName: v.bname, FilePath: fpath}]; ok && flw.FileId() != id {
			return true
		}
	}
	return false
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

// Missed reports a wanted file the manager lost track of: no follower and no saved state under fpath (never seen),
// or, rotated, a follower there that holds another file (a rotation whose events were dropped)
func (f *FilterManager) Missed(fpath string, id FileId) (missed, rotated bool) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	dir, name := filepath.Dir(fpath), filepath.Base(fpath)
	for _, v := range f.filters {
		if v.loc != dir || !f.matchFile(v.mtchs, name) {
			continue
		}
		stid := FileName{BaseName: v.bname, FilePath: fpath}
		if flw, ok := f.followers[stid]; ok {
			if flw.FileId() != id {
				return true, true
			}
			continue
		}
		if _, ok := f.states[stid]; !ok {
			missed = true
		}
	}
	return
}

// FollowedIDs maps the file ID of each live follower to the path it is kept under
func (f *FilterManager) FollowedIDs() map[FileId]string {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	ids := make(map[FileId]string, len(f.followers))
	for k, flw := range f.followers {
		if !flw.Deleted() {
			ids[flw.FileId()] = k.FilePath
		}
	}
	return ids
}

// startedAt is where and when a follower was last started on a file
type startedAt struct {
	path string
	at   time.Time
}

// noteStarted records that a follower started on file id at fpath, forgetting files started over an hour ago.
// Caller MUST HOLD THE LOCK
func (f *FilterManager) noteStarted(id FileId, fpath string) {
	now := time.Now()
	if f.started == nil {
		f.started = map[FileId]startedAt{}
	}
	if now.Sub(f.startedPrune) > time.Minute {
		f.startedPrune = now
		for k, v := range f.started {
			if now.Sub(v.at) > time.Hour {
				delete(f.started, k)
			}
		}
	}
	f.started[id] = startedAt{path: fpath, at: now}
}

// startedHere reports a file we already started at fpath. A Create for it is late, queued behind events we fell behind
// on while an overflow rescan or a Write started it, and must not reset the offset read to. Caller MUST HOLD THE LOCK
func (f *FilterManager) startedHere(id FileId, fpath string) bool {
	s, ok := f.started[id]
	return ok && s.path == fpath
}

// Poke has the followers of fpath read now; they have no watcher of their own here
func (f *FilterManager) Poke(fpath string) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	for _, v := range f.filters {
		if flw, ok := f.followers[FileName{BaseName: v.bname, FilePath: fpath}]; ok {
			flw.Poke()
		}
	}
}
