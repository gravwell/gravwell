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
	"net/url"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/gravwell/gravwell/v4/ingest/config/dynamic"
)

// register declares kinds over a session, as an ingester would.
func (h *harness) register(t *testing.T, kinds ...dynamic.RunnerDefinition) {
	t.Helper()
	s := h.dialID(t, uuid.New())
	ctx, cf := context.WithTimeout(context.Background(), 5*time.Second)
	defer cf()
	if err := s.Call(ctx, dynamic.MethodRegisterKinds, dynamic.RegisterKindsRequest{Kinds: kinds}, nil); err != nil {
		t.Fatal(err)
	}
}

// TestUIEscapesNamesInHtmxAttributes covers names an ingester registered landing in an
// htmx query string or target selector.  html/template escapes them for HTML only, so a
// kind of "simple&x" used to open the "simple" form and a list member named "x#y" used to
// point its add button at a different element.
func TestUIEscapesNamesInHtmxAttributes(t *testing.T) {
	h := newHarness(t)
	h.register(t, dynamic.RunnerDefinition{Kind: `simple&x`, Variables: []dynamic.Variable{
		{Name: `x#y`, Type: `[]string`},
	}})

	_, body := h.get(t, `/ui/kinds`)
	if !strings.Contains(body, `/ui/new?kind=simple%26x`) {
		t.Errorf("the kind was not query escaped in the menu:\n%s", body)
	}

	_, body = h.get(t, `/ui/new?kind=`+url.QueryEscape(`simple&x`))
	if !strings.Contains(body, `id="list-x_23_y"`) || !strings.Contains(body, `hx-target="#list-x_23_y"`) {
		t.Errorf("the list member's id and target are not selector safe:\n%s", body)
	}
	if !strings.Contains(body, `/ui/listrow?name=x%23y`) {
		t.Errorf("the list member was not query escaped:\n%s", body)
	}
}

// TestFormKeepsAStoredSecretMasked covers a newer registration that types a member the
// stored configuration holds as a secret as a plain string.  The form used to follow the
// newest registration and draw the stored credential into the page.
func TestFormKeepsAStoredSecretMasked(t *testing.T) {
	proto := dynamic.RunnerDefinition{Kind: `k`, Variables: []dynamic.Variable{{Name: `Sec`, Type: `string`}}}
	cur := dynamic.RunnerDefinition{Kind: `k`, Name: `n`, UUID: uuid.New(),
		Variables: []dynamic.Variable{{Name: `Sec`, Type: `secret`, Value: `hunter2`}}}

	fields := fieldsFor(proto, &cur)
	if len(fields) != 1 || fields[0].Control != `secret` || fields[0].Value != `` {
		t.Fatalf("the stored secret is not drawn masked: %+v", fields)
	}

	// and a blank submission keeps it, still as a secret
	vars, err := parseForm(proto, url.Values{`var.Sec`: {``}}, &cur)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 1 || vars[0].Type != `secret` || vars[0].Value != `hunter2` {
		t.Errorf("a blank submission did not keep the stored secret: %+v", vars)
	}
}
