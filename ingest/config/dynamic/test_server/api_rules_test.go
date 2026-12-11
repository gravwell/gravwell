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
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
	"uuid"

	"github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic/rpc"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic/server"
)

// TestListRunnersNeedsARegistration covers an ingester that asks for kinds it never
// registered.  The kinds in the request body can only narrow what it is handed.
func TestListRunnersNeedsARegistration(t *testing.T) {
	h := newHarness(t)
	rd := testerRunner(t, uuid.New(), `beat`, `1s`)
	if err := h.store.PutRunner(rd); err != nil {
		t.Fatal(err)
	}
	s := h.dialID(t, uuid.New())
	list := func() []dynamic.RunnerDefinition {
		t.Helper()
		ctx, cf := context.WithTimeout(context.Background(), 5*time.Second)
		defer cf()
		var set dynamic.RunnerSet
		if err := s.Call(ctx, dynamic.MethodListRunners, dynamic.RunnerQuery{Kinds: []string{testerKind}}, &set); err != nil {
			t.Fatal(err)
		}
		return set.Runners
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("an ingester that registered nothing was handed %d runners", len(got))
	}
	ctx, cf := context.WithTimeout(context.Background(), 5*time.Second)
	defer cf()
	if err := s.Call(ctx, dynamic.MethodRegisterKinds, dynamic.RegisterKindsRequest{Kinds: []dynamic.RunnerDefinition{{Kind: testerKind}}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := list(); len(got) != 1 {
		t.Errorf("after registering the kind it was handed %d runners, want 1", len(got))
	}
}

// TestListRunnersRefusesTheNilIdentity covers a session that authenticated as the nil
// UUID, which every other handler already refuses.
func TestListRunnersRefusesTheNilIdentity(t *testing.T) {
	h := newHarness(t)
	s := h.dialID(t, uuid.Nil())
	ctx, cf := context.WithTimeout(context.Background(), 5*time.Second)
	defer cf()
	var set dynamic.RunnerSet
	if err := s.Call(ctx, dynamic.MethodListRunners, dynamic.RunnerQuery{Kinds: []string{testerKind}}, &set); err == nil {
		t.Fatal("the nil identity was served")
	}
}

// TestForgetRefusesAnIngesterThatRegistered covers a session that has registered but that
// OnSession has not tracked, here because the server runs without OnSession at all.  A
// forget in that gap used to find nobody connected and delete the live registration.
func TestForgetRefusesAnIngesterThatRegistered(t *testing.T) {
	store := NewStore()
	api := server.NewAPI(store, nil)
	mux, err := api.Mux()
	if err != nil {
		t.Fatal(err)
	}
	rsrv, err := rpc.NewServer(rpc.ServerConfig{Token: testSecret, Handlers: mux, AuthRateWindow: -1})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(rsrv)
	defer ts.Close()

	id := uuid.New()
	ctx, cf := context.WithTimeout(context.Background(), 5*time.Second)
	defer cf()
	s, err := rpc.Dial(ctx, rpc.ClientConfig{Webserver: ts.URL, Path: client.INGESTERS_CONTROL_URL, Token: testSecret, ID: id, PingInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Call(ctx, dynamic.MethodRegisterKinds, dynamic.RegisterKindsRequest{Kinds: []dynamic.RunnerDefinition{{Kind: testerKind}}}, nil); err != nil {
		t.Fatal(err)
	}
	if err = api.ForgetIngester(id); !errors.Is(err, server.ErrIngesterConnected) {
		t.Fatalf("forgetting a live ingester returned %v, want %v", err, server.ErrIngesterConnected)
	}
	s.Close()
	waitFor(t, `the closed session to be untracked`, func() bool { return api.ForgetIngester(id) == nil })
}

// TestThrottleIgnoresForwardingHeadersByDefault covers the default listener, which binds to
// loopback.  It used to trust loopback as a proxy, so every client was one and could pick
// its own throttle key with X-Forwarded-For.
func TestThrottleIgnoresForwardingHeadersByDefault(t *testing.T) {
	was := authRateWindow
	authRateWindow = time.Hour
	t.Cleanup(func() { authRateWindow = was })
	h, _, err := NewServer(NewStore(), testSecret, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()

	codes := make([]int, 0, 2)
	for _, xff := range []string{`192.0.2.1`, `192.0.2.2`} {
		req, err := http.NewRequest(http.MethodGet, ts.URL+client.INGESTERS_CONTROL_URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(`X-Forwarded-For`, xff)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		codes = append(codes, resp.StatusCode)
	}
	if codes[1] != http.StatusTooManyRequests {
		t.Errorf("a second attempt from the same address with a new X-Forwarded-For got %d, want %d", codes[1], http.StatusTooManyRequests)
	}
}
