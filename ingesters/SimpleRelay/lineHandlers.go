/*************************************************************************
 * Copyright 2017 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/gravwell/gravwell/v3/ingest/log"
	"github.com/gravwell/gravwell/v3/timegrinder"
	"golang.org/x/time/rate"
)

// udpWarnInterval is the minimum time between warnings about entries a UDP listener could not process.
const udpWarnInterval = time.Minute

func lineConnHandlerTCP(c net.Conn, cfg handlerConfig) {
	// the caller (handleConn) owns the connection: it closes it and does the
	// waitgroup and closer set bookkeeping
	var rip net.IP

	if cfg.src == nil {
		ipstr, _, err := net.SplitHostPort(c.RemoteAddr().String())
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get host from rmote addr \"%s\": %v\n", c.RemoteAddr().String(), err)
			return
		}
		if rip = net.ParseIP(ipstr); rip == nil {
			fmt.Fprintf(os.Stderr, "Failed to get remote addr from \"%s\"\n", ipstr)
			return
		}
	} else {
		rip = cfg.src
	}

	var tg *timegrinder.TimeGrinder
	if !cfg.ignoreTimestamps {
		var err error
		tcfg := timegrinder.Config{
			TSWindow:           cfg.tsWindow,
			EnableLeftMostSeed: true,
		}
		tg, err = timegrinder.NewTimeGrinder(tcfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to get a handle on the timegrinder: %v\n", err)
			return
		} else if err = cfg.timeFormats.LoadFormats(tg); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to load custom time formats: %v\n", err)
			return
		}
		if cfg.setLocalTime {
			tg.SetLocalTime()
		}
		if cfg.timezoneOverride != `` {
			err = tg.SetTimezone(cfg.timezoneOverride)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Failed to set timezone to %v: %v\n", cfg.timezoneOverride, err)
				return
			}
		}
		if cfg.formatOverride != `` {
			if err = tg.SetFormatOverride(cfg.formatOverride); err != nil {
				lg.Error("Failed to load format override", log.KV("override", cfg.formatOverride), log.KVErr(err))
				return
			}
		}
	}
	bio := bufio.NewReader(c)
	for {
		data, err := bio.ReadBytes('\n')
		data = bytes.Trim(data, "\n\r\t ")

		if len(data) > 0 {
			if ent, err := handleLog(data, rip, cfg.ignoreTimestamps, cfg.tag, tg); err != nil {
				lg.Warn("Failed to handle log", log.KVErr(err))
				return
			} else if err = cfg.proc.ProcessContext(ent, cfg.ctx); err != nil {
				lg.Warn("Failed to process entry", log.KVErr(err))
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				lerr, ok := err.(*net.OpError)
				if !ok || lerr.Temporary() {
					fmt.Fprintf(os.Stderr, "Failed to read line: %v\n", err)
				}
			}
			return
		}

	}
}

func lineConnHandlerUDP(c *net.UDPConn, cfg handlerConfig) {
	sp := []byte("\n")
	buff := make([]byte, 16*1024) //local buffer that should be big enough for even the largest UDP packets
	tcfg := timegrinder.Config{
		TSWindow:           cfg.tsWindow,
		EnableLeftMostSeed: true,
	}
	tg, err := timegrinder.NewTimeGrinder(tcfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to get a handle on the timegrinder: %v\n", err)
		return
	} else if err = cfg.timeFormats.LoadFormats(tg); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load custom time formats: %v\n", err)
		return
	}
	if cfg.setLocalTime {
		tg.SetLocalTime()
	}
	if cfg.timezoneOverride != `` {
		err = tg.SetTimezone(cfg.timezoneOverride)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to set timezone to %v: %v\n", cfg.timezoneOverride, err)
			return
		}
	}
	if cfg.formatOverride != `` {
		if err = tg.SetFormatOverride(cfg.formatOverride); err != nil {
			lg.Error("Failed to load format override", log.KV("override", cfg.formatOverride), log.KVErr(err))
			return
		}
	}

	warnLimit := rate.Sometimes{Interval: udpWarnInterval}
	for {
		var rip net.IP
		n, raddr, err := c.ReadFromUDP(buff)
		if err != nil {
			break
		}
		if n == 0 {
			continue
		}
		if raddr == nil {
			continue
		}
		if n > len(buff) {
			continue
		}
		if cfg.src == nil {
			rip = raddr.IP
		} else {
			rip = cfg.src
		}

		lns := bytes.Split(buff[:n], sp)
		for _, ln := range lns {
			ln = bytes.Trim(ln, "\n\r\t ")
			if len(ln) == 0 {
				continue
			}
			//because we are using and reusing a local buffer, we have to copy the bytes when handing in
			ent, err := handleLog(append([]byte(nil), ln...), rip, cfg.ignoreTimestamps, cfg.tag, tg)
			if err == nil {
				err = cfg.proc.ProcessContext(ent, cfg.ctx)
			}
			if err != nil {
				if cfg.ctx.Err() != nil {
					return // shutting down
				}
				// every sender shares this socket, so skip the line and keep listening
				warnLimit.Do(func() {
					lg.Warn("Failed to process entry", log.KV("listener", cfg.name), log.KV("address", raddr), log.KVErr(err))
				})
			}
		}
	}

}
