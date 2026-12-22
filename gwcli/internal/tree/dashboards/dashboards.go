/*************************************************************************
 * Copyright 2024 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

// Package dashboards contains actions for interacting with web gui dashboards
package dashboards

import (
	"fmt"

	"github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/multiselectlist"
	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/annotations"
	"github.com/gravwell/gravwell/v4/gwcli/internal/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/listitem"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffolddelete"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldlist"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldselect"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/treeutils"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func NewNav() *cobra.Command {
	const (
		use   string = "dashboards"
		short string = "manage your dashboards"
		long  string = "Manage and view your available web dashboards." +
			"Dashboards are not usable from the CLI, but can be altered."
	)

	var aliases = []string{"dashboard", "dash"}
	return treeutils.GenerateNav(use, short, long,
		[]*cobra.Command{},
		[]action.Pair{
			listAction(),
			delete(),
			clone(),
		}, treeutils.NodeOptions{CommandAliases: aliases})
}

func listAction() action.Pair {
	return scaffoldlist.NewListAction("list dashboards", "list dashboards available to you and the system",
		types.Dashboard{}, func(_ *pflag.FlagSet, params scaffoldlist.DataParameters) ([]types.Dashboard, error) {
			return scaffold.CollectToLimit(params.QueryOptions, connection.Client.ListDashboards)
		},
		nil,
		scaffoldlist.Options{
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.DashboardRead},
				XPermissions: []types.Capability{types.DashboardRead},
			},
			DefaultColumns: []string{
				"CommonFields.ID",
				"CommonFields.Name",
				"CommonFields.Description",
			}})
}

func delete() action.Pair {
	return scaffolddelete.NewDeleteAction("dashboard",
		func(dryrun bool, id string, _ *pflag.FlagSet) error {
			if dryrun {
				_, err := connection.Client.GetDashboard(id)
				return err
			}
			return connection.Client.DeleteDashboard(id)
		},
		func(params scaffolddelete.DataParameters) ([]multiselectlist.SelectableItem[string], error) {
			lr, err := scaffold.CollectToLimit(params.QueryOptions, connection.Client.ListDashboards)
			if err != nil {
				return nil, err
			}
			return listitem.WrapAssets(lr), nil
		},
		scaffolddelete.Options{
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.DashboardRead, types.DashboardWrite},
				XPermissions: []types.Capability{types.DashboardWrite},
			},
			QueryOptionsFlags: scaffold.QOInclude{Everything: true}},
	)
}

func clone() action.Pair {
	return scaffoldselect.NewSelectAction("clone dashboards", "create a copy of one or many dashboards.",
		"dashboard",
		func(_ *pflag.FlagSet) ([]multiselectlist.SelectableItem[string], error) {
			dlr, err := client.Collect(types.QueryOptions{}, connection.Client.ListDashboards, -1)
			if err != nil {
				return nil, err
			}
			return listitem.WrapAssets(dlr), nil
		},
		func(IDs []string, addtlFlags *pflag.FlagSet) (results []scaffold.Result, _ error) {
			results = make([]scaffold.Result, len(IDs))
			for i, id := range IDs {
				cur, err := connection.Client.GetDashboard(id)
				if err != nil {
					results[i] = scaffold.Result{
						Output:  fmt.Sprintf("failed to clone dashboard %s: %v", id, err),
						Success: false,
					}
					continue
				}
				dc := cur.ToCreate()
				// let the server assign a fresh ID and make the caller the owner of the copy
				dc.ID, dc.OwnerID = "", 0
				new, err := connection.Client.CreateDashboard(dc)
				if err != nil {
					results[i] = scaffold.Result{
						Output:  fmt.Sprintf("failed to clone dashboard %s: %v", id, err),
						Success: false,
					}
					continue
				}
				results[i] = scaffold.Result{
					Output:  "cloned dashboard " + cur.Name + " into dashboard " + new.Name,
					Success: true,
				}
			}
			return results, nil
		},
		scaffoldselect.Options{
			Use: "clone",
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.DashboardWrite, types.DashboardRead},
				XPermissions: []types.Capability{types.DashboardWrite, types.DashboardRead},
			},
		})
}
