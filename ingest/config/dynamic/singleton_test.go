/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package dynamic

import (
	"errors"
	"strings"
	"testing"
	"uuid"
)

// TestMatchesSingletonKinds covers a runner saved before its kind became a singleton: it
// still carries Singleton false, and the query's SingletonKinds is what holds it to the
// rule.
func TestMatchesSingletonKinds(t *testing.T) {
	me := uuid.New()
	rd := RunnerDefinition{Kind: `okta`, Name: `prod`, UUID: uuid.New()}
	q := RunnerQuery{ID: me, Kinds: []string{`okta`}}
	if !q.Matches(rd) {
		t.Fatal("an unassigned runner of an ordinary kind should match")
	}
	q.SingletonKinds = []string{`okta`}
	if q.Matches(rd) {
		t.Error("an unpinned runner of a singleton kind matched because it was saved as an ordinary one")
	}
	rd.Assigned = &Assignment{UUIDs: []uuid.UUID{me}}
	if !q.Matches(rd) {
		t.Error("a runner of a singleton kind pinned to this ingester alone should match")
	}
	rd.Assigned = &Assignment{UUIDs: []uuid.UUID{me, uuid.New()}}
	if q.Matches(rd) {
		t.Error("a runner of a singleton kind pinned to two ingesters matched")
	}
}

// TestSyncRefusesASingletonNotPinnedHere is the ingester's own check: whatever the
// webserver sends, a singleton runs only where it is pinned, alone.
func TestSyncRefusesASingletonNotPinnedHere(t *testing.T) {
	dir := t.TempDir()
	dcm := newLoadManager(t, dir)
	if err := dcm.RegisterKind(`mock`, true, mockRunner{}); err != nil {
		t.Fatal(err)
	}
	for name, assigned := range map[string]*Assignment{
		`unpinned`:          nil,
		`pinned elsewhere`:  {UUIDs: []uuid.UUID{uuid.New()}},
		`pinned to two`:     {UUIDs: []uuid.UUID{dcm.guid, uuid.New()}},
		`pinned by class`:   {Classes: []string{`hosted`}},
		`pinned here alone`: {UUIDs: []uuid.UUID{dcm.guid}},
	} {
		t.Run(name, func(t *testing.T) {
			rd := syncDef(t, `beat`, uuid.New(), `tag`)
			// saved as an ordinary runner: the kind's own flag is what makes it a singleton
			rd.Assigned = assigned
			if err := dcm.Sync([]RunnerDefinition{rd}); err != nil {
				t.Fatal(err)
			}
			st, ok := dcm.statusFor(rd.UUID)
			if !ok {
				t.Fatal("no status for the runner")
			}
			wantRun := name == `pinned here alone`
			if wantRun != st.OK() {
				t.Errorf("status %q, want accepted=%v", st.Error, wantRun)
			}
			if !wantRun && !strings.Contains(st.Error, ErrSingletonNotPinned.Error()) {
				t.Errorf("the refusal does not say why: %q", st.Error)
			}
			if files := confNames(t, dir); wantRun != (len(files) == 1) {
				t.Errorf("files on disk %v, want running=%v", files, wantRun)
			}
		})
	}
}

// withLocal is a config with a member kept out of the dynamic system.
type withLocal struct {
	Ingester_UUID string
	Tag_Name      string
	Path          string `dynamic:"local"`
}

// TestValidateRefusesUndeclaredMembers covers a remote definition that sets something the
// kind's prototype does not offer: a member kept local, or a name that is not a member
// name at all.
func TestValidateRefusesUndeclaredMembers(t *testing.T) {
	var n NopManager
	if err := n.RegisterKind(`local`, false, withLocal{}); err != nil {
		t.Fatal(err)
	}
	proto := n.Kinds()[0]
	for _, v := range proto.Variables {
		if v.Name == `Path` {
			t.Fatal("a member tagged local was advertised in the prototype")
		}
	}
	for name, v := range map[string]Variable{
		`a local member`:      {Name: `Path`, Type: typeString, Value: `/etc/shadow`},
		`an injected section`: {Name: "Tag-Name=x\n[Global]\nIngest-Secret", Type: typeString, Value: `x`},
		`the ingester uuid`:   {Name: `Ingester-UUID`, Type: typeString, Value: uuid.New().String()},
	} {
		rd := RunnerDefinition{Kind: `local`, Name: `n`, UUID: uuid.New(), Variables: []Variable{v}}
		if err := n.Validate(rd); err == nil {
			t.Errorf("%s: accepted", name)
		} else if !errors.Is(err, ErrInvalidRunner) {
			t.Errorf("%s: %v does not wrap %v", name, err, ErrInvalidRunner)
		}
	}
	ok := RunnerDefinition{Kind: `local`, Name: `n`, UUID: uuid.New(),
		Variables: []Variable{{Name: `Tag-Name`, Type: typeString, Value: `x`}}}
	if err := n.Validate(ok); err != nil {
		t.Errorf("a declared member was refused: %v", err)
	}
}
