/*************************************************************************
 * Copyright 2017 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"encoding/gob"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gravwell/gravwell/v3/ingest"
	"github.com/gravwell/gravwell/v3/ingest/log"
)

const (
	backupSuffix     = ".backup"
	RENAME_COUNT_MAX = 128
)

// fileIdLookup is how findFileId reads file IDs; tests swap it to delete files mid-scan.
var fileIdLookup = getFileIdFromName

// newFollower is how addFollower creates followers; tests swap it to fail one filter.
var newFollower = NewFollower

type filter struct {
	FollowerEngineConfig
	bname string //name given to the config file
	loc   string //location we are watching
	mtchs []string
	lh    handler
}

func (f *filter) Equal(x filter) bool {
	if f.FollowerEngineConfig != x.FollowerEngineConfig {
		return false
	} else if f.bname != x.bname {
		return false
	} else if f.loc != x.loc {
		return false
	} else if f.lh != x.lh {
		return false
	} else if len(f.mtchs) != len(x.mtchs) {
		return false
	}
	for i := range f.mtchs {
		if f.mtchs[i] != x.mtchs[i] {
			return false
		}
	}

	return true
}

// FileName provides a unique name that allows multiple IDs pointing at the same file
type FileName struct {
	BaseName string
	FilePath string
}

type FilterManager struct {
	mtx             *sync.Mutex
	filters         []filter
	followers       map[FileName]*follower
	states          map[FileName]*int64
	stateFile       string
	stateFout       *os.File
	maxFilesWatched int
	logger          ingest.IngestLogger
	fmPlatform      //Close-Inactive and rotation tracking, windows only
}

func NewFilterManager(stateFile string) (*FilterManager, error) {
	fout, states, err := initStateFile(stateFile)
	if err != nil {
		return nil, err
	}
	if err := cleanStates(states); err != nil {
		fout.Close()
		return nil, err
	}

	return &FilterManager{
		mtx:       &sync.Mutex{},
		stateFile: stateFile,
		stateFout: fout,
		states:    states,
		followers: map[FileName]*follower{},
		logger:    ingest.NoLogger(),
	}, nil
}

func (f *FilterManager) IsWatched(fpath string) bool {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	for _, v := range f.filters {
		//check if we have an active follower
		stid := FileName{
			BaseName: v.bname,
			FilePath: fpath,
		}
		_, ok := f.followers[stid]
		if ok {
			return true
		}
	}
	return false
}

// fullyFollowed reports whether fpath matches a filter and every matching filter has a follower for it.
func (f *FilterManager) fullyFollowed(fpath string) bool {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	dir, name := filepath.Dir(fpath), filepath.Base(fpath)
	var matched bool
	for _, v := range f.filters {
		if v.loc != dir || !f.matchFile(v.mtchs, name) {
			continue
		}
		if _, ok := f.followers[FileName{BaseName: v.bname, FilePath: fpath}]; !ok {
			return false
		}
		matched = true
	}
	return matched
}

func (f *FilterManager) SetMaxFilesWatched(max int) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.maxFilesWatched = max
}

func (f *FilterManager) SetLogger(lgr ingest.IngestLogger) {
	f.mtx.Lock()
	defer f.mtx.Unlock()

	if lgr == nil {
		f.logger = ingest.NoLogger()
	} else {
		f.logger = lgr
	}
}

// expungeOldFiles stops following files until the number of
// currently watched files is 1 less than the maxFilesWatched
// value.
// The caller MUST hold the lock
func (f *FilterManager) expungeOldFiles() error {
	if f.maxFilesWatched <= 0 {
		return nil
	}
	if len(f.followers) < f.maxFilesWatched {
		return nil
	}

	for len(f.followers) >= f.maxFilesWatched {
		var oldest *follower
		for _, f := range f.followers {
			if oldest == nil || f.IdleDuration() > oldest.IdleDuration() {
				oldest = f
			}
		}

		if oldest == nil {
			return errors.New("Could not find any suitable file to stop watching to add new file.")
		}

		f.logger.Info("expunging old log file", log.KV("path", oldest.FilePath), log.KV("state", atomic.LoadInt64(oldest.state)))
		_, err := f.nolockRemoveFollower(oldest.FilePath, false)
		if err != nil {
			return err
		}
	}
	return nil
}

func (f *FilterManager) Close() (err error) {
	f.waitDrains()
	f.mtx.Lock()
	defer f.mtx.Unlock()

	//we have to actually close followers
	for _, v := range f.followers {
		if lerr := v.Close(); lerr != nil {
			err = appendErr(err, lerr)
		}
	}
	f.followers = nil

	//just shitcan filters, no need to close anything
	f.filters = nil

	if err := f.nolockDumpStates(); err != nil {
		return err
	}
	if err := f.stateFout.Close(); err != nil {
		return err
	}
	f.stateFout = nil
	return
}

// Followed returns the current number of following handles
// if a file matches multiple filters, it will be followed multiple
// times.  So this is NOT the number of files, but the number of follows
func (f *FilterManager) Followed() int {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return len(f.followers)
}

// Filters returns the current number of installed filters
func (f *FilterManager) Filters() int {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return len(f.filters)
}

// FlushStates flushes the current state of followed files to the disk
// periodically flushing states is a good idea, incase the device crashes, or the process is abruptly killed
func (f *FilterManager) FlushStates() error {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return f.nolockDumpStates()
}

// nolockDumpStates pushes the current set of states out to a file
// caller MUST HOLD THE LOCK
func (f *FilterManager) nolockDumpStates() error {
	if f.stateFout == nil {
		return nil
	}
	n, err := f.stateFout.Seek(0, 0)
	if err != nil {
		return err
	}
	if n != 0 {
		return ErrFailedSeek
	}
	if err := f.stateFout.Truncate(0); err != nil {
		return err
	}
	// followers update their offsets concurrently, so encode a snapshot
	snap := make(map[FileName]*int64, len(f.states))
	for k, v := range f.states {
		off := atomic.LoadInt64(v)
		snap[k] = &off
	}
	if err := gob.NewEncoder(f.stateFout).Encode(snap); err != nil {
		return err
	}
	return nil
}

func (f *FilterManager) AddFilter(bname, loc string, mtchs []string, lh handler, ecfg FollowerEngineConfig) error {
	f.mtx.Lock()
	defer f.mtx.Unlock()

	fltr := filter{
		FollowerEngineConfig: ecfg,
		bname:                bname,
		loc:                  filepath.Clean(loc),
		mtchs:                mtchs,
		lh:                   lh,
	}
	if slices.ContainsFunc(f.filters, fltr.Equal) {
		return nil
	}
	f.filters = append(f.filters, fltr)
	return nil
}

// RemoveDirectory drops the filters watching path, closes the followers of
// files in it, and forgets their states.
func (f *FilterManager) RemoveDirectory(path string) error {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return f.nolockRemoveDirectory(filepath.Clean(path), true)
}

func (f *FilterManager) nolockRemoveDirectory(path string, purgeState bool) (err error) {
	f.forgetClosedIn(path)
	// followers hold their filter's index, so map old indices to new ones (-1 if dropped)
	remap := make([]int, len(f.filters))
	kept := f.filters[:0]
	for i, v := range f.filters {
		if v.loc == path {
			remap[i] = -1
			continue
		}
		remap[i] = len(kept)
		kept = append(kept, v)
	}
	clear(f.filters[len(kept):])
	f.filters = kept

	for k, v := range f.followers {
		id := v.FilterId()
		inRange := id >= 0 && id < len(remap)
		if filepath.Dir(k.FilePath) != path && (!inRange || remap[id] >= 0) {
			if inRange {
				v.filterId = remap[id]
			}
			continue
		}
		delete(f.followers, k)
		if lerr := v.Close(); lerr != nil {
			err = appendErr(err, lerr)
		}
	}
	if purgeState {
		// includes states kept for expunged followers
		for k := range f.states {
			if filepath.Dir(k.FilePath) == path {
				delete(f.states, k)
			}
		}
	}
	return
}

func (f *FilterManager) RemoveFollower(fpath string) (bool, error) {
	//get file path and base name
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.forgetClosedAt(fpath)
	return f.nolockRemoveFollower(fpath, true)
}

func (f *FilterManager) nolockRemoveFollower(fpath string, purgeState bool) (removed bool, err error) {
	//check filters
	for _, v := range f.filters {
		//check if we have an active follower
		stid := FileName{
			BaseName: v.bname,
			FilePath: fpath,
		}
		fl, ok := f.followers[stid]
		if ok {
			delete(f.followers, stid)
			if purgeState {
				delete(f.states, stid)
			}
			if err = fl.Close(); err != nil {
				return
			}
			removed = true
		}
	}
	return
}

// list the base directory looking for files, pull the file ID and check if it matches the current file ID
func (f *FilterManager) findFileId(base string, mtchs []string, id FileId) (p string, ok bool) {
	ents, err := os.ReadDir(base)
	if err != nil {
		return // as with filepath.Walk, an unlistable base (e.g. a deleted subdirectory) is just not found
	}
	for _, ent := range ents {
		if !ent.Type().IsRegular() || !f.matchFile(mtchs, ent.Name()) {
			continue
		}
		fpath := filepath.Join(base, ent.Name())
		// a file can vanish or be locked between the listing and here; skip it rather than abort the lookup
		lid, lerr := fileIdLookup(fpath)
		if lerr != nil {
			continue
		}
		if lid == id {
			return fpath, true
		}
	}
	return
}

// RenameFollower is designed to rename a file that is currently being followed
// We first grab the file id that matches the given fpath
// Then we scan the base directory for ALL files and attempt to match the fileId
// if a match is found, we check if it matches the current filter, if not, we delete the follower
// if it does, we update the name and leave.  If no match is found, we delete the follower
func (f *FilterManager) RenameFollower(fpath string) error {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.drainRenamedClosed(fpath)

	//find the id for the potentially old filename
	var id FileId
	var hit bool
	for _, flw := range f.followers {
		if flw.FilePath == fpath {
			id = flw.FileId()
			hit = true
		}
	}
	if !hit {
		return nil
	}
	//check filters and their base locations to see if the file showed up anywhere else
	var found bool
	for i, v := range f.filters {
		//check if we have an active follower; build the key per filter, a
		//rename below must not change the key the next filter looks up
		stid := FileName{
			BaseName: v.bname,
			FilePath: fpath,
		}
		flw, ok := f.followers[stid]
		if !ok {
			continue
		}

		//check base directory and pattern match
		p, ok := f.renameLookup(v.loc, v.mtchs, id)
		if ok {
			found = true
			//we found it, make sure its not the same damn file name
			if p == fpath {
				continue // keep checking other followers
			}
			//different filter but we must keep tracking
			if flw.FilterId() != i {
				st, ok := f.states[stid]
				if !ok {
					flw.Close()
					delete(f.followers, stid)
					return errors.New("Failed to find old state")
				}
				delete(f.followers, stid)
				delete(f.states, stid)
				if err := flw.Close(); err != nil {
					return err
				}
				fcfg := FollowerConfig{
					BaseName:             v.bname,
					FilePath:             p,
					State:                st,
					FilterID:             i,
					Handler:              v.lh,
					FollowerEngineConfig: v.FollowerEngineConfig,
				}
				if err := f.addFollower(fcfg); err != nil {
					return err
				}
				//return nil
			} else if v.loc == filepath.Dir(p) {
				//just update the names
				delete(f.followers, stid)

				st, ok := f.states[stid]
				delete(f.states, stid)
				if !ok {
					flw.Close()
					return errors.New("failed to find state on rename")
				}
				nid := FileName{
					BaseName: v.bname,
					FilePath: p,
				}
				//the file may have been renamed over one we were already following
				replaced := f.followers[nid]
				flw.setFileName(nid)
				f.states[nid] = st
				f.followers[nid] = flw
				f.drainRenamedClosed(p) //a closed file this rename replaced
				if replaced != nil && replaced != flw {
					if err := replaced.Close(); err != nil {
						return err
					}
				}
				//return nil
			}
		}
	}
	//filename was never found, remove it
	if !found {
		if _, err := f.nolockRemoveFollower(fpath, true); err != nil {
			return err
		}
	}
	return nil
}

func (f *FilterManager) NewFollower(fpath string) (bool, error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return f.launchFollowers(fpath, true) // we are deleting the existing state if its there
}

// addFollower gets a new follower, adds it to our list, and launches its routine
// the caller MUST hold the lock
func (f *FilterManager) addFollower(fcfg FollowerConfig) error {
	stid := FileName{
		BaseName: fcfg.BaseName,
		FilePath: fcfg.FilePath,
	}
	id, err := getFileIdFromName(fcfg.FilePath)
	if err != nil {
		return err
	}
	if flw, ok := f.followers[stid]; ok {
		if flw.FileId() != id {
			//delete the old follower
			delete(f.followers, stid)
			delete(f.states, stid)
			if err := flw.Close(); err != nil {
				return err
			}
			//a different file now sits at this path; the old file's offset
			//doesn't apply, but a state carried in by a rename does
			if fcfg.State == flw.state {
				fcfg.State = new(int64)
			}
		} else {
			//already watching this file, don't re-add
			return nil
		}
	}
	// make room before opening: at the fd or inotify limit, NewFollower needs what eviction frees
	if err := f.expungeOldFiles(); err != nil {
		f.logger.Warn("failed to stop following old file", log.KVErr(err))
	}
	fl, err := newFollower(fcfg)
	if err != nil {
		return err
	}
	if fcfg.wantID != nil && fl.FileId() != *fcfg.wantID {
		//replaced between checking and opening it, the new file's own event will pick it up
		fl.Close()
		return &os.PathError{Op: "open", Path: fcfg.FilePath, Err: os.ErrNotExist}
	}
	var tag string
	if fcfg.Handler != nil {
		tag = fcfg.Handler.Tag()
	}
	var state int64
	if fcfg.State != nil {
		state = atomic.LoadInt64(fcfg.State)
	}
	f.logger.Info("following new file",
		log.KV("path", fcfg.FilePath),
		log.KV("follower", fcfg.BaseName),
		log.KV("tag", tag),
		log.KV("state", state))
	if err := fl.Start(); err != nil {
		fl.Close()
		return err
	}
	f.followers[stid] = fl
	// re-register the state; replacing an old follower above deleted it
	f.states[stid] = fcfg.State
	return nil
}

// look for seek infor for the filename, caller MUST HOLD LOCK
func (f *FilterManager) seekInfo(bname, fpath string) *int64 {
	for k, v := range f.states {
		if k.BaseName == bname && k.FilePath == fpath {
			return v
		}
	}
	return nil
}

func (f *FilterManager) addSeekInfo(bname, fpath string) *int64 {
	stid := FileName{
		BaseName: bname,
		FilePath: fpath,
	}
	si := new(int64)
	f.states[stid] = si
	return si
}

// launchFollowers starts a follower for each filter that matches fpath. A filter that fails
// doesn't stop the rest; ok reports whether any follower started, err joins the failures.
func (f *FilterManager) launchFollowers(fpath string, deleteState bool) (ok bool, err error) {
	if f.skipUnwanted(fpath) {
		return false, nil
	}
	//get ID
	id, err := getFileIdFromName(fpath)
	if err != nil {
		if ignoreMissing(err) {
			err = nil
		}
		return false, err
	}
	resume := f.closedFor(fpath, id)
	if deleteState && f.startedHere(id, fpath) {
		deleteState = false //a late Create for a file we already started here
	}

	//check if this is just a renaming
	isRename, err := f.checkRename(fpath, id)
	if err != nil {
		return false, err
	} else if isRename {
		return true, nil //just a file renaming, continue
	}

	//get base dir
	fname := filepath.Base(fpath)
	fdir := filepath.Dir(fpath)
	var si *int64
	var errs []error

	//swing through all filters and launch a follower for each one that matches
FILTER_LOOP:
	for i, v := range f.filters {
		//check base directory and pattern match
		if v.loc != fdir || !f.matchFile(v.mtchs, fname) {
			continue
		}

		// if the fpath and inode is the same, just move on, a rename event already got this
		for fid, follower := range f.followers {
			if filepath.Dir(fid.FilePath) == v.loc {
				// we have a follower inside this filter loc
				if follower.FileId() == id && follower.FileName.BaseName == v.bname && follower.FileName.FilePath == fpath {
					// this is already being tracked, just move on
					continue FILTER_LOOP
				}
			}
		}

		si = nil
		cf := resume[v.bname]
		if cf != nil {
			si = cf.state //closed by Close-Inactive, maybe renamed since
		} else if !deleteState {
			//see if we have state information for this file
			si = f.seekInfo(v.bname, fpath)
		}
		//if not add it
		if si == nil {
			si = f.addSeekInfo(v.bname, fpath)
		}
		fcfg := FollowerConfig{
			FollowerEngineConfig: v.FollowerEngineConfig,
			BaseName:             v.bname,
			FilePath:             fpath,
			State:                si,
			FilterID:             i,
			Handler:              v.lh,
			wantID:               wantIDFor(id),
		}
		if err := f.addFollower(fcfg); err != nil {
			if ignoreMissing(err) {
				f.dropUnusedState(FileName{BaseName: v.bname, FilePath: fpath}, si)
				break //the file is gone, the other filters would fail too
			}
			errs = append(errs, fmt.Errorf("filter %s: %w", v.bname, err))
			continue
		}
		if cf != nil {
			f.resumeClosed(cf, fpath)
		}
		f.noteStarted(id, fpath)
		ok = true
	}
	return ok, errors.Join(errs...)
}

// checkState looks up a watched file in the state tracker for the filter with base name bname.
// if the file is not known to the state tracker we assume it is new and return that it has work
// if it IS in the state tracker, we check if it is larger than what we logged or smaller.
// any value other than what is currently in the state tracker indicates that this file needs some work
// The caller MUST hold the lock
func (f *FilterManager) checkState(bname string, wf watchedFile) (si *int64, hasWork bool) {
	//see if we have state information for this file
	if si = f.seekInfo(bname, wf.pth); si == nil {
		//no state information, if the size is > 0, go ahead and declare that there is work to do
		if wf.size > 0 {
			hasWork = true
			si = f.addSeekInfo(bname, wf.pth)
		}
	} else if atomic.LoadInt64(si) < wf.size {
		//we have a state, check if there is new data
		hasWork = true
	}
	return
}

// swings through our current set of followers, check if the fileID matches.  If a match is
// found we return true.  This allows us to continue to follow files that are renamed.
// we are given the basename, if a rename is found, search the filters.  If no filter is
// found that matches then we close out the follower and delete the state
// if
// we update the state base name and close out the follower.  If it match
// Caller MUST HOLD THE LOCK
func (f *FilterManager) checkRename(fpath string, id FileId) (isRename bool, err error) {
	var fname string
	var fdir string
	for k, v := range f.followers {
		var removeFollower bool
		if v.FileId() == id {
			fname = filepath.Base(fpath)
			fdir = filepath.Dir(fpath)
			//check if the new name still matches the filter
			filterId := v.FilterId()
			if filterId >= len(f.filters) || filterId < 0 {
				//filter outside of range, delete the follower
				removeFollower = true
				continue // so we don't try to use this index
			}
			//check the filter glob against the new name
			if f.filters[filterId].loc == fdir && f.matchFile(f.filters[filterId].mtchs, fname) {
				if fpath != k.FilePath {
					//this is just a rename, update the fpath in the follower
					delete(f.states, k)
					delete(f.followers, k)
					k.FilePath = fpath
					//the file may have been renamed over one we were already following
					replaced := f.followers[k]
					v.setFileName(k)
					f.states[k] = v.state
					f.followers[k] = v
					f.drainRenamedClosed(fpath) //a closed file this rename replaced
					isRename = true
					if replaced != nil && replaced != v {
						if err = replaced.Close(); err != nil {
							return
						}
					}
				}
			} else {
				removeFollower = true
			}
			if removeFollower {
				//this is a move away from the current filter, so delete the follower
				//and delete the state
				if err = v.Close(); err != nil {
					return
				}
				delete(f.states, k)
				delete(f.followers, k)
			}
		}
	}
	return
}

func (f *FilterManager) matchFile(mtchs []string, fname string) (matched bool) {
	for _, m := range mtchs {
		if ok, err := filepath.Match(m, fname); err == nil && ok {
			matched = true
			break
		}
	}
	return
}

// CatchupFile will synchronously consume all outstanding data from the file.
// This function is typically used at startup so that we can linearly process outstanding
// data from files one at a time before turning on all our file followers.  It is a pre-optimization
// to deal with scenarios where the file follower has been offline for an extended period of time
// or a user is attempting import a large amount of data during a migration.
// Catchup will also check the last mod time of a file and use that as the indicator to consume the
// final bytes if there is not terminating delimiter
//
// the returned boolean indicates that the quitchan (qc) has fired, this allows us to pass up
// that the process has been asked to quit.
func (f *FilterManager) CatchupFile(wf watchedFile, qc chan os.Signal) (bool, error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.skipUnwanted(wf.pth) {
		return false, nil
	}
	//get ID
	id, err := getFileIdFromName(wf.pth)
	if err != nil {
		//if we catch a file that does not exist during Catchup, just leave, there is nothing to do here
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}

	//check if this is just a renaming
	isRename, err := f.checkRename(wf.pth, id)
	if err != nil {
		return false, err
	} else if isRename {
		return false, nil //just a file renaming do not attempt to re-add
	}

	//get base dir
	fname := filepath.Base(wf.pth)
	fdir := filepath.Dir(wf.pth)

	//swing through all filters and spin up a follower then synchronously process outstanding data
	for i, v := range f.filters {
		//check base directory and pattern match
		if v.loc != fdir || !f.matchFile(v.mtchs, fname) {
			continue
		}
		si, hasWork := f.checkState(v.bname, wf)
		if !hasWork {
			continue // no work to do
		}
		//this file needs to be caught up
		fcfg := FollowerConfig{
			FollowerEngineConfig: v.FollowerEngineConfig,
			BaseName:             v.bname,
			FilePath:             wf.pth,
			State:                si,
			FilterID:             i,
			Handler:              v.lh,
		}
		if quit, err := f.catchupFollower(fcfg, qc); err != nil || quit {
			return quit, err
		}
	}
	return false, nil

}

// catchupFollower is a linear operation to get outstanding files up to date.
func (f *FilterManager) catchupFollower(fcfg FollowerConfig, qc chan os.Signal) (bool, error) {
	f.logger.Info("performing initial catch-up preprocessing for file", log.KV("file", fcfg.FilePath))
	if fl, err := NewFollower(fcfg); err != nil {
		return false, err
	} else if quit, err := fl.Sync(qc); err != nil || quit {
		fl.Close()
		return quit, err
	} else if err = fl.Close(); err != nil {
		return false, err
	}
	f.logger.Info("file preprocessed at startup", log.KV("path", fcfg.FilePath))
	return false, nil
}

func (f *FilterManager) LoadFile(fpath string) (bool, error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return f.launchFollowers(fpath, false)
}

// LoadFileList follows the newest listed files (the list is oldest first) until there are
// Max-Files-Watched followers. A file that can't be followed is logged and skipped, and an older file takes its slot.
func (f *FilterManager) LoadFileList(lst []watchedFile) error {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	var failed, tried int
	var started []*follower // newest first
	for _, wf := range slices.Backward(lst) {

		n := f.matchCount(wf.pth)
		if n == 0 {
			continue
		}
		if f.maxFilesWatched > 0 && len(f.followers)+n > f.maxFilesWatched {
			if len(f.followers) >= f.maxFilesWatched {
				break
			}
			continue // matches more filters than there are free slots; an older file may fit
		}
		tried++
		if _, err := f.launchFollowers(wf.pth, false); err != nil {
			f.logger.Error("failed to follow file", log.KV("path", wf.pth), log.KVErr(err))
			failed++
		}
		for _, v := range f.filters {
			if fl, ok := f.followers[FileName{BaseName: v.bname, FilePath: wf.pth}]; ok {
				started = append(started, fl)
			}
		}
	}
	// eviction drops the longest idle follower, so make older files look idle longer, as if started oldest first;
	// the spread stays under maxIdleDataTime so partial lines aren't flushed early
	now, step := time.Now(), min(time.Millisecond, maxIdleDataTime/time.Duration(2*len(started)+1))
	for i, fl := range started {
		fl.setLastAct(now.Add(-time.Duration(i) * step))
	}
	if failed > 0 {
		f.logger.Warn("some files could not be followed at startup; they are retried on their next write",
			log.KV("failed", failed), log.KV("total", tried))
	}
	return nil
}

// matchCount returns how many filters match fpath, which is how many followers it gets.
func (f *FilterManager) matchCount(fpath string) (n int) {
	dir, name := filepath.Dir(fpath), filepath.Base(fpath)
	for _, v := range f.filters {
		if v.loc == dir && f.matchFile(v.mtchs, name) {
			n++
		}
	}
	return
}

func appendErr(err, nerr error) error {
	if err == nil {
		return nerr
	}
	return fmt.Errorf("%v : %v", err, nerr)
}

func ReadStateFile(p string) (states map[string]int64, err error) {
	var fi os.FileInfo
	if fi, err = os.Stat(p); err != nil {
		return
	} else if !fi.Mode().IsRegular() {
		err = ErrInvalidStateFile
		return
	}
	var fin *os.File
	if fin, err = os.Open(p); err != nil {
		return
	} else if fi, err = fin.Stat(); err != nil {
		fin.Close()
		return
	} else if fi.Size() > 0 {
		temp := map[FileName]*int64{}
		if err = gob.NewDecoder(fin).Decode(&temp); err != nil {
			err = fmt.Errorf("Failed to load existing states: %v", err)
			fin.Close()
			return
		}
		if len(temp) > 0 {
			states = make(map[string]int64, len(temp))
			for k, v := range temp {
				var offset int64
				if v != nil {
					offset = *v
				}
				states[filepath.Join(k.FilePath, k.BaseName)] = offset
			}
		}
	}
	err = fin.Close()
	return
}

func initStateFile(p string) (fout *os.File, states map[FileName]*int64, err error) {
	var fi os.FileInfo
	states = map[FileName]*int64{}
	//attempt to open state file
	fi, err = os.Stat(p)
	if err != nil {
		//ensure error is a "not found" error
		if !os.IsNotExist(err) {
			err = fmt.Errorf("state file path is invalid: %v", err)
			return
		}
		//attempt to create the file and get a handle, states will be empty
		fout, err = os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0660)
		if err != nil {
			return
		}
		return
	}
	//check that is a regular file
	if !fi.Mode().IsRegular() {
		err = ErrInvalidStateFile
		return
	}
	//is a regular file, attempt to open it RW
	fout, err = os.OpenFile(p, os.O_RDWR, 0550) //u+rw and g+rw but no nothing else
	if err != nil {
		err = fmt.Errorf("Failed to open state file RW: %v", err)
		return
	}
	//we have a valid file, attempt to load states if the file isn't empty
	fi, err = fout.Stat()
	if err != nil {
		err = fmt.Errorf("Failed to stat open file: %v", err)
		return
	}
	if fi.Size() > 0 {
		if err = gob.NewDecoder(fout).Decode(&states); err != nil {
			// hold onto the decode error in case we can't get to a backup
			serr := err
			fout.Close()

			// find a suitable backup filename
			fname := p + backupSuffix
			if _, err := os.Stat(fname); !os.IsNotExist(err) {
				// we have to start counting
				var count int
				for count < RENAME_COUNT_MAX {
					fname = fmt.Sprintf("%v%v%d", p, backupSuffix, count)
					if _, err := os.Stat(fname); os.IsNotExist(err) {
						break
					}
					count++
				}

				if count == RENAME_COUNT_MAX {
					// if we got here then we ran out of attempts
					return nil, nil, fmt.Errorf("Failed to rename old state file")
				}
			}

			if err = os.Rename(p, fname); err != nil {
				err = fmt.Errorf("Failed to load existing states: %w, %w", err, serr)
				return
			}

			// success!
			return initStateFile(p)
		}
	}
	return
}

func cleanStates(states map[FileName]*int64) error {
	for k, v := range states {
		fi, err := os.Stat(k.FilePath)
		if err != nil {
			if os.IsNotExist(err) {
				//file is gone, delete it
				delete(states, k)
			}
		} else {
			if v == nil {
				v = new(int64)
			}
			//if file shrank, we have to assume this was a truncation, so remove the state
			if fi.Size() < *v {
				*v = 0 //reset the size
			}
		}
		//all other cases are just fine, roll
	}
	return nil
}
