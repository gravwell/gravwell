/*************************************************************************
 * Copyright 2024 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

/*
Package query represents the tools used to compose and submit queries to a Gravwell backend.

Query is important and complex enough to be broken into multiple files; this is the shared and central module entrypoint.

User Interaction Model:

```mermaid

flowchart

	start["user submit query<br>via terminal"] --> validate{"valid query?"} --"yes"--> sched{"scheduled<br>search?"}
	validate{"valid query?"} --"no"--> scriptMode{"script mode"} --"yes"--> failed(("fail out"))
	scriptMode{"script mode"} --"no"--> populateMother["pass flag<br>to Mother"] --> spawnMother(("pass control<br>to Mother"))
	sched --"yes"--> validSched["validate scheduling parameters"]
	  --> createSched["create scheduled query"] --> done(("job's done"))

	sched --"no"--> background{"background?"}
	  --"yes"--> submitQry["submit query"] --> done

	background{"background?"} --"no"--> interactive{"interactive?"}
	  --"yes"--> datascope(("pass control to datascope"))
	interactive --"no"--> printResults["print results to screen"] -->done

```
*/
package query

/**
 * When working on the query system, keep in mind that it functionally has three entry points:
 * 1. Cobra non-interactive (from cli, with --script)
 * 2. Cobra interactive (from cli, omitting --script)
 * 3. Mother
 * All efforts have been made to consolidate the code for these entry points and provide a
 * consistent flow. That being said, you have to make sure that changes get reflected across each.
 * Entry points 2 and 3 will boot DataScope, meaning they must fetch results via
 * grav.Get*Results methods, implemented locally by the fetch*Results.
 * Entry point 1 only uses grav.DownloadSearch, but keep in mind that DataScope's Download tab also
 * relies on grav.DownloadSearch() and these outcomes should be identical.
 */

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/annotations"
	"github.com/gravwell/gravwell/v4/gwcli/internal/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/mother"
	"github.com/gravwell/gravwell/v4/gwcli/internal/state"
	ft "github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/flagtext"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/querysupport"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/treeutils"

	grav "github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	defaultDuration = 1 * time.Hour
)

var helpDesc = "Generate and send a query to the remote server either by arguments or " +
	"the interactive query builder.\n" +
	"All bare arguments after `query` will be passed to the instance as the query string.\n" +
	"Omitting --" + ft.NoInteractive.Name() + " will open the results in an interactive viewing pane with additional" +
	"functionality for downloading the results to a file or scheduling this query to run in " +
	"the future" +
	"\n" +
	"If --" + ft.JSON.Name() + " or --" + ft.CSV.Name() + " is not given when outputting to a file (`-o`), the results will be " +
	"text (if able) or an archive binary blob (if unable), depending on the query's render " +
	"module.\n" +
	"gwcli will not dump binary to terminal; you must supply -o if the results are a binary " +
	"blob (aka: your query uses a chart-style renderer)."

var (
	ErrSuperfluousQuery = "query is empty and therefore ineffectual"
)

var localFS pflag.FlagSet

//#region command/action set up

func NewQueryAction() action.Pair {
	cmd := treeutils.GenerateAction("query", "submit a query",
		helpDesc,
		runE, treeutils.GenerateActionOptions{
			CommandAliases: []string{"q", "search"},
			// query bundles ad-hoc search, optional backgrounding, and optional scheduling into a single action.
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.Search, types.BackgroundSearch, types.ScheduleWrite, types.Download},
				XPermissions: []types.Capability{types.Search, types.BackgroundSearch, types.ScheduleWrite, types.Download},
			}})

	localFS = initialLocalFlagSet()

	cmd.Example = "./gwcli query \"tag=gravwell\""

	cmd.Flags().AddFlagSet(&localFS)

	return action.NewPair(cmd, Query)
}

func initialLocalFlagSet() pflag.FlagSet {
	fs := pflag.FlagSet{}

	fs.DurationP("duration", "t", time.Hour*1,
		"the historical timeframe from now the query should pour over.\n"+
			"Ex: '1h' = the past hour, '5s500ms'= the previous 5 and a half seconds")
	ft.Output.Register(&fs)
	ft.Append.Register(&fs)
	ft.JSON.Register(&fs)
	ft.CSV.Register(&fs)

	fs.BoolP("background", "b", false, "run this search in the background, rather than awaiting and loading the results as soon as they are ready")

	// scheduled searches
	fs.StringP(ft.Name.Name(), ft.Name.Shorthand(), "", "SCHEDULED ONLY. "+ft.Name.Usage("scheduled search"))
	fs.StringP(ft.Description.Name(), ft.Description.Shorthand(), "", "SCHEDULED ONLY. "+ft.Description.Usage("scheduled search"))
	fs.StringP(ft.Frequency.Name(), ft.Frequency.Shorthand(), "", "SCHEDULED ONLY. "+ft.Frequency.Usage())

	return fs
}

//#endregion

//#region cobra command

// Cobra command called when query is invoked directly from the commandline.
// Walks through the given flags and checks them in order: scheduled query, background query, normal query.
// Invokes Mother iff query is called bare.
// Invokes a Motherless datascope if a valid query is given and --script is not given.
func runE(cmd *cobra.Command, args []string) error {
	var err error

	// fetch flags
	flags := querysupport.TransmogrifyFlags(cmd.Flags())

	// TODO pull qry from referenceID, if given

	qry := strings.TrimSpace(strings.Join(args, " "))
	valid, err := testQryValidity(qry)

	if !valid {
		if !state.Interactive() { // fail out
			var errMsg string
			if err != nil {
				errMsg = err.Error()
			} else if qry == "" {
				errMsg = "query cannot be empty"
			}
			return fmt.Errorf("invalid query: %s", errMsg)
		}

		// spawn mother on the query prompt
		// NOTE(rlandau): we hit the backend to validate the query twice (once now, once by Mother).
		// This is unavoidable without complicating Mother further.
		return mother.Spawn(cmd.Root(), cmd, args)
	}

	// check if this is a scheduled query
	if flags.Schedule.CronFreq != "" {
		ssid, warnings, invalid, err := scheduleQuery(&flags, qry)
		for _, warn := range warnings {
			fmt.Fprint(cmd.ErrOrStderr(), warn+"\n")
		}
		if invalid != "" {
			return errors.New(invalid)
		} else if err != nil {
			return err
		}
		clilog.Tee(clilog.INFO, cmd.OutOrStdout(),
			fmt.Sprintf("Successfully scheduled query '%v' (ID: %v)\n", flags.Schedule.Name, ssid))
		return nil
	}

	// submit the query
	var s grav.Search
	if s, err = connection.StartQuery(qry, -flags.Duration, flags.Background); err != nil {
		return err
	}

	clilog.Tee(clilog.INFO, cmd.OutOrStdout(),
		querySubmissionSuccess(s.ID, flags.Background)+"\n")

	// if this is a background query, we are done
	if flags.Background {
		warnings := warnBackgroundFlagConflicts(flags)
		for _, warn := range warnings {
			fmt.Fprint(cmd.ErrOrStderr(), "\n"+warn)
		}

		clilog.Tee(clilog.DEBUG, cmd.OutOrStdout(),
			fmt.Sprintf("Backgrounded query: ID: %v|UID: %v|GIDs: %v|eQuery: %v\n", s.ID, s.OwnerID, s.AllGIDs(), s.EffectiveQuery))

		// close our handle to the search
		// it will survive, as it is backgrounded
		return s.Close()
	}

	querysupport.HandleFGCobraSearch(&s, flags, cmd.OutOrStdout(), cmd.ErrOrStderr())
	return s.Close()
}
