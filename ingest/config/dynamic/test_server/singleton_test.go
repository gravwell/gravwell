/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/hosted/plugins/tester"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic/rpc"
)

// dialID connects as an ingester with a chosen UUID.
func (h *harness) dialID(t *testing.T, id uuid.UUID) *rpc.Session {
	t.Helper()
	ctx, cf := context.WithTimeout(context.Background(), 10*time.Second)
	defer cf()
	s, err := rpc.Dial(ctx, rpc.ClientConfig{
		Webserver:    h.ts.URL,
		Path:         client.INGESTERS_CONTROL_URL,
		Token:        testSecret,
		ID:           id,
		Class:        `test`,
		PingInterval: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestSecondSessionForAUUIDClosesTheFirst covers two live sessions claiming one UUID, a
// cloned host or anyone holding the token.  Left open, the first keeps polling untracked:
// both receive a singleton pinned to that UUID and pushes skip one of them.
func TestSecondSessionForAUUIDClosesTheFirst(t *testing.T) {
	h := newHarness(t)
	id := uuid.New()
	first := h.dialID(t, id)
	waitFor(t, `the first session to be tracked`, func() bool { return len(h.theAPI.Connected()) == 1 })

	second := h.dialID(t, id)
	select {
	case <-first.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the first session for the UUID is still open after a second one connected")
	}
	ctx, cf := context.WithTimeout(context.Background(), 5*time.Second)
	defer cf()
	if err := second.Ping(ctx); err != nil {
		t.Fatalf("the newer session was closed instead: %v", err)
	}
	if c := h.theAPI.Connected(); len(c) != 1 || c[0] != serverSide(t, h, second) {
		t.Errorf("tracked sessions %v, want only the newer one", c)
	}
}

// serverSide finds the server's session for a client session by UUID.
func serverSide(t *testing.T, h *harness, s *rpc.Session) *rpc.Session {
	t.Helper()
	for _, cur := range h.theAPI.Connected() {
		if cur.ID() == s.ID() {
			return cur
		}
	}
	return nil
}

// newSlowManager is newManager with a poll interval long enough that anything arriving
// inside a test came from a push or a refresh, never from the timer.
func newSlowManager(t *testing.T, h *harness, id uuid.UUID) (dynamic.Manager, string) {
	t.Helper()
	storage := t.TempDir()
	m, err := dynamic.NewDynamicConfigManager(context.TODO(), dynamic.Config{
		Webserver:     []string{h.ts.URL},
		Auth_Token:    testSecret,
		Storage:       storage,
		Class:         `edge`,
		Poll_Interval: `1h`,
	}, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	if err = m.RegisterKind(testerKind, true, tester.Config{}); err != nil {
		t.Fatal(err)
	}
	if err = m.Start(); err != nil {
		t.Fatal(err)
	}
	return m, storage
}

// TestRepinnedSingletonLeavesTheOldOwner moves a singleton from one ingester to another.
// The push starts it on the new owner; the old owner has to drop it without waiting for
// its next poll, or it runs in two places for a whole poll interval.
func TestRepinnedSingletonLeavesTheOldOwner(t *testing.T) {
	h := newHarness(t)
	a, b := uuid.New(), uuid.New()
	_, aDir := newSlowManager(t, h, a)
	_, bDir := newSlowManager(t, h, b)
	waitFor(t, `both registrations to reach the server`, func() bool {
		ka, _ := h.store.IngesterKinds(a)
		kb, _ := h.store.IngesterKinds(b)
		return len(ka) == 1 && len(kb) == 1
	})

	rd := testerRunner(t, uuid.New(), `beat`, `1s`)
	rd.Singleton = true
	rd.Assigned = &dynamic.Assignment{UUIDs: []uuid.UUID{a}}
	if err := h.store.PutRunner(rd); err != nil {
		t.Fatal(err)
	}
	h.theAPI.Push(rd)
	waitFor(t, `the singleton to start on its first owner`, func() bool { return len(confFiles(t, aDir)) == 1 })
	if files := confFiles(t, bDir); len(files) != 0 {
		t.Fatalf("the singleton also landed on the ingester it is not pinned to: %v", files)
	}

	rd.Assigned = &dynamic.Assignment{UUIDs: []uuid.UUID{b}}
	if err := h.store.PutRunner(rd); err != nil {
		t.Fatal(err)
	}
	h.theAPI.Push(rd)
	waitFor(t, `the singleton to start on its new owner`, func() bool { return len(confFiles(t, bDir)) == 1 })
	waitFor(t, `the old owner to drop it`, func() bool { return len(confFiles(t, aDir)) == 0 })
}
