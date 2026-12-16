//go:build linux || darwin

/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package filewatch

// Close-Inactive and rotation tracking are windows only, these keep the shared code paths unchanged elsewhere

type fmPlatform struct{}

type closedFile struct {
	state *int64
}

func (f *FilterManager) skipUnwanted(string) bool                        { return false }
func ignoreMissing(error) bool                                           { return false }
func wantIDFor(FileId) *FileId                                           { return nil }
func (f *FilterManager) closedFor(string, FileId) map[string]*closedFile { return nil }
func (f *FilterManager) resumeClosed(*closedFile, string)                {}
func (f *FilterManager) forgetClosedAt(string)                           {}
func (f *FilterManager) forgetClosedIn(string)                           {}
func (f *FilterManager) drainRenamedClosed(string)                       {}
func (f *FilterManager) dropUnusedState(FileName, *int64)                {}
func (f *FilterManager) waitDrains()                                     {}
func (f *FilterManager) startedHere(FileId, string) bool                 { return false }
func (f *FilterManager) noteStarted(FileId, string)                      {}
func (f *FilterManager) Poke(string)                                     {} //followers watch their own files

// renameLookup is the shared lookup elsewhere
func (f *FilterManager) renameLookup(dir string, mtchs []string, id FileId) (string, bool) {
	return f.findFileId(dir, mtchs, id)
}
