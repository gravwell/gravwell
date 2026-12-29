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
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gravwell/gravwell/v3/ingest/log"
)

// testJSONHandlerConfig is testHandlerConfig for the JSON handlers, with the log
// sent to a file.  The returned function reads back what has been logged so far.
func testJSONHandlerConfig(t *testing.T) (jsonHandlerConfig, *captureWriter, func() string) {
	t.Helper()
	base, cw := testHandlerConfig(t)
	logPath := filepath.Join(t.TempDir(), "test.log")
	var err error
	if lg, err = log.NewFile(logPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lg.Close() })
	cfg := jsonHandlerConfig{
		name:             "test",
		wg:               base.wg,
		ctx:              base.ctx,
		proc:             base.proc,
		ignoreTimestamps: true,
		maxObjectSize:    1024 * 1024,
	}
	return cfg, cw, func() string {
		t.Helper()
		logs, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(logs)
	}
}

// TestJSONUDPShorterPacket sends a packet holding two objects and then a shorter
// packet holding one.  The acceptor reuses its read buffer, so it must only parse
// the bytes that belong to the current packet: anything past them is left over
// from an earlier packet, or zeros, and is neither data nor an error.  Reaching
// the end of a packet is not a disconnect either, so nothing should be logged.
func TestJSONUDPShorterPacket(t *testing.T) {
	cfg, cw, logs := testJSONHandlerConfig(t)
	lst, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lst.Close() })
	cli, err := net.Dial("udp", lst.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cfg.wg.Add(1)
	go jsonAcceptorUDP(lst, addConn(lst), nil, cfg)

	want := []string{`{"id":1}`, `{"id":2}`, `{"id":3}`}
	for _, pkt := range []string{want[0] + "\n" + want[1] + "\n", want[2] + "\n"} {
		if _, err = io.WriteString(cli, pkt); err != nil {
			t.Fatal(err)
		}
	}
	waitForEntries(t, cw, want)

	// reap the acceptor so that nothing can be ingested or logged after we look
	lst.Close()
	waitTimeout(t, cfg.wg, 5*time.Second)
	waitForEntries(t, cw, want)
	if got := logs(); got != "" {
		t.Fatalf("valid packets were logged about:\n%s", got)
	}
}

// TestJSONTCPLogsDisconnect makes sure that a client which hangs up on a stream
// listener is still logged, once, as a disconnect.
func TestJSONTCPLogsDisconnect(t *testing.T) {
	cfg, cw, logs := testJSONHandlerConfig(t)
	lst, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lst.Close() })
	cfg.wg.Add(1)
	go jsonAcceptor(lst, addConn(lst), nil, cfg, bindType(0))

	cli, err := net.Dial("tcp", lst.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	want := []string{`{"id":1}`, `{"id":2}`}
	if _, err = io.WriteString(cli, strings.Join(want, "\n")+"\n"); err != nil {
		t.Fatal(err)
	}
	waitForEntries(t, cw, want)

	// hang up, then reap the handler and the acceptor before looking at the log
	cli.Close()
	lst.Close()
	waitTimeout(t, cfg.wg, 5*time.Second)
	if got := logs(); strings.Count(got, "client disconnected") != 1 {
		t.Fatalf("wanted exactly one disconnect in the log:\n%s", got)
	}
}
