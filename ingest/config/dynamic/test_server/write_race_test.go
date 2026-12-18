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
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic/rpc"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic/server"
)

// gatedStore holds one ReplaceKinds call at a gate, so a test can stage what happens while
// an ingester's registration is still being written.
type gatedStore struct {
	*Store
	armed    atomic.Bool
	entered  chan struct{}
	release  chan struct{}
	finished chan struct{} // closed once the held write has been made
}

func newGatedStore() *gatedStore {
	return &gatedStore{Store: NewStore(), entered: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
}

func (g *gatedStore) ReplaceKinds(id uuid.UUID, class string, kinds []dynamic.RunnerDefinition) error {
	if g.armed.CompareAndSwap(true, false) {
		close(g.entered)
		<-g.release
		defer close(g.finished)
	}
	return g.Store.ReplaceKinds(id, class, kinds)
}

// drain waits for the held write to be made, so a test looks at the store only after
// everything that is going to land has.
func (g *gatedStore) drain(t *testing.T) {
	t.Helper()
	select {
	case <-g.finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the held registration never finished")
	}
}

// raceRig is an API over a gatedStore, served the way the test server serves it.
type raceRig struct {
	store *gatedStore
	api   *server.API
	url   string
}

func newRaceRig(t *testing.T) *raceRig {
	t.Helper()
	store := newGatedStore()
	api := server.NewAPI(store, nil)
	mux, err := api.Mux()
	if err != nil {
		t.Fatal(err)
	}
	rsrv, err := rpc.NewServer(rpc.ServerConfig{Token: testSecret, Handlers: mux, AuthRateWindow: -1, OnSession: api.OnSession})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(rsrv)
	t.Cleanup(ts.Close)
	return &raceRig{store: store, api: api, url: ts.URL}
}

func (r *raceRig) dial(t *testing.T, id uuid.UUID, class string) *rpc.Session {
	t.Helper()
	ctx, cf := context.WithTimeout(context.Background(), 10*time.Second)
	defer cf()
	s, err := rpc.Dial(ctx, rpc.ClientConfig{Webserver: r.url, Path: client.INGESTERS_CONTROL_URL, Token: testSecret, ID: id, Class: class, PingInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func register(s *rpc.Session, kind string) error {
	ctx, cf := context.WithTimeout(context.Background(), 10*time.Second)
	defer cf()
	return s.Call(ctx, dynamic.MethodRegisterKinds, dynamic.RegisterKindsRequest{Kinds: []dynamic.RunnerDefinition{{Kind: kind}}}, nil)
}

func (r *raceRig) kindsOf(t *testing.T, id uuid.UUID) (names []string) {
	t.Helper()
	kinds, err := r.store.IngesterKinds(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range kinds {
		names = append(names, k.Kind)
	}
	return
}

// TestForgetWaitsForARegistrationInFlight drops an ingester while its registration is
// still being written and forgets it straight away.  The forget must not land in between:
// if it does, the write finishes afterwards and the forgotten ingester is listed again,
// advertising kinds, as a pin target nobody can reach.
func TestForgetWaitsForARegistrationInFlight(t *testing.T) {
	r := newRaceRig(t)
	id := uuid.New()
	s := r.dial(t, id, `edge`)
	if err := register(s, testerKind); err != nil {
		t.Fatal(err)
	}
	conn := r.api.Connected()
	if len(conn) != 1 {
		t.Fatalf("tracking %d sessions, want 1", len(conn))
	}
	serverSide := conn[0]

	r.store.armed.Store(true)
	go register(s, testerKind) // held at the gate, the answer never matters
	select {
	case <-r.store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the registration never reached the store")
	}

	// the ingester goes away with its write still under way
	s.Close()
	select {
	case <-serverSide.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the server never saw the session end")
	}
	time.Sleep(50 * time.Millisecond) // the disconnect has every chance to be processed

	forgot := make(chan error, 1)
	go func() { forgot <- r.api.ForgetIngester(id) }()
	var ferr error
	settled := false
	select {
	case ferr = <-forgot:
		settled = true
	case <-time.After(300 * time.Millisecond):
	}
	close(r.store.release)
	if !settled {
		select {
		case ferr = <-forgot:
		case <-time.After(5 * time.Second):
			t.Fatal("ForgetIngester never returned after the write finished")
		}
	}

	r.store.drain(t)
	switch {
	case ferr == nil:
		// forgotten, so whatever was written must be gone with it
		if kinds := r.kindsOf(t, id); len(kinds) != 0 {
			t.Fatalf("the ingester was forgotten while its registration was being written, and is registered again with %v", kinds)
		}
	case errors.Is(ferr, server.ErrIngesterConnected):
		// refused while the write was in flight, which is the other safe answer
	default:
		t.Fatal(ferr)
	}
}

// TestSupersededRegistrationDoesNotOverwriteTheNewerOne has a session's registration still
// being written when a newer session for the same UUID connects and registers.  The newer
// registration is the one that has to be left standing.
func TestSupersededRegistrationDoesNotOverwriteTheNewerOne(t *testing.T) {
	r := newRaceRig(t)
	id := uuid.New()
	older := r.dial(t, id, `edge`)
	if err := register(older, `Before`); err != nil {
		t.Fatal(err)
	}

	r.store.armed.Store(true)
	go register(older, `Stale`) // held at the gate
	select {
	case <-r.store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the older registration never reached the store")
	}

	// the handshake does not wait on the registration, only the call does
	second := r.dial(t, id, `edge`)
	newer := make(chan error, 1)
	go func() { newer <- register(second, `Current`) }()
	time.Sleep(300 * time.Millisecond) // let the newer one get as far as it can
	close(r.store.release)
	select {
	case err := <-newer:
		if err != nil {
			t.Fatalf("the newer session's registration was refused: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the newer session's registration never finished")
	}

	r.store.drain(t)
	if kinds := r.kindsOf(t, id); len(kinds) != 1 || kinds[0] != `Current` {
		t.Fatalf("registered kinds %v, want only the newer session's [Current]", kinds)
	}
}
