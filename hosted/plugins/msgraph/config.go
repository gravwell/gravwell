/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package msgraph

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gravwell/gravwell/v4/hosted"
)

const (
	defaultLookbackHours                 = 168 // 7 days
	defaultRequestsPerMin                = 10
	defaultRequestIntervalSeconds        = 30
	defaultGraphHost                     = "https://graph.microsoft.com"
	defaultAuthHost                      = "https://login.microsoftonline.com"
	defaultIngesterUUIDStr        string = "d3667414-e373-4692-a1e2-3a18147e5aa6"
)

type ErrInvalidConfigValue struct {
	Field   string
	Message string
}

func (err ErrInvalidConfigValue) Error() string {
	if err.Field != "" {
		return fmt.Sprintf("field %q invalid: %s", err.Field, err.Message)
	}
	return err.Message
}

// Config is the hosted plugin configuration for the MS Graph Security ingester.
type Config struct {
	hosted.BaseConfig
	Tenant_ID           string        `dynamic:"required"`
	Client_ID           string        `dynamic:"required"`
	Client_Secret       string        `json:"-" dynamic:"secret,required"`
	Content_Type        []ContentType `dynamic:"required,enum=alerts|secureScores|controlProfiles"`
	Tag_Name            string        // Single tag override. Only valid with one content type.
	Tag_Prefix          string        // Prefix for auto-generated tags.
	Lookback            int           // In hours.
	Requests_Per_Minute int
	Request_Interval    int // In seconds between poll cycles.
	Graph_Host          string
	Auth_Host           string
}

var _ hosted.Config = (*Config)(nil) // compile time interface check

// Equal implements hosted.Config so the runner can decide whether a config reload
// actually changed anything for this ingester.
func (c *Config) Equal(ncp any) bool {
	nc, ok := hosted.EqualTarget[Config](ncp)
	if c == nil || !ok {
		return false
	}
	return c.BaseConfig == nc.BaseConfig &&
		c.Tenant_ID == nc.Tenant_ID &&
		c.Client_ID == nc.Client_ID &&
		c.Client_Secret == nc.Client_Secret &&
		c.Tag_Name == nc.Tag_Name &&
		c.Tag_Prefix == nc.Tag_Prefix &&
		c.Lookback == nc.Lookback &&
		c.Requests_Per_Minute == nc.Requests_Per_Minute &&
		c.Request_Interval == nc.Request_Interval &&
		c.Graph_Host == nc.Graph_Host &&
		c.Auth_Host == nc.Auth_Host &&
		slices.Equal(c.Content_Type, nc.Content_Type)
}

// Verify validates the configuration has correct values set. It also sets defaults for values that can be defaulted.
// Returns all validation errors if there are multiple.
func (c *Config) Verify() error {
	c.ApplyDefaultIngesterUUID(defaultIngesterUUIDStr)

	var errs []error
	if c.Tenant_ID == "" {
		errs = append(errs, ErrInvalidConfigValue{Field: "Tenant-ID", Message: "not specified"})
	}
	if c.Client_ID == "" {
		errs = append(errs, ErrInvalidConfigValue{Field: "Client-ID", Message: "not specified"})
	}
	if c.Client_Secret == "" {
		errs = append(errs, ErrInvalidConfigValue{Field: "Client-Secret", Message: "not specified"})
	}
	if len(c.Content_Type) == 0 {
		errs = append(errs, ErrInvalidConfigValue{Field: "Content-Type", Message: "at least one value is required"})
	}
	for _, ct := range c.Content_Type {
		switch ct {
		case ContentAlerts, ContentSecureScores, ContentControlProfiles:
			continue
		default:
			errs = append(errs, ErrInvalidConfigValue{Field: "Content-Type", Message: fmt.Sprintf("unsupported value %q", string(ct))})
		}
	}
	if c.Tag_Name != "" && len(c.Content_Type) > 1 {
		errs = append(errs, ErrInvalidConfigValue{Message: "Tag-Name can only be used with a single Content-Type"})
	}
	if c.Tag_Name != "" && c.Tag_Prefix != "" {
		errs = append(errs, ErrInvalidConfigValue{Message: "Tag-Name and Tag-Prefix cannot be used together"})
	}
	if c.Lookback < 0 {
		errs = append(errs, ErrInvalidConfigValue{Field: "Lookback", Message: "cannot be negative"})
	}
	if c.Requests_Per_Minute < 0 {
		errs = append(errs, ErrInvalidConfigValue{Field: "Requests-Per-Minute", Message: "cannot be negative"})
	} else if limit := int(time.Minute / hosted.MinInterval); c.Requests_Per_Minute > limit {
		errs = append(errs, ErrInvalidConfigValue{Field: "Requests-Per-Minute", Message: fmt.Sprintf("cannot be more than %d", limit)})
	}
	if c.Request_Interval < 0 {
		errs = append(errs, ErrInvalidConfigValue{Field: "Request-Interval", Message: "cannot be negative"})
	}

	if err := c.BaseConfig.Verify(); err != nil {
		errs = append(errs, err)
	}
	// the resolved tags rather than the fields they came from: with a prefix and several
	// content types this is one tag per type, and the prefix on its own is not a tag
	if err := hosted.VerifyTags(c); err != nil {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	c.Lookback = cmp.Or(c.Lookback, defaultLookbackHours)
	c.Requests_Per_Minute = cmp.Or(c.Requests_Per_Minute, defaultRequestsPerMin)
	c.Request_Interval = cmp.Or(c.Request_Interval, defaultRequestIntervalSeconds)
	c.Graph_Host = cmp.Or(c.Graph_Host, defaultGraphHost)
	c.Auth_Host = cmp.Or(c.Auth_Host, defaultAuthHost)

	return nil
}

// Tags returns all of the tags we're configured for based off the configured content types.
func (c *Config) Tags() []string {
	tags := make([]string, 0, len(c.Content_Type))
	for _, ct := range c.Content_Type {
		tags = append(tags, ct.Tag(c.Tag_Name, c.Tag_Prefix))
	}
	return tags
}

// Singleton implements plugins.SingletonConfig: each configuration of this kind is
// delivered to exactly one ingester.  This plugin polls an API with a cursor, so the same
// configuration running on two ingesters would ingest every event twice.
func (c *Config) Singleton() bool { return true }

var _ interface{ Singleton() bool } = (*Config)(nil) // compile time interface check
