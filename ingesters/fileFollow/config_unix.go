//go:build linux || darwin
// +build linux darwin

/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

// Close-Inactive and New-File-Delay are windows only, setting them here fails as an unknown option
type platformGlobal struct{}

func (g *platformGlobal) verifyPlatform() error { return nil }
