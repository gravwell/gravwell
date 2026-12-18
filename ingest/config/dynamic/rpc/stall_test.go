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
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"golang.org/x/net/websocket"
)

// TestStalledPeerReleasesCallersAndEnds covers a peer that stops reading.  Its socket
// buffers fill, one write blocks in the codec, and everything else queues behind it: a
// caller has to be able to give up with its context, and the session has to end once a
// write has been stuck for the write timeout rather than holding everyone forever.
func TestStalledPeerReleasesCallersAndEnds(t *testing.T) {
	h := newHarness(t, nil)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	cliMux := NewMux()
	cliMux.Register(`block`, func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	})
	// one handler slot: the first call occupies it and the second parks the client's
	// read loop, which is a peer that has stopped reading
	cli, err := h.dial(t, ClientConfig{ID: uuid.New(), Handlers: cliMux, MaxInflight: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	srv := <-h.sessions
	srv.writeTimeout = 500 * time.Millisecond

	big := strings.Repeat(`x`, 1<<20)
	for range 16 {
		go srv.Call(context.Background(), `block`, big, nil)
	}
	time.Sleep(200 * time.Millisecond) // let the buffers fill and a write block

	ctx, cf := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cf()
	start := time.Now()
	if err := srv.Call(ctx, `block`, nil, nil); err == nil {
		t.Fatal("a call to a peer that is not reading succeeded")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a caller with a 300ms context was held for %v", d)
	}
	select {
	case <-srv.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session is still open long after a write stalled past the write timeout")
	}
}

// TestDialGivesUpOnASilentEndpoint is an endpoint that accepts the connection and never
// answers the upgrade.  The dial has to give up with its context.
func TestDialGivesUpOnASilentEndpoint(t *testing.T) {
	ln, err := net.Listen(`tcp`, `127.0.0.1:0`)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // hold it open, say nothing
		}
	}()
	ctx, cf := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cf()
	start := time.Now()
	_, err = Dial(ctx, ClientConfig{Webserver: `http://` + ln.Addr().String(), Token: testToken, ID: uuid.New(), PingInterval: -1})
	if err == nil {
		t.Fatal("dialed a silent endpoint")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the dial ignored its 500ms context and took %v", d)
	}
}

// TestServerRefusesAnOversizedHello covers the hello, which the server reads before the
// peer has proven anything.  It is a few hundred bytes, so the server reads no more than
// the handshake limit of one rather than buffering a configuration sized message.
func TestServerRefusesAnOversizedHello(t *testing.T) {
	h := newHarness(t, nil)
	conn := rawDial(t, h.srv)
	cnonce, _ := newNonce()
	hello := clientHello{Version: ProtocolVersion, Nonce: cnonce, ID: uuid.New(), Class: strings.Repeat(`x`, handshakeMaxPayload)}
	if err := websocket.JSON.Send(conn, hello); err != nil {
		return // the server may already have hung up
	}
	var sc serverChallenge
	if err := websocket.JSON.Receive(conn, &sc); err == nil && len(sc.Proof) > 0 {
		t.Fatal("the server answered an oversized hello with a proof")
	}
}

// TestServerRefusesAnUpgradeItCannotTakeOver covers an HTTP/2 request, or one through
// middleware that wraps the response writer, either of which cannot hand the connection
// over.  It gets an error status rather than a panic inside the websocket library.
func TestServerRefusesAnUpgradeItCannotTakeOver(t *testing.T) {
	s, err := NewServer(ServerConfig{Token: testToken, AuthRateWindow: -1})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, DefaultPath, nil)
	r.Header.Set(`Upgrade`, `websocket`)
	r.Header.Set(`Connection`, `Upgrade`)
	w := httptest.NewRecorder() // implements no http.Hijacker, as an HTTP/2 writer does not
	s.ServeHTTP(w, r)
	if w.Code != http.StatusHTTPVersionNotSupported {
		t.Errorf("got status %d, want %d", w.Code, http.StatusHTTPVersionNotSupported)
	}
}
