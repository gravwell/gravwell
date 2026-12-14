/*************************************************************************
 * Copyright 2017 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

import (
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	defaultMaxLine int = 16 * 1024 * 1024

	// maxIdleCloseTime is the amount of time that data can be sitting in the file
	// where upon a close event we will force a read, basically if you write data to the file
	// and DO NOT terminate with a newline (or whatever the delimiter of choice is) and
	// we are closing the file watcher, if more than this time has passed, we eat the remaining data
	maxIdleCloseTime = time.Second

	// maxIdleDataTime is the same as above, but with out the close event
	// so if data is sitting in the file without a delimiter and we have
	// just been sitting here for that amount of time, then we will consume it
	maxIdleDataTime = 5 * time.Second
)

var (
	ErrNotRunning = errors.New("Not running")
	tickInterval  = 5 * time.Second
)

type handler interface {
	HandleLog([]byte, time.Time, string) error
	Tag() string
}

type FileId struct {
	Major uint64
	Minor uint64
}

type FollowerEngineConfig struct {
	Engine     int
	EngineArgs string
}

type FollowerConfig struct {
	FollowerEngineConfig
	BaseName string
	FilePath string
	State    *int64
	FilterID int
	Handler  handler
	wantID   *FileId //the file must still be this one when opened, windows only
}

type follower struct {
	FileName
	filterId int // index into FilterManager.filters, guarded by its lock
	id       FileId
	fin      *os.File
	lnr      Reader
	state    *int64
	mtx      *sync.Mutex
	running  int32
	err      error
	abortCh  chan bool
	fsn      *fsnotify.Watcher //nil on windows, where the WatchManager pokes followers instead
	poke     chan struct{}
	wg       *sync.WaitGroup
	lh       handler
	// infoMtx guards lastAct and FileName. FileName writes also hold the
	// FilterManager lock, so code holding that lock may read it without infoMtx.
	infoMtx sync.Mutex
	lastAct time.Time
	deleted atomic.Bool  //the routine exited because the file went delete-pending, windows only
	phase   atomic.Int32 //reading or claimed for closing, see enterRead, windows only
}

func NewFollower(cfg FollowerConfig) (*follower, error) {
	if cfg.State == nil {
		return nil, errors.New("Invalid file state pointer")
	}
	fin, err := openDeletableFile(cfg.FilePath)
	if err != nil {
		return nil, err
	}
	id, err := getFileId(fin)
	if err != nil {
		fin.Close()
		return nil, err
	}

	start := atomic.LoadInt64(cfg.State)
	if _, err := fin.Seek(start, 0); err != nil {
		fin.Close()
		return nil, err
	}
	rdrCfg := ReaderConfig{
		Fin:        fin,
		MaxLineLen: defaultMaxLine,
		StartIndex: start,
		Engine:     cfg.Engine,
		EngineArgs: cfg.EngineArgs,
	}
	lnr, err := NewReader(rdrCfg)
	if err != nil {
		fin.Close()
		return nil, err
	}

	wtchr, err := newFollowerWatcher()
	if err != nil {
		lnr.Close()
		return nil, err
	}

	//open the file for reading and get
	return &follower{
		filterId: cfg.FilterID,
		id:       id,
		fin:      fin,
		lnr:      lnr,
		mtx:      &sync.Mutex{},
		wg:       &sync.WaitGroup{},
		fsn:      wtchr,
		poke:     make(chan struct{}, 1),
		lh:       cfg.Handler,
		state:    cfg.State,
		FileName: FileName{
			FilePath: cfg.FilePath,
			BaseName: cfg.BaseName,
		},
		lastAct: time.Now(),
	}, nil
}

func (f *follower) FilterId() int {
	return f.filterId
}

func (f *follower) FileId() FileId {
	return f.id
}

// filePath returns the followed path; the FilterManager may rename it while running.
func (f *follower) filePath() string {
	f.infoMtx.Lock()
	defer f.infoMtx.Unlock()
	return f.FilePath
}

// setFileName renames the follower; the caller must hold the FilterManager lock.
func (f *follower) setFileName(fn FileName) {
	f.infoMtx.Lock()
	f.FileName = fn
	f.infoMtx.Unlock()
}

func (f *follower) setLastAct(t time.Time) {
	f.infoMtx.Lock()
	f.lastAct = t
	f.infoMtx.Unlock()
}

// lastFileModTime is a helper that pulls back the file modification time
// this suppresses all errors and returns the zero time if anything goes wrong
func (f *follower) lastFileModTime() (r time.Time) {
	if f == nil || f.lnr == nil {
		return
	}
	var err error
	if r, err = f.lnr.LastModTime(); err != nil {
		r = time.Time{}
	}

	return
}

// fileSize just returns the current file size
func (f *follower) fileSize() (sz int64) {
	if f == nil || f.lnr == nil {
		return
	}
	var err error
	if sz, err = f.lnr.FileSize(); err != nil {
		sz = 0
	}

	return
}

// Sync is a linear operation where we consume all the data out of a file
// it is typically used during the initialization and Catchup phase of a restart.
// When existing we will check if there is floating data, if so, then we check the
// the last Mod time of the file and consume the trailing data if it is over our
// idle timeout
func (f *follower) Sync(qc chan os.Signal) (bool, error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	size := f.fileSize()
	if f.lnr == nil {
		return false, ErrNotReady
	}
	if f.abortCh != nil || f.running != 0 {
		return false, ErrAlreadyStarted
	}
	for {
		ln, ok, sawEOF, err := f.lnr.ReadEntry()
		if err != nil {
			return false, err
		} else if !ok {
			if sawEOF && time.Since(f.lastFileModTime()) > maxIdleCloseTime {
				//partial write and file hasn't been written to in a while
				//go ahead and force a write update
				if ln, err = f.lnr.ReadRemaining(); err != nil {
					return false, err
				} else if len(ln) > 0 {
					if err = f.lh.HandleLog(ln, time.Now(), f.filePath()); err == nil {
						atomic.StoreInt64(f.state, f.lnr.Index())
					}
				}
			}
			return false, err
		}
		//actually handle the line
		now := time.Now()
		if err := f.lh.HandleLog(ln, now, f.filePath()); err != nil {
			return false, err
		}
		atomic.StoreInt64(f.state, f.lnr.Index())
		f.setLastAct(now)
		// This makes sure we don't read forever, in case the writer is really fast
		// and the connection to the indexer isn't.
		if f.lnr.Index() >= size {
			break // this essentially returns false, nil
		}
		select {
		case <-qc:
			f.setLastAct(now)
			return true, nil //just asked to quit
		default:
		}
	}
	return false, nil
}

func (f *follower) Start() error {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.lnr == nil {
		return ErrNotReady
	}
	if f.abortCh != nil || f.running != 0 {
		return ErrAlreadyStarted
	}
	if f.fsn != nil {
		if err := f.fsn.Add(f.FilePath); err != nil {
			return err
		}
	}
	f.abortCh = make(chan bool, 1)
	f.running = 1
	f.wg.Add(1)
	go f.routine()
	return nil
}

func (f *follower) Stop() error {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if atomic.LoadInt32(&f.running) == 0 || f.abortCh == nil {
		return nil
	}
	f.stop()
	return nil
}

func (f *follower) stop() {
	if atomic.LoadInt32(&f.running) != 0 {
		f.abortCh <- true
		f.wg.Wait()
	}
	close(f.abortCh)
	f.abortCh = nil
	f.running = 0
}

func (f *follower) Close() error {
	f.mtx.Lock()
	defer f.mtx.Unlock()

	if f.abortCh != nil && atomic.LoadInt32(&f.running) != 0 {
		f.stop()
	}
	if err := closeWatcher(f.fsn); err != nil {
		f.err = err
	}
	if !f.readerReleased() {
		if err := f.lnr.Close(); err != nil {
			f.err = err
		}
	}
	return f.err
}

// Poke has the routine read new lines now, without waiting for its ticker
func (f *follower) Poke() {
	select {
	case f.poke <- struct{}{}:
	default:
	}
}

func (f *follower) Running() bool {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.abortCh == nil || atomic.LoadInt32(&f.running) == 0 {
		return false
	}
	return true
}

func (f *follower) IdleDuration() time.Duration {
	f.infoMtx.Lock()
	defer f.infoMtx.Unlock()
	return time.Since(f.lastAct)
}

// writeEvent should be set to true if we're calling this as a result of
// receiving an fsnotify for a write event
// If we got a writeEvent and ReadLine returns an EOF, we need to check
// and make sure the file wasn't truncated
func (f *follower) processLines(writeEvent, removing, allowPartial bool) error {
	if !f.enterRead() {
		return nil //being closed
	}
	defer f.leaveRead()
	var hit bool
	for {
		ln, ok, sawEOF, err := f.lnr.ReadEntry()
		if err != nil {
			return err
		}
		if sawEOF && writeEvent {
			// We got an EOF on the file after a write
			sz, err := f.lnr.FileSize()
			if err != nil {
				return err
			}
			if sz < atomic.LoadInt64(f.state) {
				// the file must have been truncated
				atomic.StoreInt64(f.state, 0)
				if err = f.lnr.SeekFile(0); err != nil {
					return err
				}
			}
		}
		if !ok && sawEOF {
			// e.g. no trailing newline or delimiter, but what IS there has been sitting for XYZ seconds
			// go ahead and consume it
			var force bool
			if idleTime := f.IdleDuration(); (idleTime > maxIdleDataTime && allowPartial) || removing {
				force = true
			}
			if force {
				if ln, err = f.lnr.ReadRemaining(); err != nil {
					return err
				} else if len(ln) > 0 {
					if err = f.lh.HandleLog(ln, time.Now(), f.filePath()); err == nil {
						hit = true
						atomic.StoreInt64(f.state, f.lnr.Index())
					}
				}
				return err
			}
			break
		}
		//actually handle the line
		if err := f.lh.HandleLog(ln, time.Now(), f.filePath()); err != nil {
			return err
		}
		atomic.StoreInt64(f.state, f.lnr.Index())
		hit = true
	}
	if hit {
		f.setLastAct(time.Now())
	}
	return nil
}

func (f *follower) routine() {
	defer f.wg.Done()
	defer func(r *int32) {
		atomic.CompareAndSwapInt32(r, 1, 0)
	}(&f.running)
	tckr := time.NewTicker(followerTick)
	defer tckr.Stop()

	if err := f.processLines(false, false, false); err != nil {
		f.lnr.Close()
		if !os.IsNotExist(err) {
			f.err = err
		}
		return
	}
	delC, delStop := deleteCheckTicker()
	defer delStop()
	var fsEvents <-chan fsnotify.Event
	var fsErrors <-chan error
	if f.fsn != nil {
		fsEvents, fsErrors = f.fsn.Events, f.fsn.Errors
	}
routineLoop:
	for {
		select {
		case <-delC:
			if f.releaseIfDeleted() {
				return
			}
		case err, ok := <-fsErrors:
			if !ok {
				break routineLoop
			}
			f.err = err
			break routineLoop
		case <-f.poke: //the WatchManager saw a write
			if err := f.processLines(true, false, false); err != nil {
				f.lnr.Close()
				if !os.IsNotExist(err) {
					f.err = err
				}
				return
			}
			tckr.Reset(followerTick)
		case evt, ok := <-fsEvents:
			if !ok {
				break routineLoop
			}
			if evt.Op == fsnotify.Remove {
				//if the file was removed, we read what we can and bail
				if err := f.processLines(false, true, false); err != nil {
					if !os.IsNotExist(err) {
						f.err = err
					}
				}
				//On remove we close the liner and bail out
				f.err = f.lnr.Close()
				return
			} else if evt.Op == fsnotify.Write {
				if err := f.processLines(true, false, false); err != nil {
					f.lnr.Close()
					if !os.IsNotExist(err) {
						f.err = err
					}
					return
				}
				tckr.Reset(followerTick)
			}
		case <-tckr.C:
			if f.releaseIfDeleted() {
				return
			}
			//just loop and attempt to get some lines
			//this is purely to deal with race conditions where lines come in when we are starting up
			//causing us to miss the event
			//this whole process is kind of racy, so every iteration we attempt to process lines
			if err := f.processLines(tickChecksTruncation, false, true); err != nil {
				f.lnr.Close()
				if !os.IsNotExist(err) {
					f.err = err
				}
				return
			}
		case <-f.abortCh:
			if err := f.processLines(false, true, false); err != nil {
				f.lnr.Close()
				if !os.IsNotExist(err) {
					f.err = err
				}
				return
			}
			break routineLoop
		}
	}
}
