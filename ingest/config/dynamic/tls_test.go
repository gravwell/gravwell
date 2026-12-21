/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/
package dynamic

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"uuid"

	"github.com/gravwell/gcfg"
)

// TestInsecureSkipTLSVerifyParses reads the setting the way an ingester config does.
func TestInsecureSkipTLSVerifyParses(t *testing.T) {
	var tgt struct{ Dynamic Config }
	ini := "[Dynamic]\n\tWebserver=https://10.0.0.1\n\tAuth-Token=token\n\tInsecure-Skip-TLS-Verify=true\n"
	if err := gcfg.ReadStringInto(&tgt, ini); err != nil {
		t.Fatal(err)
	}
	if !tgt.Dynamic.Insecure_Skip_TLS_Verify {
		t.Fatal("Insecure-Skip-TLS-Verify=true did not set Insecure_Skip_TLS_Verify")
	}
	if tc := tgt.Dynamic.tlsConfig(); tc == nil || !tc.InsecureSkipVerify {
		t.Fatalf("the dialer is not told to skip verification: %+v", tc)
	}
	if tc := (Config{}).tlsConfig(); tc != nil {
		t.Fatalf("verification is skipped without the setting: %+v", tc)
	}
}

// TestInsecureSkipTLSVerifyAloneIsNotIgnored follows the rule on Enabled: a block holding
// only this setting is half filled in, and has to be reported rather than read as off.
func TestInsecureSkipTLSVerifyAloneIsNotIgnored(t *testing.T) {
	c := Config{Insecure_Skip_TLS_Verify: true}
	if !c.Enabled() {
		t.Fatal("a block with only Insecure-Skip-TLS-Verify reads as disabled")
	}
	if err := c.Verify(); err == nil {
		t.Fatal("a block with only Insecure-Skip-TLS-Verify validated")
	}
}

// TestDialSelfSignedWebserver points the manager's dialer at a webserver with a self
// signed certificate.  The handler only counts requests: reaching it at all means the TLS
// handshake completed, so the count says whether the certificate was accepted without
// depending on the text of a TLS error.
func TestDialSelfSignedWebserver(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	if !strings.HasPrefix(ts.URL, `https://`) {
		t.Fatalf("test server is not TLS: %s", ts.URL)
	}

	dial := func(insecure bool) error {
		c := testConfig(t)
		c.Webserver = []string{ts.URL}
		c.Insecure_Skip_TLS_Verify = insecure
		m, err := NewDynamicConfigManager(t.Context(), c, uuid.New(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { m.Close() })
		s, err := m.(*DynamicConfigManager).dial(c.Webserver[0])
		if s != nil {
			s.Close()
		}
		return err
	}

	if err := dial(false); err == nil {
		t.Fatal("dialed a self signed webserver without Insecure-Skip-TLS-Verify")
	} else if n := hits.Load(); n != 0 {
		t.Fatalf("a self signed certificate was accepted by default, the handler saw %d requests", n)
	}

	// the stub is not a dynamic config endpoint, so the dial still fails, but only after
	// the TLS handshake succeeded and the upgrade request reached the handler
	if err := dial(true); err == nil {
		t.Fatal("the stub handler should not complete a session")
	} else if n := hits.Load(); n != 1 {
		t.Fatalf("Insecure-Skip-TLS-Verify did not get past the certificate, the handler saw %d requests: %v", n, err)
	}
}
