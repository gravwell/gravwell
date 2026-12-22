/*************************************************************************
 * Copyright 2024 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

// Package cfgdir determines and holds paths for files in the config directory
package cfgdir

import (
	"os"
	"path"
)

// files within the config directory
const (
	tokenName   string = "token"
	restLogName string = "rest.log"
	stdLogName  string = "dev.log"
)

// environment variables
const (
	EnvKeyPassword   string = "GRAVWELL_PASSWORD" // environment variable potentially holding a password
	EnvKeyAPI        string = "GRAVWELL_API_KEY"
	EnvCfgDir        string = "GWCLI_CONFIG_DIR"
	EnvNoInteractive string = "GWCLI_NO_INTERACTIVE" // if set to any value, disables interactivity
)

const (
	DefaultLogLevel string = "INFO"
)

// all persistent data is stored in $os.UserConfigDir/gwcli/
// or local to the instantiation, if that fails
var ( // set by init
	cfgDir             string
	DefaultRestLogPath string
	DefaultStdLogPath  string
	DefaultTokenPath   string
)

// on startup, identify and cache the config directory
func init() {
	// check if config dir exists in the environment
	cfgDir, _ = os.LookupEnv(EnvCfgDir)

	if cfgDir == "" {
		const cfgSubFolder = "gwcli"
		cd, err := os.UserConfigDir()
		if err != nil {
			cd = "."
		}
		cfgDir = path.Join(cd, cfgSubFolder)
	}

	// ensure directory's existence
	if err := os.MkdirAll(cfgDir, 0700); err != nil {
		// check for exists error
		pe := err.(*os.PathError)
		if pe.Err != os.ErrExist {
			panic("failed to ensure config directory '" + cfgDir + "': " + err.Error())
		}
	}

	// set default paths
	DefaultRestLogPath = path.Join(cfgDir, restLogName)
	DefaultStdLogPath = path.Join(cfgDir, stdLogName)
	DefaultTokenPath = path.Join(cfgDir, tokenName)
}
