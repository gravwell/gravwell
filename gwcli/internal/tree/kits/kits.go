/*************************************************************************
 * Copyright 2024 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

// Package kits provides actions for interacting with kits. *jazz hands*
package kits

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/multiselectlist"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/pathtextinput"
	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/annotations"
	"github.com/gravwell/gravwell/v4/gwcli/internal/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/listitem"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet"
	ft "github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/flagtext"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/phrases"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldcreate"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffolddelete"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldlist"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldselect"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/treeutils"
	"github.com/gravwell/gravwell/v4/ingest/log"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func NewNav() *cobra.Command {
	var aliases = []string{"kit"}
	return treeutils.GenerateNav("kits", "view kits associated to this instance",
		"Kits bundle up of related items (dashboards, queries, scheduled searches, autoextractors) for easy installation.",
		[]*cobra.Command{},
		[]action.Pair{
			listAction(),
			uninstall(),
			install(),
			upload(),
			pull(),
			build(),
			buildRequests(),
			remote(),
			download(),
		}, treeutils.NodeOptions{CommandAliases: aliases})
}

func listAction() action.Pair {
	return scaffoldlist.NewListAction(
		"list installed and staged kits", "Lists system kits visible to you or, if you are an admin, available on this system.",
		types.KitState{}, func(fs *pflag.FlagSet, param scaffoldlist.DataParameters) ([]types.KitState, error) {
			kits, err := scaffold.CollectToLimit(param.QueryOptions, connection.Client.ListKits)
			if err != nil {
				return nil, err
			}
			return kits, nil
		},
		nil,
		scaffoldlist.Options{
			Aliases: []string{"get"},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.KitRead},
				XPermissions: []types.Capability{types.KitRead},
			},
			DefaultColumns: []string{
				"CommonFields.ID",
				"KitID",
				"CommonFields.Name",
				"CommonFields.Description",
				"KitVersion",
				"Installed",
			},
			QueryOptionsFlags: scaffold.QOOmit{IncludeDeleted: true},
		})
}

func uninstall() action.Pair {
	return scaffolddelete.NewDeleteAction("kit",
		func(dryrun bool, ID string, fs *pflag.FlagSet) error {
			if dryrun {
				_, err := connection.Client.GetKit(ID)
				return err
			}
			if force, err := fs.GetBool("force"); err != nil {
				clilog.GetFlag(err)
			} else if force {
				return connection.Client.ForceDeleteKit(ID)
			}
			return connection.Client.DeleteKit(ID)
		},
		func(params scaffolddelete.DataParameters) ([]multiselectlist.SelectableItem[string], error) {
			pkgs, err := scaffold.CollectToLimit(params.QueryOptions, connection.Client.ListKits)
			if err != nil {
				return nil, err
			}
			var items = make([]multiselectlist.SelectableItem[string], len(pkgs))
			for i, kit := range pkgs {
				items[i] = &listitem.Generic{
					Selected_:  false,
					ID_:        kit.ID,
					Name:       kit.Name,
					SecondLine: fmt.Sprintf("(%s) %s", kit.KitID, kit.Description),
				}
			}
			return items, nil
		}, scaffolddelete.Options{
			Use: "uninstall",
			Long: "Uninstall one or more installed or staged kits by their unique ID (not KitID), as shown by " +
				stylesheet.Path(true, "kits", "list") + ", or by selection.",
			Aliases: []string{"delete", "remove"},
			AddtlFlags: func() *pflag.FlagSet {
				fs := &pflag.FlagSet{}
				fs.Bool("force", false, "Delete the kit even if it has modified items.")
				return fs
			},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.KitRead, types.KitWrite},
				XPermissions: []types.Capability{types.KitWrite},
			},
			QueryOptionsFlags: scaffold.QOInclude{Everything: true},
		})
}

func install() action.Pair {
	return scaffoldselect.NewSelectAction("install a staged kit",
		"Install a kit that has been uploaded/staged, queuing it for full installation. "+
			"Takes the staged kit's unique ID (not KitID), as shown by "+stylesheet.Path(true, "kits", "list")+".",
		"kit",
		func(addtlFlags *pflag.FlagSet) ([]multiselectlist.SelectableItem[string], error) {
			all, err := addtlFlags.GetBool(scaffold.FlagNameAllData)
			clilog.GetFlag(err)
			ks, err := client.Collect(types.QueryOptions{All: all}, connection.Client.ListKits, -1)
			if err != nil {
				return nil, err
			}
			items := []multiselectlist.SelectableItem[string]{}
			for _, kit := range ks {
				if kit.Installed {
					continue
				}

				items = append(items, &listitem.Generic{
					ID_:        kit.ID,
					Name:       kit.Name,
					SecondLine: fmt.Sprintf("(Version: %v/Kit Version: %v) %s", kit.Version, kit.KitVersion, kit.Description),
				})
			}
			return items, nil
		},
		func(IDs []string, addtlFlags *pflag.FlagSet) (results []scaffold.Result, _ error) {
			overwriteExisting, err := addtlFlags.GetBool("overwrite-existing")
			clilog.GetFlag(err)
			allowUnsigned, err := addtlFlags.GetBool("allow-unsigned")
			clilog.GetFlag(err)
			itemLabels, err := addtlFlags.GetStringArray("item-label")
			clilog.GetFlag(err)
			kitLabels, err := addtlFlags.GetStringArray("kit-label")
			clilog.GetFlag(err)

			results = make([]scaffold.Result, len(IDs))
			for i, ID := range IDs {
				_, err := connection.Client.InstallKit(ID,
					types.KitInstallConfig{
						OverwriteExisting: overwriteExisting,
						AllowUnsigned:     allowUnsigned,
						Labels:            itemLabels,
						KitLabels:         kitLabels,
					},
				)
				if err != nil {
					results[i] = scaffold.Result{Output: "failed to install kit " + ID + ": " + err.Error()}
					continue
				}
				results[i] = scaffold.Result{
					Success: true,
					Output:  "installed kit " + ID,
				}
			}
			return results, nil
		},
		scaffoldselect.Options{
			Use: "install",
			AddtlFlags: func() *pflag.FlagSet {
				fs := &pflag.FlagSet{}
				fs.Bool(scaffold.FlagNameAllData, false, scaffold.FlagUsageAllData)
				fs.Bool("overwrite-existing", false, "Overwrite existing assets")
				fs.Bool("allow-unsigned", false, "Allow installation of unsigned kits")
				fs.StringArray("item-label", nil, "Label to apply to each item of each kit. "+
					"Each instance of --item-label will create exactly one item label; they will not be split on commas")
				fs.StringArray("kit-label", nil, "Label to apply to each kit. "+
					"Each instance of --kit-label will create exactly one kit label; they will not be split on commas")
				return fs
			},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.KitRead, types.KitWrite},
				XPermissions: []types.Capability{types.KitWrite},
			},
		},
	)
}

func upload() action.Pair {
	return scaffoldcreate.NewCreateAction("kit",
		map[string]scaffoldcreate.Field{
			"path": scaffoldcreate.FieldPath("kit", true),
		},
		func(fields map[string]scaffoldcreate.Field, fs *pflag.FlagSet) (id any, invalid string, err error) {
			ks, err := connection.Client.UploadKit(fields["path"].Provider.Get())
			if err != nil {
				return 0, "", err
			}
			return ks.Name + " (ID: " + ks.ID + ")", "", nil
		},
		scaffoldcreate.Options{
			Use:   "upload",
			Short: "upload a kit file",
			Long:  "Upload a kit file and stage it for installation.",
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.KitWrite},
				XPermissions: []types.Capability{types.KitWrite},
			},
		},
	)
}

func pull() action.Pair {
	return scaffoldselect.NewSelectAction(
		"pull a kit from a remote repository",
		"Pull a remote kit and stage it for installation in the local system. "+
			"Takes the remote kit's unique ID (not KitID), as shown by "+stylesheet.Path(true, "kits", "remotes")+".",
		"kit",
		func(addtlFlags *pflag.FlagSet) ([]multiselectlist.SelectableItem[string], error) {
			lr, err := connection.Client.ListRemoteKits(false, types.RemoteKitListQueryOptions{})
			if err != nil {
				return nil, err
			}
			items := make([]multiselectlist.SelectableItem[string], len(lr.Results))
			for i, m := range lr.Results {
				items[i] = &listitem.Generic{
					ID_:        m.ID,
					Name:       m.Name,
					SecondLine: m.Description,
				}
			}
			return items, nil
		},
		func(IDs []string, addtlFlags *pflag.FlagSet) (results []scaffold.Result, _ error) {
			results = make([]scaffold.Result, len(IDs))
			for i, ID := range IDs {
				ks, err := connection.Client.PullKit(ID)
				if err != nil {
					results[i] = scaffold.Result{Output: err.Error()}
					continue
				}
				results[i] = scaffold.Result{
					Success: true,
					Output:  fmt.Sprintf("staged kit %s (ID: %s / KitID: %s)", ks.Name, ks.ID, ks.KitID),
				}
			}
			return results, nil
		},
		scaffoldselect.Options{
			Use: "pull",
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.KitRead, types.KitWrite},
				XPermissions: []types.Capability{types.KitWrite},
			},
		})
}

const (
	buildFlagRebuild        string = "rebuild"
	buildFlagRepack         string = "repack"
	buildFlagAppendEmbedded string = "append-embedded"
)

// NOTE(rlandau): we don't have a great way to pass the QueryOptions into the SetArgs hooks in fields as fields has no way to access the current FlagSet.
// Until we rework scaffoldcreate+scaffoldedit, we are just going to assume admin mode is set.
func build() action.Pair {
	var priorKBR *types.KitBuildRequest // if --rebuild was set, this will point to the requested rebuild
	return scaffoldcreate.NewCreateAction("kit",
		map[string]scaffoldcreate.Field{
			"name": {
				Title:    "Name",
				Required: true,
				Flag:     scaffoldcreate.FlagConfig{Name: "name", Usage: "Name to use for the kit"},
				Order:    650,
				Provider: &scaffoldcreate.TextProvider{
					CustomSetArgs: func(m textinput.Model) textinput.Model {
						if priorKBR != nil {
							m.SetValue(priorKBR.Name)
						}
						return m
					},
				},
			},
			"kit ID": {
				Title:    "KitID",
				Required: true,
				Flag:     scaffoldcreate.FlagConfig{Name: "kit-id", Usage: "ID to use for the kit. Only letters, numbers, and '.' are allowed."},
				Order:    600,
				Provider: &scaffoldcreate.TextProvider{
					CustomSetArgs: func(m textinput.Model) textinput.Model {
						if priorKBR != nil {
							m.SetValue(priorKBR.KitID)
						}
						return m
					},
				},
			},
			"readme": {
				Title:    "README",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "readme", Usage: "Longform description of the new kit"},
				Order:    580,
				Provider: &scaffoldcreate.TextAreaProvider{
					CustomSetArgs: func(m textarea.Model) textarea.Model {
						if priorKBR != nil {
							m.SetValue(priorKBR.Readme)
						}
						return m
					},
				},
			},
			"kit version": {
				Title:        "Kit Version",
				Required:     false,
				Flag:         scaffoldcreate.FlagConfig{Name: "kit-version", Usage: "Initial version for the new kit. Defaults to 1."},
				DefaultValue: "1",
				Order:        560,
				Provider: &scaffoldcreate.NumberProvider{
					CustomSetArgs: func(m textinput.Model) textinput.Model {
						if priorKBR != nil {
							m.SetValue(strconv.FormatInt(int64(priorKBR.KitVersion), 10))
						}
						return m
					}},
			},
			"dashboards": {
				Title:    "Dashboards",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "dashboards", Usage: "Comma-separated list of dashboard IDs to include in the kit."},
				Order:    540,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Dashboards {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListDashboards, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch dashboards", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}

						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"templates": {
				Title:    "Templates",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "templates", Usage: "Comma-separated list of template IDs to include in the kit."},
				Order:    520,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Templates {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListTemplates, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch templates", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"actionables": {
				Title:    "Actionables",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "actionables", Usage: "Comma-separated list of actionable IDs to include in the kit."},
				Order:    500,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListActionables, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch actionables", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr)
					},
				},
				},
			},
			"flows": {
				Title:    "Flows",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "flows", Usage: "Comma-separated list of flow IDs to include in the kit."},
				Order:    480,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListFlows, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch flows", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr)
					},
				},
				},
			},
			"scheduled searches": {
				Title:    "Scheduled Searches",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "scheduled-searches", Usage: "Comma-separated list of scheduled search IDs to include in the kit."},
				Order:    460,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.ScheduledSearches {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListScheduledSearches, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch scheduled searches", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"resources": {
				Title:    "Resources",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "resources", Usage: "Comma-separated list of resource IDs to include in the kit."},
				Order:    440,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Resources {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListResources, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch resources", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"macros": {
				Title:    "Macros",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "macros", Usage: "Comma-separated list of macro IDs to include in the kit."},
				Order:    420,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Macros {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListMacros, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch macros", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"ax": {
				Title:    "AXs",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "axs", Usage: "Comma-separated list of extractor IDs to include in the kit."},
				Order:    400,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Extractors {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListExtractions, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch extractors", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"files": {
				Title:    "Files",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "files", Usage: "Comma-separated list of file IDs to include in the kit."},
				Order:    380,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Files {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListFiles, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch files", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"playbooks": {
				Title:    "Playbooks",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "playbooks", Usage: "Comma-separated list of playbook IDs to include in the kit."},
				Order:    360,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Playbooks {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListPlaybooks, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch playbooks", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"agents": {
				Title:    "Agents",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "agents", Usage: "Comma-separated list of AI agent IDs to include in the kit."},
				Order:    295,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Agents {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListAgents, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch agents", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"agent skills": {
				Title:    "Agent Skills",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "agent-skills", Usage: "Comma-separated list of agent skill IDs to include in the kit."},
				Order:    285,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.AgentSkills {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListAgentSkills, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch agent skills", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"saved queries": {
				Title:    "Saved Queries",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "saved-queries", Usage: "Comma-separated list of saved query IDs to include in the kit."},
				Order:    340,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.SavedQueries {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListSavedQueries, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch saved queries", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"alerts": {
				Title:    "Alerts",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "alerts", Usage: "Comma-separated list of alert IDs to include in the kit."},
				Order:    320,
				Provider: &scaffoldcreate.MSLProvider{Options: scaffoldcreate.MSLOptions{
					SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
						var preselections = map[string]bool{}
						if priorKBR != nil { // build preselections
							for _, x := range priorKBR.Alerts {
								preselections[x] = true
							}
						}
						lr, err := client.Collect(types.QueryOptions{All: true}, connection.Client.ListAlerts, -1)
						if err != nil {
							clilog.Writer.Warn("failed to fetch alert", scaffold.IdentifyCaller(), log.KVErr(err))
							return nil
						}
						return listitem.WrapAssets(lr, preselections)
					},
				},
				},
			},
			"embedded items": {
				Title:    "Embedded Items",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "embedded-items", Usage: "Path to directory of auxiliary items to embed in the kit."},
				Order:    300,
				Provider: &scaffoldcreate.PathProvider{
					Options: pathtextinput.Options{
						CustomTI: func() textinput.Model {
							ti := stylesheet.NewTI("", true)
							ti.Placeholder = "path/to/directory"
							return ti
						},
					},
				},
			},
			"recursive embed": {
				Title:    "Recur into Embedded Dir?",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "recursive-embed", Usage: "Should the --embedded-items directory recur into subdirectories?"},
				Order:    299,
				Provider: &scaffoldcreate.BoolProvider{},
			},
			"icon": {
				Title:    "Icon",
				Required: false,
				Flag:     scaffoldcreate.FlagConfig{Name: "kit-icon", Usage: "New kit's icon"},
				Order:    280,
				Provider: &scaffoldcreate.PathProvider{},
			},
			"local copy": {
				Title:    "Download Local Copy",
				Required: false,
				Flag: scaffoldcreate.FlagConfig{Name: "download", Usage: "Local path to download the new kit to after creation. " +
					"If given a directory, a new file will be created inside of it. " +
					"If given a path to a file that already exists, that file will be truncated unless --no-clobber is set"},
				Order:    260,
				Provider: &scaffoldcreate.PathProvider{},
			},
		},
		func(fields map[string]scaffoldcreate.Field, afs *pflag.FlagSet) (id any, invalid string, err error) {
			kitVersion, err := strconv.ParseInt(fields["kit version"].Provider.Get(), 10, 32)
			if err != nil {
				return 0, fmt.Sprint("failed to get kit version: ", err), nil
			}

			// if a path was given, use that as the icon.
			// if we are in rebuild and a path wasn't given, do not clobber the prior icon.
			var iconID types.Optional[string]
			if iconPath := strings.TrimSpace(fields["icon"].Provider.Get()); iconPath != "" {
				resp, err := connection.Client.CreateFile(types.File{
					Name:        "Kit Icon (" + fields["name"].Provider.Get() + ")",
					Description: "Icon for locally built kit " + fields["name"].Provider.Get() + " (KitID: " + fields["kit ID"].Provider.Get() + ")",
				})
				if err != nil {
					clilog.Writer.Error("failed to create icon as file", log.KVErr(err))
					return 0, "", err
				}
				resp, err = connection.Client.PopulateFileFromPath(resp.ID, iconPath)
				if err != nil {
					clilog.Writer.Error("failed to populate icon file", log.KVErr(err), log.KV("path", iconPath))
					return 0, "", err
				}
				clilog.Writer.Info("created icon as file", log.KV("ID", resp.ID), log.KV("path", iconPath))
				iconID = types.NewOptional(resp.ID)
			} else if priorKBR != nil && priorKBR.Icon != "" {
				iconID = types.NewOptional(priorKBR.Icon)
			}

			// collect items to embed
			recur, err := strconv.ParseBool(fields["recursive embed"].Provider.Get())
			if err != nil {
				clilog.Writer.Error("failed to parse bool provider", log.KVErr(err))
				return 0, "", clilog.ErrInternal{}
			}
			embed, err := collectEmbeddedItems(strings.TrimSpace(fields["embedded items"].Provider.Get()), recur)
			if err != nil {
				return 0, "", err
			}
			// check if the user wants us to append embeds or truncate
			if priorKBR != nil {
				appendEmbedded, err := afs.GetBool(buildFlagAppendEmbedded)
				clilog.GetFlag(err)
				if appendEmbedded {
					embed = append(embed, priorKBR.EmbeddedItems...)
				} else if len(embed) == 0 {
					embed = priorKBR.EmbeddedItems
				}
			}

			kbr := types.KitBuildInput{
				Name:              fields["name"].Provider.Get(),
				KitID:             fields["kit ID"].Provider.Get(),
				Readme:            fields["readme"].Provider.Get(),
				KitVersion:        int(kitVersion),
				Dashboards:        getSliceOrNil(fields["dashboards"].Provider.Get()),
				Templates:         getSliceOrNil(fields["templates"].Provider.Get()),
				Actionables:       getSliceOrNil(fields["actionables"].Provider.Get()),
				Flows:             getSliceOrNil(fields["flows"].Provider.Get()),
				ScheduledSearches: getSliceOrNil(fields["scheduled searches"].Provider.Get()),
				Resources:         getSliceOrNil(fields["resources"].Provider.Get()),
				Macros:            getSliceOrNil(fields["macros"].Provider.Get()),
				Extractors:        getSliceOrNil(fields["ax"].Provider.Get()),
				Files:             getSliceOrNil(fields["files"].Provider.Get()),
				Playbooks:         getSliceOrNil(fields["playbooks"].Provider.Get()),
				SavedQueries:      getSliceOrNil(fields["saved queries"].Provider.Get()),
				Alerts:            getSliceOrNil(fields["alerts"].Provider.Get()),
				Agents:            getSliceOrNil(fields["agents"].Provider.Get()),
				AgentSkills:       getSliceOrNil(fields["agent skills"].Provider.Get()),
				EmbeddedItems:     embed,
				Icon:              iconID,
			}
			// carry over the parts of a rebuild/repack that do not have fields of their own
			if priorKBR != nil {
				kbr.Description = types.NewOptional(priorKBR.Description)
				// Validate refuses pre-6.0 bounds, so drop them (and let MinVersion default) instead.
				// Stored KBRs use all zeroes for "no maximum"; the input expects it omitted instead.
				if priorKBR.MinVersion.Major >= 6 {
					kbr.MinVersion = priorKBR.MinVersion
				}
				if priorKBR.MaxVersion.Major >= 6 {
					kbr.MaxVersion.Set(priorKBR.MaxVersion)
				}
				if priorKBR.Banner != "" {
					kbr.Banner.Set(priorKBR.Banner)
				}
				if priorKBR.Cover != "" {
					kbr.Cover.Set(priorKBR.Cover)
				}
				kbr.ScheduledScripts = priorKBR.ScheduledScripts
				kbr.Dependencies = priorKBR.Dependencies
				kbr.ConfigMacros = priorKBR.ConfigMacros
				kbr.AutomationDeployRules = priorKBR.AutomationDeployRules
			}
			// the kit's images must be part of its file set
			for _, img := range []types.Optional[string]{kbr.Icon, kbr.Banner, kbr.Cover} {
				if id := img.Value(); id != "" && !slices.Contains(kbr.Files, id) {
					kbr.Files = append(kbr.Files, id)
				}
			}

			if err := kbr.Validate(); err != nil {
				return 0, "invalid build: " + err.Error(), nil
			}

			resp, err := connection.Client.BuildKit(kbr)
			if err != nil {
				return 0, "", err
			}

			if dlPath := strings.TrimSpace(fields["local copy"].Provider.Get()); dlPath != "" {
				clilog.Writer.Debug("downloading local copy of new kit", log.KV("path", dlPath))
				pth := dlPath
				fi, err := os.Stat(dlPath)
				if errors.Is(err, fs.ErrNotExist) {
					// perfect, we can just create this directly
				} else if err != nil {
					return 0, "", fmt.Errorf("failed to download local copy: %w", err)
				} else if fi.IsDir() { // create path under directory
					pth = filepath.Join(dlPath, kbr.Name+".kit")
				} else { // path already exists, points to a pre-existing file
					noClobber, err := afs.GetBool("no-clobber")
					clilog.GetFlag(err)
					if noClobber {
						return 0, dlPath + " already exists and --no-clobber was specified", nil
					}
				}

				f, err := os.Create(pth)
				if err != nil {
					clilog.Writer.Warn("failed to download local copy",
						log.KVErr(err),
						log.KV("stage", "create file"),
						log.KV("path", pth))
					return 0, err.Error(), nil
				}
				defer f.Close()

				// if a download path was specified, retrieve a local copy
				dlresp, err := connection.Client.KitDownloadRequest(resp.ID)
				if err != nil {
					clilog.Writer.Warn("failed to download local copy",
						log.KVErr(err),
						log.KV("stage", "issue dl request"),
						log.KV("kit ID", resp.ID))
					return 0, "", fmt.Errorf("failed to download local copy: %w", err)
				}
				defer dlresp.Body.Close()
				// DownloadRequest does not turn bad statuses into errors
				if dlresp.StatusCode != http.StatusOK {
					clilog.Writer.Warn("failed to download local copy",
						log.KV("stage", "issue dl request"),
						log.KV("status", dlresp.Status),
						log.KV("kit ID", resp.ID))
					f.Close()
					os.Remove(pth) // don't leave an empty file in place of the kit
					return 0, "", fmt.Errorf("failed to download local copy: %v", dlresp.Status)
				}
				if _, err := io.Copy(f, dlresp.Body); err != nil {
					clilog.Writer.Warn("failed to download local copy",
						log.KVErr(err),
						log.KV("stage", "write to file"),
						log.KV("path", pth),
						log.KV("kit ID", resp.ID))
					return 0, "", err
				}
				return fmt.Sprintf("created new kit %s (ID: %v/KitID: %v/Version: %v) and downloaded local copy to %s",
					kbr.Name, resp.ID, kbr.KitID, kbr.KitVersion, pth), "", nil
			}

			return fmt.Sprintf("created new kit %s (ID: %v/KitID: %v/Version: %v)", kbr.Name, resp.ID, kbr.KitID, kbr.KitVersion), "", nil
		},
		scaffoldcreate.Options{
			Use: "build",
			Example: "build --kit-id=com.me.mykit --name=mykit " +
				"--dashboards=dashboard-one-two-three-four,dashboard-yi-er-san-si " +
				"--kit-icon=/home/me/icon.png " +
				"--download=/home/me/Downloads/",
			Aliases: []string{"pack", "create", "new"},
			AddtlFlags: func() *pflag.FlagSet {
				fs := &pflag.FlagSet{}
				fs.Bool("no-clobber", false, "Do not truncate files with matching names. Instead, return an error.")
				fs.String(buildFlagRebuild, "", "Instead of composing a kit from scratch, re-execute the newest build request for the given Kit ID. "+
					"As embedded items cannot be selected individually, providing a new path (interactively or "+
					"via --embedded-items) will clobber (or append to, if --"+buildFlagAppendEmbedded+" is given) existing embedded items.")
				fs.Bool(buildFlagAppendEmbedded, false, "Only applies when --"+buildFlagRebuild+" or --"+buildFlagRepack+" are specified. "+
					"If embedded items are specified, they will be appended to the current set instead of clobbering it.")
				fs.String(buildFlagRepack, "", "Instead of composing a kit from scratch, build a kit based off an installed or staged kit, "+
					"by its ID (not KitID) as shown by "+stylesheet.Path(true, "kits", "list")+". "+
					"As embedded items cannot be selected individually, providing a path (interactively or "+
					"via --embedded-items) will clobber (or append to, if --"+buildFlagAppendEmbedded+" is given) existing embedded items.\n"+
					"Mutually exclusive with "+buildFlagRebuild)
				return fs
			},
			Requirements: annotations.Requirements{
				// we need list permissions on basically everything when in interactive mode
				IPermissions: []types.Capability{types.KitBuild,
					types.DashboardRead, types.TemplateRead, types.ActionableRead,
					types.ScheduleRead, types.ResourceRead, types.MacroRead,
					types.ExtractorRead, types.FileRead, types.PlaybookRead,
					types.SavedQueryRead, types.AlertRead},
				XPermissions: []types.Capability{types.KitBuild},
			},
			ValidateArgs: func(fs *pflag.FlagSet) (invalid string, err error) {
				// ensure we clobber any prior rebuild/repack request
				priorKBR = nil

				// check for rebuild or repack
				rebuild, err := fs.GetString(buildFlagRebuild)
				clilog.GetFlag(err)
				repack, err := fs.GetString(buildFlagRepack)
				clilog.GetFlag(err)
				if rebuild != "" && repack != "" {
					return ft.MutuallyExclusive("--"+buildFlagRebuild, "--"+buildFlagRepack), nil
				} else if rebuild != "" {
					// every build stores its own request, so rebuild from the newest
					lr, err := client.Collect(types.QueryOptions{
						Filters:        []types.Filter{{Key: "KitID", Operation: "=", Values: []any{rebuild}}},
						OrderBy:        "CreatedAt",
						OrderDirection: "desc",
						Limit:          1,
					}, connection.Client.ListKitBuildHistory, 1)
					if err != nil {
						return "", err
					}
					if len(lr) < 1 {
						return "failed to find any build requests for kitID '" + rebuild + "'", nil
					}
					priorKBR = &lr[0]
				} else if repack != "" {
					lr, err := client.Collect(types.QueryOptions{
						Filters: []types.Filter{{Key: "ID", Operation: "=", Values: []any{repack}}},
					}, connection.Client.ListKits, -1)
					if err != nil {
						return "", err
					}
					if len(lr) < 1 {
						return "failed to find an installed or staged kit with ID '" + repack + "'", nil
					}
					from := lr[0]
					// generate a build request from the named kit
					priorKBR = &types.KitBuildRequest{
						CommonFields: from.CommonFields,
						KitID:        from.KitID,
						Readme:       from.Readme,
						KitVersion:   from.KitVersion,
						MinVersion:   from.MinVersion,
						MaxVersion:   from.MaxVersion,
						Icon:         from.Icon,
						Banner:       from.Banner,
						Cover:        from.Cover,
						Dependencies: from.Dependencies,
					}
					for _, cm := range from.ConfigMacros {
						priorKBR.ConfigMacros = append(priorKBR.ConfigMacros, cm.KitConfigMacroCreate)
					}

					for _, item := range from.Items {
						switch item.Type {
						case types.KitAssetDashboard:
							priorKBR.Dashboards = append(priorKBR.Dashboards, item.ID)
						case types.KitAssetTemplate:
							priorKBR.Templates = append(priorKBR.Templates, item.ID)
						case types.KitAssetActionable:
							priorKBR.Actionables = append(priorKBR.Actionables, item.ID)
						case types.KitAssetResource:
							priorKBR.Resources = append(priorKBR.Resources, item.ID)
						case types.KitAssetScheduledSearch:
							priorKBR.ScheduledSearches = append(priorKBR.ScheduledSearches, item.ID)
						case types.KitAssetScheduledScript:
							priorKBR.ScheduledScripts = append(priorKBR.ScheduledScripts, item.ID)
						case types.KitAssetFlow:
							priorKBR.Flows = append(priorKBR.Flows, item.ID)
						case types.KitAssetMacro:
							priorKBR.Macros = append(priorKBR.Macros, item.ID)
						case types.KitAssetAX:
							priorKBR.Extractors = append(priorKBR.Extractors, item.ID)
						case types.KitAssetFile:
							priorKBR.Files = append(priorKBR.Files, item.ID)
						case types.KitAssetSavedQuery:
							priorKBR.SavedQueries = append(priorKBR.SavedQueries, item.ID)
						case types.KitAssetPlaybook:
							priorKBR.Playbooks = append(priorKBR.Playbooks, item.ID)
						case types.KitAssetAlert:
							priorKBR.Alerts = append(priorKBR.Alerts, item.ID)
						case types.KitAssetAgent:
							priorKBR.Agents = append(priorKBR.Agents, item.ID)
						case types.KitAssetAgentSkill:
							priorKBR.AgentSkills = append(priorKBR.AgentSkills, item.ID)
						/*case types.KitAssetExternal: // external is unused
						priorKBR.EmbeddedItems = append(priorKBR.EmbeddedItems, types.KitEmbeddedItem{})*/
						case types.KitAssetLicense:
							priorKBR.EmbeddedItems = append(priorKBR.EmbeddedItems, types.KitEmbeddedItem{
								KitItem: types.KitItem{},
								Content: []byte(item.LicenseText),
							})
						default:
							clilog.Writer.Warn("unknown kit item type", log.KV("type", item.Type), log.KV("item ID", item.ID), scaffold.IdentifyCaller())
						}
					}
				}
				return "", nil
			},
			IDIsSuccessMessage: true,
		},
	)
}

func getSliceOrNil(g string) []string {
	var IDs []string
	for id := range strings.SplitSeq(g, ",") {
		id = strings.TrimSpace(id)
		if id != "" {
			IDs = append(IDs, id)
		}
	}
	return IDs
}

func collectEmbeddedItems(dirPath string, recur bool) ([]types.KitEmbeddedItem, error) {
	if dirPath == "" {
		return nil, nil
	} else if fi, err := os.Stat(dirPath); err != nil {
		return nil, err
	} else if !fi.IsDir() {
		return nil, errors.New("collection path must be a directory")
	}
	dir, err := os.ReadDir(dirPath)
	if err != nil {
		clilog.Writer.Warn("failed to read embed directory", log.KVErr(err))
		return nil, err
	}
	items := []types.KitEmbeddedItem{}
	for _, entry := range dir {
		if !entry.IsDir() {
			content, err := os.ReadFile(filepath.Join(dirPath, entry.Name()))
			if err != nil {
				return nil, err
			}
			items = append(items, types.KitEmbeddedItem{
				Name:    filepath.Base(entry.Name()),
				Type:    types.KitAssetFile,
				Content: content,
			})
		} else if recur {
			if sub, err := collectEmbeddedItems(filepath.Join(dirPath, entry.Name()), recur); err != nil {
				return nil, err
			} else if len(sub) > 0 {
				items = append(items, sub...)
			}
		}
	}
	return items, nil
}

func buildRequests() action.Pair {
	return scaffoldlist.NewListAction(
		"list kit build requests",
		"Display details about prior kit builds, including their KitID so a rebuild request can be issued to "+stylesheet.Path(true, "kits", "build")+".",
		types.KitBuildRequest{},
		func(addtlFlags *pflag.FlagSet, params scaffoldlist.DataParameters) ([]types.KitBuildRequest, error) {
			return scaffold.CollectToLimit(params.QueryOptions, connection.Client.ListKitBuildHistory)
		},
		nil,
		scaffoldlist.Options{
			Use:     "build-requests",
			Aliases: []string{"list-build-requests", "list-builds", "build-request"},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.KitBuild},
				XPermissions: []types.Capability{types.KitBuild},
			},
			DefaultColumns:    []string{"CommonFields.ID", "KitID", "KitVersion", "CommonFields.CreatedAt"},
			QueryOptionsFlags: scaffold.QOInclude{Everything: true},
		})
}

func remote() action.Pair {
	return scaffoldlist.NewListAction("list remote kits", "List kits available in the configured remote repository.",
		types.KitMetadata{},
		func(fs *pflag.FlagSet, params scaffoldlist.DataParameters) ([]types.KitMetadata, error) {
			lr, err := connection.Client.ListRemoteKits(params.QueryOptions.All, types.RemoteKitListQueryOptions{})
			return lr.Results, err
		},
		nil,
		scaffoldlist.Options{
			Use:     "remotes",
			Aliases: []string{"list-remotes", "remote", "list-remote"},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.KitRead},
				XPermissions: []types.Capability{types.KitRead},
			},
			DefaultColumns: []string{"ID", "KitID", "Name", "Description", "Version"},
			QueryOptionsFlags: scaffold.QOOmit{
				AllData:        false,
				IncludeDeleted: true,
				Limit:          true,
			},
		})
}

func download() action.Pair {
	return scaffoldselect.NewSelectAction(
		"download a kit to a local directory",
		"Download a kit, remote or on the connected Gravwell system, into a local directory",
		"kit ID",
		func(addtlFlags *pflag.FlagSet) ([]multiselectlist.SelectableItem[string], error) {
			lrLocal, err := client.Collect(types.QueryOptions{}, connection.Client.ListKits, -1)
			if err != nil {
				clilog.Writer.Warn("failed to list local kits", log.KVErr(err))
			}
			lrRemote, err := connection.Client.ListRemoteKits(false, types.RemoteKitListQueryOptions{})
			if err != nil {
				clilog.Writer.Warn("failed to list remote kits", log.KVErr(err))
			}
			if len(lrLocal) < 1 && len(lrRemote.Results) < 1 {
				return nil, errors.New("both local and remote kits failed to return any results")
			}
			items := make([]multiselectlist.SelectableItem[string], len(lrLocal)+len(lrRemote.Results))
			for i, k := range lrLocal {
				items[i] = &listitem.Generic{
					ID_:        k.ID,
					Name:       k.Name,
					SecondLine: "(local) " + k.Description,
				}
			}
			for i, k := range lrRemote.Results {
				items[i+len(lrLocal)] = &listitem.Generic{
					ID_:        k.ID,
					Name:       k.Name,
					SecondLine: "(remote) " + k.Description,
				}
			}
			return items, nil
		},
		func(UUIDs []string, addtlFlags *pflag.FlagSet) (results []scaffold.Result, _ error) {
			noClobber, err := addtlFlags.GetBool("no-clobber")
			clilog.GetFlag(err)
			// root ourselves
			var root *os.Root
			dir, err := addtlFlags.GetString(ft.DirName)
			clilog.GetFlag(err)
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, err
			} else if root, err = os.OpenRoot(dir); err != nil {
				return nil, err
			}
			results = make([]scaffold.Result, len(UUIDs))
			for i, UUID := range UUIDs {
				results[i], err = downloadKit(UUID, dir, root, noClobber)
				if err != nil {
					return nil, err
				}
			}
			return results, nil
		},
		scaffoldselect.Options{
			Use: "download",
			AddtlFlags: func() *pflag.FlagSet {
				fs := &pflag.FlagSet{}
				fs.String(ft.DirName, ".", ft.DirUsagePrefix+"place downloaded kits. Creates the directory if necessary.")
				fs.Bool("no-clobber", false, "do not truncate files with matching names. Instead, return an error.")
				return fs
			},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.KitRead},
				XPermissions: []types.Capability{types.KitRead},
			}})
}

// helper function for download()
func downloadKit(ID string, outputDir string, root *os.Root, noClobber bool) (res scaffold.Result, _ error) {
	resp, err := connection.Client.KitDownloadRequest(ID)
	if err != nil {
		if phrases.IsNotFoundErr(err) {
			res.Output = phrases.ErrUnknownIdentifier(ID, "kit ID").Error()
		} else {
			res.Output = err.Error()
		}
		return res, nil
	} else if resp == nil { // this should never pop, but just to be safe...
		clilog.Writer.Error("Something is horribly broken: KitDownloadRequest returned a nil error and a nil response!",
			log.KV("kit ID", ID))
		return scaffold.Result{}, clilog.ErrInternal{}
	}
	defer resp.Body.Close()
	fileName := ID + ".kit"
	filePath := path.Join(outputDir, fileName)
	// if the file exists and noClobber was specified return an error for this ID
	if _, err := root.Stat(fileName); !errors.Is(err, fs.ErrNotExist) && noClobber {
		res.Output = filePath + " already exists and --no-clobber was specified"
		return res, nil
	}
	f, err := root.Create(fileName)
	if err != nil {
		res.Output = err.Error()
		return res, nil
	}
	defer f.Close()
	copied, err := io.Copy(f, resp.Body)
	if err != nil {
		clilog.Writer.Warn("failed to copy to kit data to file", log.KVErr(err))
		res.Output = err.Error()
		return res, nil
	}
	return scaffold.Result{
		Output:  fmt.Sprintf("downloaded kit %s to %s (%d bytes written)", ID, filePath, copied),
		Success: true,
	}, nil
}
