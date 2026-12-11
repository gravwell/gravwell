//go:build windows
// +build windows

/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import "testing"

func TestSummarizeCancelled(t *testing.T) {
	for in, want := range map[string]string{
		"context canceled : context canceled : context canceled": "3 followers stopped with writes cancelled",
		"disk gone : context canceled":                           "disk gone : 1 followers stopped with writes cancelled",
		"disk gone":                                              "disk gone",
	} {
		if got := summarizeCancelled(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
