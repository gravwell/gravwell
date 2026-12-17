/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"uuid"
)

// These tests put an endpoint that does not hold the token between the client and the
// real server.  The real server answers any hello with a valid proof, so the impostor can
// always pass the client's server check by relaying.  What has to hold is that it cannot
// then say anything in the session: not the verdict, and not a single frame.

// TestClientRefusesAnUnprovenVerdict is the impostor that borrows the real server's proof
// and then claims the verdict itself.
func TestClientRefusesAnUnprovenVerdict(t *testing.T) {
	real := newHarness(t, nil)
	called := make(chan struct{}, 1)
	impostor := httptest.NewServer(websocket.Server{
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler: websocket.Handler(func(victim *websocket.Conn) {
			defer victim.Close()
			victim.SetDeadline(time.Now().Add(10 * time.Second))
			var hello json.RawMessage
			if websocket.JSON.Receive(victim, &hello) != nil {
				return
			}
			up := rawDial(t, real.srv)
			var challenge json.RawMessage
			if websocket.JSON.Send(up, hello) != nil || websocket.JSON.Receive(up, &challenge) != nil {
				return
			}
			up.Close()
			var cr json.RawMessage
			if websocket.JSON.Send(victim, challenge) != nil || websocket.JSON.Receive(victim, &cr) != nil {
				return
			}
			websocket.JSON.Send(victim, authResult{OK: true})
			websocket.JSON.Send(victim, message{Type: msgRequest, ID: 1, Method: `applyConfig`})
		}),
	})
	defer impostor.Close()

	mux := NewMux()
	mux.Register(`applyConfig`, func(context.Context, json.RawMessage) (any, error) {
		called <- struct{}{}
		return nil, nil
	})
	ctx, cf := context.WithTimeout(context.Background(), 10*time.Second)
	defer cf()
	sess, err := Dial(ctx, ClientConfig{
		Webserver: impostor.URL, Token: testToken, ID: uuid.New(), Class: `prod`,
		Handlers: mux, PingInterval: -1,
	})
	if err == nil {
		sess.Close()
		t.Fatal("the client accepted a verdict the server never proved")
	} else if !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("expected an authentication failure, got %v", err)
	}
	select {
	case <-called:
		t.Fatal("the impostor's call ran on the client")
	case <-time.After(200 * time.Millisecond):
	}
}

// TestRelayedSessionRefusesInjectedFrames relays the whole handshake, which is as far as
// an impostor can get, and then has it speak in both directions.  Each end has to drop
// the session rather than run what it was handed.
func TestRelayedSessionRefusesInjectedFrames(t *testing.T) {
	srvMux := NewMux()
	srvCalled := make(chan struct{}, 1)
	srvMux.Register(`listRunners`, func(context.Context, json.RawMessage) (any, error) {
		srvCalled <- struct{}{}
		return nil, nil
	})
	real := newHarness(t, srvMux)
	cliCalled := make(chan struct{}, 1)
	cliMux := NewMux()
	cliMux.Register(`applyConfig`, func(context.Context, json.RawMessage) (any, error) {
		cliCalled <- struct{}{}
		return nil, nil
	})

	impostor := httptest.NewServer(websocket.Server{
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler: websocket.Handler(func(victim *websocket.Conn) {
			defer victim.Close()
			victim.SetDeadline(time.Now().Add(10 * time.Second))
			up := rawDial(t, real.srv)
			var m json.RawMessage
			for _, hop := range [][2]*websocket.Conn{{victim, up}, {up, victim}, {victim, up}, {up, victim}} {
				if websocket.JSON.Receive(hop[0], &m) != nil || websocket.JSON.Send(hop[1], m) != nil {
					return
				}
			}
			// a frame in the old, unauthenticated form, then one sealed under a key the
			// impostor could have guessed at
			websocket.JSON.Send(up, message{Type: msgRequest, ID: 1, Method: `listRunners`})
			body, _ := json.Marshal(message{Type: msgRequest, ID: 1, Method: `applyConfig`})
			websocket.Message.Send(victim, sealFrame(make([]byte, 32), 1, body))
			time.Sleep(time.Second)
		}),
	})
	defer impostor.Close()

	ctx, cf := context.WithTimeout(context.Background(), 10*time.Second)
	defer cf()
	sess, err := Dial(ctx, ClientConfig{
		Webserver: impostor.URL, Token: testToken, ID: uuid.New(), Class: `prod`,
		Handlers: cliMux, PingInterval: -1,
	})
	if err != nil {
		t.Fatalf("a relayed handshake is expected to complete, the frames are what fail: %v", err)
	}
	defer sess.Close()
	srvSess := <-real.sessions

	for name, s := range map[string]*Session{`client`: sess, `server`: srvSess} {
		select {
		case <-s.Done():
			if !errors.Is(s.Err(), ErrBadFrame) {
				t.Errorf("%s session ended with %v, expected %v", name, s.Err(), ErrBadFrame)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s session kept running after an injected frame", name)
		}
	}
	select {
	case <-cliCalled:
		t.Error("the injected applyConfig ran on the client")
	case <-srvCalled:
		t.Error("the injected listRunners ran on the server")
	default:
	}
}

// TestFrameAuthentication covers the frame checks one at a time.
func TestFrameAuthentication(t *testing.T) {
	cn, _ := newNonce()
	sn, _ := newNonce()
	id := uuid.New()
	cli := deriveKeys(testToken, cn, sn, id, `prod`, true)
	srv := deriveKeys(testToken, cn, sn, id, `prod`, false)
	body := []byte(`{"Type":1,"ID":1,"Method":"ping"}`)

	if got, err := openFrame(srv.recv, 1, sealFrame(cli.send, 1, body)); err != nil || string(got) != string(body) {
		t.Fatalf("a good frame did not open: %q %v", got, err)
	}
	other := deriveKeys(testToken, sn, cn, id, `prod`, true)
	tampered := sealFrame(cli.send, 1, body)
	tampered[len(tampered)-2] ^= 1
	for name, tc := range map[string]struct {
		key   []byte
		seq   uint64
		frame []byte
	}{
		`replayed`:          {srv.recv, 2, sealFrame(cli.send, 1, body)},
		`skipped ahead`:     {srv.recv, 1, sealFrame(cli.send, 2, body)},
		`other direction`:   {srv.recv, 1, sealFrame(srv.send, 1, body)},
		`other connection`:  {srv.recv, 1, sealFrame(other.send, 1, body)},
		`tampered body`:     {srv.recv, 1, tampered},
		`shorter than head`: {srv.recv, 1, make([]byte, frameHeaderLen-1)},
	} {
		if _, err := openFrame(tc.key, tc.seq, tc.frame); !errors.Is(err, ErrBadFrame) {
			t.Errorf("%s: expected %v, got %v", name, ErrBadFrame, err)
		}
	}
}
