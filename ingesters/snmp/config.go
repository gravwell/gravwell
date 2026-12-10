/*************************************************************************
 * Copyright 2020 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"sort"
	"strings"

	"github.com/gosnmp/gosnmp"
	"github.com/gravwell/gravwell/v4/ingest"
	"github.com/gravwell/gravwell/v4/ingest/attach"
	"github.com/gravwell/gravwell/v4/ingest/config"
	"github.com/gravwell/gravwell/v4/ingest/entry"
	"github.com/gravwell/gravwell/v4/ingest/processors"
)

type listener struct {
	v3auth
	Tag_Name        string
	Bind_String     string //IP port pair 127.0.0.1:1234
	Version         string // SNMP version: 1, 2c, 3
	Community       string `json:"-"` // for SNMP v1 and v2, DO NOT send this when marshalling
	Source_Override string
	Preprocessor    []string
}

type v3auth struct {
	Username           string
	Privacy_Passphrase string `json:"-"` // DO NOT send this when marshalling
	Privacy_Protocol   string
	Auth_Passphrase    string `json:"-"` // DO NOT send this when marshalling
	Auth_Protocol      string
}

type global struct {
	config.IngestConfig
}

type cfgReadType struct {
	Global       global
	Attach       attach.AttachConfig `gcfg:",section=raw,ident=regex"`
	Listener     map[string]*listener
	Preprocessor processors.ProcessorConfig
}

type cfgType struct {
	config.IngestConfig
	Attach       attach.AttachConfig `gcfg:",section=raw,ident=regex"`
	Listener     map[string]*listener
	Preprocessor processors.ProcessorConfig
}

// authProtocols maps the config file names for SNMPv3 authentication
// protocols onto the gosnmp values.  Keys must be normalized, see normProto.
var authProtocols = map[string]gosnmp.SnmpV3AuthProtocol{
	`MD5`:    gosnmp.MD5,
	`SHA`:    gosnmp.SHA,
	`SHA1`:   gosnmp.SHA, // alias for SHA
	`SHA224`: gosnmp.SHA224,
	`SHA256`: gosnmp.SHA256,
	`SHA384`: gosnmp.SHA384,
	`SHA512`: gosnmp.SHA512,
}

// privacyProtocols maps the config file names for SNMPv3 privacy protocols
// onto the gosnmp values.  Keys must be normalized, see normProto.
//
// AES is AES-128-CFB as specified by RFC 3826.  The 192 and 256 bit variants
// are not standardized and come in two mutually incompatible flavors that
// differ in how the localized key is extended: the Blumenthal draft (AES192
// and AES256) and the Reeder draft (AES192C and AES256C).  They are not
// interchangeable, so both are exposed and the agent being listened to
// dictates which one is correct.
var privacyProtocols = map[string]gosnmp.SnmpV3PrivProtocol{
	`DES`:     gosnmp.DES,
	`AES`:     gosnmp.AES,
	`AES128`:  gosnmp.AES, // alias for AES
	`AES192`:  gosnmp.AES192,
	`AES256`:  gosnmp.AES256,
	`AES192C`: gosnmp.AES192C,
	`AES256C`: gosnmp.AES256C,
}

// normProto normalizes a protocol name from the config file so that we accept
// the obvious spellings, "aes-256-c" and "AES256C" are the same thing.
func normProto(v string) string {
	v = strings.ToUpper(strings.TrimSpace(v))
	v = strings.ReplaceAll(v, `-`, ``)
	v = strings.ReplaceAll(v, `_`, ``)
	return v
}

// protoNames returns the sorted set of names accepted for a protocol map, it
// is only used to build error messages.
func protoNames[T comparable](mp map[string]T) string {
	return strings.Join(slices.Sorted(maps.Keys(mp)), `, `)
}

// validate checks the v3 security settings.  v3 reports whether the listener
// actually speaks SNMPv3; the protocol names are checked either way so that a
// typo is still caught, but rules about which combinations make sense only
// apply where they can have an effect.
//
// gosnmp's TrapListener.Listen throws away the error from validateParameters,
// so anything gosnmp would reject never surfaces: the listener binds and then
// silently drops every trap.  Everything gosnmp requires has to be caught here
// instead.
func (a *v3auth) validate(v3 bool) error {
	// Decide whether a protocol is configured from the raw value, not the
	// normalized one, so that a value that normalizes away to nothing -- all
	// separators ("-", "_") or all whitespace -- is rejected as a typo rather
	// than treated as unset and silently downgraded to noAuthNoPriv.
	authSet := a.Auth_Protocol != ``
	privSet := a.Privacy_Protocol != ``
	if authSet {
		if _, ok := authProtocols[normProto(a.Auth_Protocol)]; !ok {
			return fmt.Errorf("Invalid Auth-Protocol %q. Supported protocols: %s",
				a.Auth_Protocol, protoNames(authProtocols))
		}
	}
	if privSet {
		if _, ok := privacyProtocols[normProto(a.Privacy_Protocol)]; !ok {
			return fmt.Errorf("Invalid Privacy-Protocol %q. Supported protocols: %s",
				a.Privacy_Protocol, protoNames(privacyProtocols))
		}
	}
	if !v3 {
		return nil
	}
	if authSet && a.Auth_Passphrase == `` {
		return fmt.Errorf("Auth-Protocol %s is set but Auth-Passphrase is empty", a.Auth_Protocol)
	}
	if privSet && authSet && a.Privacy_Passphrase == `` {
		return fmt.Errorf("Privacy-Protocol %s is set but Privacy-Passphrase is empty", a.Privacy_Protocol)
	}
	return nil
}

// securityWarnings returns security settings that are legal and that the
// ingester honors as-is, but that almost certainly do not do what the operator
// intended.  These are warnings rather than errors: refusing to start would
// take every other listener in the config down with this one.
func (a *v3auth) securityWarnings(v3 bool) (warns []string) {
	if !v3 {
		return
	}
	// SNMPv3 has no privacy without authentication, so getMsgFlags resolves
	// this to noAuthNoPriv and Privacy-Protocol is ignored entirely.  The
	// listener then accepts unauthenticated, unencrypted traps from anyone,
	// which is not what a config naming a privacy protocol looks like it does.
	if a.Privacy_Protocol != `` && a.Auth_Protocol == `` {
		warns = append(warns, fmt.Sprintf("Privacy-Protocol %s is ignored because no Auth-Protocol is set: "+
			"SNMPv3 has no privacy without authentication, so this listener runs noAuthNoPriv and accepts "+
			"unauthenticated, unencrypted traps. Set Auth-Protocol and Auth-Passphrase to match the sending "+
			"agent, or remove the Privacy-Protocol and Privacy-Passphrase lines to make the intent explicit",
			a.Privacy_Protocol))
	}
	return
}
func (a *v3auth) getAuthProto() gosnmp.SnmpV3AuthProtocol {
	if p, ok := authProtocols[normProto(a.Auth_Protocol)]; ok {
		return p
	}
	return gosnmp.NoAuth
}

func (a *v3auth) getPrivacyProto() gosnmp.SnmpV3PrivProtocol {
	if p, ok := privacyProtocols[normProto(a.Privacy_Protocol)]; ok {
		return p
	}
	return gosnmp.NoPriv
}

func (a *v3auth) getMsgFlags() gosnmp.SnmpV3MsgFlags {
	if a.getAuthProto() != gosnmp.NoAuth {
		if a.getPrivacyProto() != gosnmp.NoPriv {
			return gosnmp.AuthPriv
		}
		return gosnmp.AuthNoPriv
	}
	return gosnmp.NoAuthNoPriv
}

func GetConfig(path, overlayPath string) (*cfgType, error) {
	//read into the intermediary type to maintain backwards compatibility with the old system
	var cr cfgReadType
	if err := config.LoadConfigFile(&cr, path); err != nil {
		return nil, err
	} else if err = config.LoadConfigOverlays(&cr, overlayPath); err != nil {
		return nil, err
	}
	c := &cfgType{
		IngestConfig: cr.Global.IngestConfig,
		Attach:       cr.Attach,
		Listener:     cr.Listener,
		Preprocessor: cr.Preprocessor,
	}

	if err := c.Verify(); err != nil {
		return nil, err
	}

	return c, nil
}

func (c *cfgType) Verify() error {
	//verify the global parameters
	if err := c.IngestConfig.Verify(); err != nil {
		return err
	} else if err = c.Attach.Verify(); err != nil {
		return err
	}

	if len(c.Listener) == 0 {
		return errors.New("No listeners specified")
	}

	if err := c.Preprocessor.Validate(); err != nil {
		return err
	}

	for k, v := range c.Listener {
		if len(v.Tag_Name) == 0 {
			v.Tag_Name = entry.DefaultTagName
		}
		if ingest.CheckTag(v.Tag_Name) != nil {
			return errors.New("Invalid characters in the Tag-Name for " + k)
		}
		if v.Source_Override != `` {
			if net.ParseIP(v.Source_Override) == nil {
				return fmt.Errorf("Source-Override %s is not a valid IP address", v.Source_Override)
			}
		}
		switch v.Version {
		case "2c":
		case "3":
		default:
			return fmt.Errorf("Listener %v Invalid SNMP version %v, supported versions: 2c, 3", k, v.Version)
		}

		if err := v.v3auth.validate(v.Version == `3`); err != nil {
			return fmt.Errorf("Listener %s security config is invalid: %v", k, err)
		}

		if err := c.Preprocessor.CheckProcessors(v.Preprocessor); err != nil {
			return fmt.Errorf("Listener %s preprocessor invalid: %v", k, err)
		}
	}

	return nil
}

func (c *cfgType) Tags() ([]string, error) {
	var tags []string
	tagMp := make(map[string]bool, 1)

	for _, v := range c.Listener {
		if len(v.Tag_Name) == 0 {
			continue
		}
		if _, ok := tagMp[v.Tag_Name]; !ok {
			tags = append(tags, v.Tag_Name)
			tagMp[v.Tag_Name] = true
		}
	}

	if len(tags) == 0 {
		return nil, errors.New("No tags specified")
	}
	sort.Strings(tags)
	return tags, nil
}

func (c *cfgType) IngestBaseConfig() config.IngestConfig {
	return c.IngestConfig
}

func (c *cfgType) AttachConfig() attach.AttachConfig {
	return c.Attach
}

func (g *global) Verify() (err error) {
	if err = g.IngestConfig.Verify(); err != nil {
		return
	}
	return
}

func (l *listener) getSnmpVersion() gosnmp.SnmpVersion {
	switch l.Version {
	case "2c":
		return gosnmp.Version2c
	case "3":
		return gosnmp.Version3
	}
	return gosnmp.Version2c
}
