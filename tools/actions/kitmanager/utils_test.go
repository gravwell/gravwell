/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gravwell/gravwell/v4/client/types"
)

// TestPrintKitList checks that a kit build's unique ID, KitID, and kit version all make it into the list,
// so that builds of the same kit can be told apart.
func TestPrintKitList(t *testing.T) {
	const kitID = `io.gravwell.test`
	mk := func(id string, kitVersion int) (kbr types.KitBuildRequest) {
		kbr.ID = id
		kbr.KitID = kitID
		kbr.Name = `test`
		kbr.Version = 1 // version of the build record, should not be shown
		kbr.KitVersion = kitVersion
		return
	}
	out := captureStdout(t, func() {
		printKitList([]types.KitBuildRequest{
			mk(`faad7f80-45ac-4487-bd73-7bf7590f11d0`, 7),
			mk(`7c9048f1-95d9-465f-974a-508db4b01c6a`, 8),
		})
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected a header and 2 kit builds, got:\n%s", out)
	}
	for _, col := range []string{`Unique ID`, `KitID`, `Kit Version`} {
		if !strings.Contains(lines[0], col) {
			t.Errorf("header is missing column %q: %q", col, lines[0])
		}
	}
	for i, want := range [][]string{
		{`faad7f80-45ac-4487-bd73-7bf7590f11d0`, kitID, `test`, `7`},
		{`7c9048f1-95d9-465f-974a-508db4b01c6a`, kitID, `test`, `8`},
	} {
		if got := strings.Fields(lines[i+1]); !slices.Equal(got, want) {
			t.Errorf("bad kit build line: got %q, want %q", got, want)
		}
	}
}

// TestInitVarsKitID checks that the kit build's unique ID is only required to pull,
// and that the error says which ID is missing.
func TestInitVarsKitID(t *testing.T) {
	// make sure we are never interactive
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	setVar(t, &os.Stdin, stdin)
	setVar(t, &hostUrl, `http://localhost`)
	setVar(t, &authToken, `token`)
	setVar(t, &kitId, ``)
	setVar(t, &kitDir, t.TempDir())
	setVar(t, &kitCtl, os.Args[0]) // must be an executable file, any will do

	for _, cmd := range []string{`list`, `push`} {
		if err := initVars(cmd); err != nil {
			t.Errorf("%s should not need a kit build ID: %v", cmd, err)
		}
	}
	if err := initVars(`pull`); err == nil {
		t.Error("pull did not fail without a kit build ID")
	} else if !strings.Contains(err.Error(), `unique ID`) {
		t.Errorf("error does not say which ID is missing: %v", err)
	}
	kitId = `faad7f80-45ac-4487-bd73-7bf7590f11d0`
	if err := initVars(`pull`); err != nil {
		t.Errorf("pull failed with a kit build ID: %v", err)
	}
}

// setVar sets a global for the duration of the test
func setVar[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	t.Cleanup(func() { *p = old })
	*p = v
}

// captureStdout returns everything that f writes to stdout
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	fout, err := os.CreateTemp(t.TempDir(), `stdout`)
	if err != nil {
		t.Fatal(err)
	}
	defer fout.Close()
	old := os.Stdout
	os.Stdout = fout
	defer func() { os.Stdout = old }()
	f()
	if _, err = fout.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(fout)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
