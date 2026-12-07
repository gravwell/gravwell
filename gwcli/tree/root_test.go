/*************************************************************************
 * Copyright 2025 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package tree_test

import (
	"maps"
	"os"
	"path"
	"testing"

	"github.com/gravwell/gravwell/v4/gwcli/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/state"
	"github.com/gravwell/gravwell/v4/gwcli/internal/testsupport"
	ft "github.com/gravwell/gravwell/v4/gwcli/stylesheet/flagtext"
	"github.com/gravwell/gravwell/v4/gwcli/tree"
	"github.com/gravwell/gravwell/v4/gwcli/utilities/cfgdir"
	"github.com/gravwell/gravwell/v4/gwcli/utilities/uniques"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
)

const (
	password string = "firekeeper"
)

func Test_skimPassfile(t *testing.T) {
	type args struct {
		path       string
		pathExists bool // does a file actually exist at this location
	}
	tests := []struct {
		name             string
		args             args
		wantErr          bool
		expectedPassword string
	}{
		{"valid path", args{path.Join(t.TempDir(), "pf"), true}, false, password},
		{"invalid path", args{path.Join(t.TempDir(), "pf_invalid"), false}, true, ""},
		{"nil path", args{"", false}, false, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// if the path is supposed to exist, prepopulate the file
			if tt.args.pathExists {
				f, err := os.Create(tt.args.path)
				if err != nil {
					t.Skip(err)
				}
				if _, err := f.WriteString(password); err != nil {
					t.Skip(err)
				}
				if err := f.Sync(); err != nil {
					t.Skip(err)
				}
				if err := f.Close(); err != nil {
					t.Skip(err)
				}
			}
			// attempt to skim file
			pw, err := tree.SkimPassFile(tt.args.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Login() error = %v, wantErr %v", err, tt.wantErr)
			} else if !tt.wantErr && pw != tt.expectedPassword {
				t.Fatalf("original password ('%v') does not equal skimmed password ('%v')", password, pw)
			}

		})

	}

}

func Test_checkNoColor(t *testing.T) {
	// clilog needs to be spinning
	if err := clilog.Init(path.Join(t.TempDir(), t.Name()+".log"), "DEBUG"); err != nil {
		t.Fatal("failed to spin up logger: ", err)
	}

	tests := []struct {
		name        string
		args        []string
		envs        map[string]string
		wantNoColor bool
	}{
		{"none", []string{"some", "bare", "arguments"}, nil, false},
		{"NO_COLOR env", []string{"some", "bare", "arguments"}, map[string]string{"NO_COLOR": "1"}, true},
		{"bad env", []string{"some", "bare", "arguments"}, map[string]string{"NONE_COLOR": "1"}, false},
		{"no-color (not a flag)", []string{ft.NoColor.Name(), "bare", "arguments"}, nil, false},
		{"--no-color ", []string{"--" + ft.NoColor.Name(), "bare", "arguments"}, nil, true},
		{"--no-interactive", []string{"--" + ft.NoInteractive.Name()}, nil, true},
		{"all", []string{ft.NoInteractive.Name(), "Something"}, map[string]string{"NO_COLOR": "1", "NONE_COLOR": "1"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Clearenv()
			// build and parse the required flagset
			fs := new(pflag.FlagSet)
			ft.NoColor.Register(fs)
			ft.NoInteractive.Register(fs)
			assert.Nil(t, fs.Parse(tt.args))

			// prep environment variables
			for key, value := range maps.All(tt.envs) {
				if err := os.Setenv(key, value); err != nil {
					t.Fatalf("failed to set env var: %v", err)
				}
			}
			// check for no-interactive, and be sure to reset it
			ni, err := fs.GetBool(ft.NoInteractive.Name())
			assert.Nil(t, err)
			state.SetInteractive(!ni)
			defer state.SetInteractive(false)
			if gotColorEnabled := tree.IsNoColor(fs); gotColorEnabled != tt.wantNoColor {
				t.Errorf("checkNoColor() = %v, want %v", gotColorEnabled, tt.wantNoColor)
			}
		})
	}
}

func TestGatherCredentials(t *testing.T) {
	tDir := t.TempDir()
	tests := []struct {
		name            string // description of this test case
		args            []string
		setupFunc       func(t *testing.T)
		wantUsername    string
		wantPasswordNil bool
		wantPassword    string
		wantAPIKeyNil   bool
		wantAPIKey      string
		wantErr         bool
	}{
		{"zilch should return no data and no error",
			nil, nil,
			"",
			true, "",
			true, "",
			false,
		},
		{"only username",
			[]string{"--username=naru"}, nil,
			"naru", true, "",
			true, "",
			false,
		},
		{"apikey",
			[]string{"--api", "mykey", "--no-interactive"}, nil,
			"",
			true, "",
			false, "mykey",
			false,
		},
		{"username, passfile, eapikey",
			[]string{"--eapi", "-p", path.Join(tDir, "pass.txt"), "-u=user"},
			func(t *testing.T) {
				// set apikey in environment
				t.Setenv(cfgdir.EnvKeyAPI, "mykey2")
				// create and fill password file
				if f, err := os.Create(path.Join(tDir, "pass.txt")); err != nil {
					t.Fatal(err)
				} else if _, err := f.WriteString("mypass"); err != nil {
					t.Fatal(err)
				}
			},
			"user",
			false, "mypass",
			false, "mykey2",
			false,
		},
		{"epass",
			[]string{"-u=user"},
			func(t *testing.T) {
				// set apikey in environment
				t.Setenv(cfgdir.EnvKeyPassword, "enviropass")
			},
			"user",
			false, "enviropass",
			true, "",
			false,
		},
		{"epass but no username supplied", // shouldn't error, but also shouldn't pick up the password
			[]string{""},
			func(t *testing.T) {
				// set apikey in environment
				t.Setenv(cfgdir.EnvKeyPassword, "enviropass")
			},
			"",
			true, "",
			true, "",
			false,
		},
		{"passfile but no username supplied",
			[]string{"-p=" + path.Join(tDir, "pass.txt")}, // shouldn't matter if this file actually exists
			nil,
			"",
			true, "",
			true, "",
			true,
		},
		{"passfile DNE",
			[]string{"-p=" + path.Join(tDir, "dne.txt")}, // shouldn't matter if this file actually exists
			nil,
			"",
			true, "",
			true, "",
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// prepare the environment
			if tt.setupFunc != nil {
				tt.setupFunc(t)
			}

			cmd := &cobra.Command{}
			uniques.AttachPersistentFlags(cmd)
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatal(err)
			}
			gotUsername, gotPassword, gotAPIKey, gotErr := tree.GatherCredentials(cmd.Flags())
			if gotErr != nil {
				if !tt.wantErr {
					t.Errorf("GatherCredentials() failed: %v", gotErr)
				}
				return
			}
			if tt.wantErr {
				t.Fatal("GatherCredentials() succeeded unexpectedly")
			}

			if gotUsername != tt.wantUsername {
				t.Error("incorrect username", testsupport.ExpectedActual(tt.wantUsername, gotUsername))
			}
			if tt.wantPasswordNil && gotPassword != nil {
				t.Error("expected nil password, got", gotPassword)
			} else if !tt.wantPasswordNil && gotPassword == nil {
				t.Error("did not expect nil password")
			} else if !tt.wantPasswordNil && (tt.wantPassword != *gotPassword) {
				t.Error("incorrect password", testsupport.ExpectedActual(tt.wantPassword, *gotPassword))
			}
			if tt.wantAPIKeyNil && gotAPIKey != nil {
				t.Error("expected nil api key, got", gotAPIKey)
			} else if !tt.wantAPIKeyNil && gotAPIKey == nil {
				t.Error("did not expect nil api key")
			} else if !tt.wantAPIKeyNil && (tt.wantAPIKey != *gotAPIKey) {
				t.Error("incorrect api key", testsupport.ExpectedActual(tt.wantPassword, *gotAPIKey))
			}
		})
	}
}

// No command may define a flag (or shorthand) that is already defined by one of its ancestors.
// Siblings/cousins are free to reuse flags; only the path from root to each command is checked.
//
// A shadowed flag loses its shorthand (ex: -u) and its value is misread by the ancestor
// (ex: `users edit --username=NEW` would be treated as a login credential).
func TestFlagsDoNotShadowAncestors(t *testing.T) {
	// maps a flag name or shorthand to the path of the command that defined it
	type owners struct {
		names      map[string]string
		shorthands map[string]string
	}

	var walk func(cmd *cobra.Command, upstream owners)
	walk = func(cmd *cobra.Command, upstream owners) {
		// copy the upstream flags so siblings do not see each other's flags
		cur := owners{maps.Clone(upstream.names), maps.Clone(upstream.shorthands)}

		// LocalFlags is every flag defined on this command (persistent or not),
		// including those that shadow an inherited flag.
		cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if owner, found := upstream.names[f.Name]; found {
				t.Errorf("%q: --%s shadows the flag of the same name defined by %q",
					cmd.CommandPath(), f.Name, owner)
			}
			cur.names[f.Name] = cmd.CommandPath()
			if f.Shorthand == "" {
				return
			}
			if owner, found := upstream.shorthands[f.Shorthand]; found {
				t.Errorf("%q: -%s (--%s) shadows the shorthand of the same name defined by %q",
					cmd.CommandPath(), f.Shorthand, f.Name, owner)
			}
			cur.shorthands[f.Shorthand] = cmd.CommandPath()
		})
		for _, child := range cmd.Commands() {
			walk(child, cur)
		}
	}
	// clilog needs to be spinning for the tree to build
	if err := clilog.Init(path.Join(t.TempDir(), t.Name()+".log"), "DEBUG"); err != nil {
		t.Fatal("failed to spin up logger: ", err)
	}
	root := tree.NewRoot()
	walk(root, owners{map[string]string{}, map[string]string{}})

	// sanity check that we actually walked the tree
	if n := len(root.Commands()); n < 10 {
		t.Fatalf("root only has %d children; was the tree fully built?", n)
	}
}

func Test_isNoInteractive(t *testing.T) {
	// clilog needs to be spinning
	if err := clilog.Init(path.Join(t.TempDir(), t.Name()+".log"), "DEBUG"); err != nil {
		t.Fatal("failed to spin up logger: ", err)
	}

	// allocate a pty to stand in for a terminal on stdin/stdout.
	// If we cannot (ex: non-linux), cases that require a terminal are skipped.
	tty, ttyErr := openPTY(t)

	tests := []struct {
		name         string
		args         []string
		skipRegister bool // do not register --no-interactive on the flagset
		setEnv       bool // set cfgdir.EnvNoInteractive
		envValue     string
		stdinTTY     bool
		stdoutTTY    bool
		want         bool
	}{
		{name: "interactive", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "flag", args: []string{"--" + ft.NoInteractive.Name()},
			stdinTTY: true, stdoutTTY: true, want: true},
		{name: "flag explicitly false", args: []string{"--" + ft.NoInteractive.Name() + "=false"},
			stdinTTY: true, stdoutTTY: true, want: false},
		{name: "flag shorthand", args: []string{"-" + ft.NoInteractive.Shorthand()},
			stdinTTY: true, stdoutTTY: true, want: true},
		{name: "env", setEnv: true, envValue: "1", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "env empty value", setEnv: true, envValue: "", // presence alone should disable
			stdinTTY: true, stdoutTTY: true, want: true},
		{name: "env false value", setEnv: true, envValue: "false", // any value disables
			stdinTTY: true, stdoutTTY: true, want: true},
		{name: "stdin is not a tty", stdinTTY: false, stdoutTTY: true, want: true},
		{name: "stdout is not a tty", stdinTTY: true, stdoutTTY: false, want: true},
		{name: "neither is a tty", stdinTTY: false, stdoutTTY: false, want: true},
		{name: "flag unregistered", skipRegister: true,
			stdinTTY: true, stdoutTTY: true, want: false},
		{name: "flag unregistered, env set", skipRegister: true, setEnv: true, envValue: "1",
			stdinTTY: true, stdoutTTY: true, want: true},
		{name: "flag unregistered, not a tty", skipRegister: true,
			stdinTTY: false, stdoutTTY: false, want: true},
		{name: "all", args: []string{"--" + ft.NoInteractive.Name()}, setEnv: true, envValue: "1",
			stdinTTY: false, stdoutTTY: false, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if (tt.stdinTTY || tt.stdoutTTY) && ttyErr != nil {
				t.Skip("failed to allocate a pty: ", ttyErr)
			}

			// build and parse the flagset
			fs := new(pflag.FlagSet)
			if !tt.skipRegister {
				ft.NoInteractive.Register(fs)
			}
			if err := fs.Parse(tt.args); err != nil {
				t.Fatal(err)
			}

			// prep the environment.
			// t.Setenv first so the original value (if any) is restored after an Unsetenv.
			t.Setenv(cfgdir.EnvNoInteractive, tt.envValue)
			if !tt.setEnv {
				if err := os.Unsetenv(cfgdir.EnvNoInteractive); err != nil {
					t.Fatal(err)
				}
			}

			// swap stdin and stdout for a tty or a pipe, as requested
			origStdin, origStdout := os.Stdin, os.Stdout
			t.Cleanup(func() { os.Stdin, os.Stdout = origStdin, origStdout })
			os.Stdin = ttyOrPipe(t, tt.stdinTTY, tty)
			os.Stdout = ttyOrPipe(t, tt.stdoutTTY, tty)

			got := tree.IsNoInteractive(fs)

			// restore immediately so test output is not swallowed
			os.Stdin, os.Stdout = origStdin, origStdout
			if got != tt.want {
				t.Errorf("isNoInteractive() = %v, want %v", got, tt.want)
			}
		})
	}
}

// ttyOrPipe returns tty if wantTTY, otherwise one end of a fresh pipe (which is never a terminal).
// Pipe ends are closed on test cleanup.
func ttyOrPipe(t *testing.T, wantTTY bool, tty *os.File) *os.File {
	t.Helper()
	if wantTTY {
		return tty
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal("failed to create pipe: ", err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return r
}
