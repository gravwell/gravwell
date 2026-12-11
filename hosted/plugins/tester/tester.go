/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

// Package tester
// A simple test plugin to ensure everything is connected and ingestion works
package tester

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gravwell/gravwell/v4/hosted"
	"github.com/gravwell/gravwell/v4/ingest/entry"
	"github.com/gravwell/gravwell/v4/ingest/log"
)

const (
	Tag     string = `test`
	Name    string = `tester`
	ID      string = `tester.ingesters.gravwell.io`
	Version string = `1.0.0` // must be canonical version string with only major.minor.point
	// Description is one sentence on what this ingester collects, shown next to its name
	// wherever a kind is offered for configuration.
	Description            string = `Generates synthetic entries at a fixed interval to verify that hosted ingestion works end to end.`
	defaultIngesterUUIDStr string = "4f1c35f6-6af6-4103-8fdc-df2c63026f0d"
)

const (
	defaultInterval = time.Second // by default we fire an entry every second
)

type Config struct {
	hosted.BaseConfig
	hosted.SingleTagConfig
	Interval    string // how often to send an entry; must be parsable by time.ParseDuration
	Silent      bool
	Test_Errors bool
}

var (
	_ hosted.Config          = (*Config)(nil) // compile time interface check
	_ hosted.ConfigSanitizer = (*Config)(nil) // this config is safe to report
)

func (c *Config) Verify() (err error) {
	c.ApplyDefaultIngesterUUID(defaultIngesterUUIDStr)

	if c.Interval != `` {
		d, err := time.ParseDuration(c.Interval)
		if err != nil {
			return err
		} else if d < hosted.MinInterval {
			return fmt.Errorf("Interval %q is shorter than the minimum of %v", c.Interval, hosted.MinInterval)
		}
	}
	if err := c.BaseConfig.Verify(); err != nil {
		return err
	}
	// last, so the tags checked are the ones this config will really write to
	return hosted.VerifyTags(c)
}

func (c *Config) interval() time.Duration {
	dur, err := time.ParseDuration(c.Interval)
	if err != nil || dur <= 0 {
		return defaultInterval
	}
	return dur
}

// Equal implements hosted.Config so the runner can decide whether a config reload
// actually changed anything for this ingester.
func (c *Config) Equal(ncp any) bool {
	nc, ok := hosted.EqualTarget[Config](ncp)
	if c == nil || !ok {
		return false
	}
	return c.BaseConfig == nc.BaseConfig && c.SingleTagConfig == nc.SingleTagConfig &&
		c.Interval == nc.Interval && c.Silent == nc.Silent && c.Test_Errors == nc.Test_Errors
}

// SanitizedConfig implements the optional hosted.ConfigSanitizer interface so that this
// ingester's configuration is reported with its child state.  This ingester does not contain any secrets
// so we can just hand back the actual config
func (c *Config) SanitizedConfig() (x any) {
	if c != nil {
		x = *c
	}
	return
}

func (c *Config) Tags() []string {
	if c != nil && c.Tag_Name != `` {
		return []string{c.Tag_Name}
	}
	return []string{Tag} // use the default if none provided
}

type TesterIngester struct {
	Config
	tag entry.EntryTag
}

func NewTesterIngester(cfg Config, tn hosted.TagNegotiator) (tt *TesterIngester, err error) {
	if err = cfg.Verify(); err != nil {
		return
	}
	tt = &TesterIngester{
		Config: cfg,
	}
	if tt.tag, err = tn.NegotiateTag(cfg.ResolveTag(Tag)); err != nil {
		return
	}
	return
}

func (tt *TesterIngester) Handle(_ context.Context, rt hosted.Runtime) (*hosted.Continuation, error) {
	if tt.Silent {
		return hosted.ContinueAfter(tt.interval()), nil
	}

	if err := rt.Write(entry.Entry{
		TS:   entry.Now(),
		Tag:  tt.tag,
		Data: []byte(`test entry`),
	}); err != nil {
		rt.Error("failed to write entry", log.KVErr(err))
	}
	if tt.Test_Errors {
		rt.Error("testing errors", log.KVErr(errors.New("test err")))
	}
	return hosted.ContinueAfter(tt.interval()), nil
}
