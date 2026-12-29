/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gravwell/gravwell/v3/ingest/entry"
	"github.com/gravwell/gravwell/v3/ingest/log"
	"github.com/gravwell/gravwell/v3/ingest/processors"
)

const failMarker = "unprocessable"

// failingProcessor returns an error for any entry that contains failMarker
type failingProcessor struct{}

func (failingProcessor) Process(ents []*entry.Entry) ([]*entry.Entry, error) {
	for _, e := range ents {
		if bytes.Contains(e.Data, []byte(failMarker)) {
			return nil, errors.New("processor failure")
		}
	}
	return ents, nil
}

func (failingProcessor) Flush() []*entry.Entry { return nil }
func (failingProcessor) Close() error          { return nil }

// logBuffer is a log destination that can be read while it is written
type logBuffer struct {
	sync.Mutex
	bb bytes.Buffer
}

func (lb *logBuffer) Write(b []byte) (int, error) {
	lb.Lock()
	defer lb.Unlock()
	return lb.bb.Write(b)
}

func (lb *logBuffer) Close() error { return nil }

func (lb *logBuffer) count(s string) int {
	lb.Lock()
	defer lb.Unlock()
	return strings.Count(lb.bb.String(), s)
}

// startTestLineUDP runs the real UDP acceptor with the line reader and returns
// a socket connected to it, along with the listener's own socket.
func startTestLineUDP(t *testing.T, cfg handlerConfig) (cli net.Conn, lst *net.UDPConn) {
	t.Helper()
	cfg.lrt = lineReader
	lst, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lst.Close() })
	if cli, err = net.Dial("udp", lst.LocalAddr().String()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	cfg.wg.Add(1)
	go acceptorUDP(lst, addConn(lst), cfg, nil)
	return
}

// TestLineUDPContinuesAfterProcessError makes sure that an entry which cannot be
// processed is skipped and logged, and that the lines after it are still ingested,
// both from the same packet and from later packets.
func TestLineUDPContinuesAfterProcessError(t *testing.T) {
	cfg, cw := testHandlerConfig(t)
	lb := &logBuffer{}
	lg = log.New(lb)
	cfg.proc.AddProcessor(failingProcessor{})
	cli, _ := startTestLineUDP(t, cfg)

	var want []string
	send := func(pkt string, expect ...string) {
		t.Helper()
		if _, err := cli.Write([]byte(pkt)); err != nil {
			t.Fatalf("listener is gone: %v", err)
		}
		want = append(want, expect...)
		waitForEntries(t, cw, want)
	}
	send("first\n", "first")
	send(failMarker+"\nsame packet\n", "same packet")
	send("next packet\n", "next packet")

	// a steady stream of failures must not produce a log line each
	send(strings.Repeat(failMarker+"\n", 50)+"last\n", "last")
	if n := lb.count("processor failure"); n != 1 {
		t.Fatalf("51 failures in quick succession logged %d times, wanted 1", n)
	}
}

// blockedWriter behaves like an ingest muxer with no room left: every write
// blocks until the context is cancelled.
type blockedWriter struct {
	captureWriter
	writes chan struct{} // receives once per attempted write
}

func (bw *blockedWriter) WriteEntryContext(ctx context.Context, _ *entry.Entry) error {
	bw.writes <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

// TestLineUDPStopsOnShutdown makes sure that a handler stuck writing an entry
// ends as soon as the context is cancelled, without working through the rest of
// the packet and without having to wait for its socket to close.
func TestLineUDPStopsOnShutdown(t *testing.T) {
	cfg, _ := testHandlerConfig(t)
	bw := &blockedWriter{writes: make(chan struct{}, 8)}
	cfg.proc = processors.NewProcessorSet(bw)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg.ctx = ctx
	cli, _ := startTestLineUDP(t, cfg)

	if _, err := cli.Write([]byte("one\ntwo\nthree\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-bw.writes:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never tried to write the first line")
	}
	cancel()
	waitTimeout(t, cfg.wg, 5*time.Second)
	if n := len(bw.writes); n != 0 {
		t.Fatalf("handler tried %d more writes after shutdown", n)
	}
}

// TestLineUDPStopsOnClose makes sure that closing the socket of an idle listener
// still ends its handler.
func TestLineUDPStopsOnClose(t *testing.T) {
	cfg, cw := testHandlerConfig(t)
	cli, lst := startTestLineUDP(t, cfg)
	if _, err := cli.Write([]byte("one\n")); err != nil {
		t.Fatal(err)
	}
	waitForEntries(t, cw, []string{"one"})
	lst.Close()
	waitTimeout(t, cfg.wg, 5*time.Second)
}
