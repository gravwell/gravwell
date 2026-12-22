/*************************************************************************
 * Copyright 2024 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

// Package saved provides actions for interacting with saved queries.
package saved

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/multiselectlist"
	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/annotations"
	"github.com/gravwell/gravwell/v4/gwcli/internal/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/listitem"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/phrases"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldcreate"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffolddelete"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldedit"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldlist"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/treeutils"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func NewSavedNav() *cobra.Command {
	var aliases = []string{"library", "searchlibrary"}
	return treeutils.GenerateNav("saved", "manage saved queries", "Saved queries are stored queries that can be retrieved and reused.", []*cobra.Command{},
		[]action.Pair{
			listAction(),
			create(),
			delete(),
			edit(),
			show(),
		}, treeutils.NodeOptions{CommandAliases: aliases})
}

func listAction() action.Pair {
	return scaffoldlist.NewListAction("list your saved queries", "Lists all saved queries associated to your user",
		types.SavedQuery{}, func(fs *pflag.FlagSet, param scaffoldlist.DataParameters) ([]types.SavedQuery, error) {
			return scaffold.CollectToLimit(param.QueryOptions, connection.Client.ListSavedQueries)
		},
		nil,
		scaffoldlist.Options{
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.SavedQueryRead},
				XPermissions: []types.Capability{types.SavedQueryRead},
			},
			DefaultColumns: []string{"CommonFields.ID", "CommonFields.Name", "CommonFields.Description", "Query"},
		})
}

func create() action.Pair {
	fields := map[string]scaffoldcreate.Field{
		"name": scaffoldcreate.FieldName("saved query"),
		"desc": scaffoldcreate.FieldDescription("saved query"),
		"query": {
			Required: true,
			Title:    "query",
			Flag:     scaffoldcreate.FlagConfig{Name: "query", Usage: "the query to save"},
			Provider: &scaffoldcreate.TextProvider{},
			Order:    80,
		},
	}

	return scaffoldcreate.NewCreateAction("saved query", fields,
		func(cfg map[string]scaffoldcreate.Field, _ *pflag.FlagSet) (any, string, error) {
			sq := types.SavedQuery{
				Name:        cfg["name"].Provider.Get(),
				Description: cfg["desc"].Provider.Get(),
				Query:       cfg["query"].Provider.Get()}

			result, err := connection.Client.CreateSavedQuery(sq)
			return result.ID, "", err
		}, scaffoldcreate.Options{
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.SavedQueryWrite},
				XPermissions: []types.Capability{types.SavedQueryWrite},
			}})
}

func edit() action.Pair {
	cfg := scaffoldedit.Config{
		"name":        scaffoldedit.FieldName("saved query"),
		"description": scaffoldedit.FieldDescription("saved query"),
		"query": &scaffoldedit.Field{
			Required: true,
			Title:    "query",
			Usage:    "the query to save",
			FlagName: "query",
			Order:    80,
		},
	}

	funcs := scaffoldedit.SubroutineSet[string, types.SavedQuery]{
		SelectSub: func(id string) (item types.SavedQuery, err error) {
			return connection.Client.GetSavedQuery(id)
		},
		FetchSub: func() ([]types.SavedQuery, error) {
			return client.Collect(types.QueryOptions{}, connection.Client.ListSavedQueries, -1)
		},
		GetFieldSub: func(item types.SavedQuery, fieldKey string) (string, error) {
			switch fieldKey {
			case "name":
				return item.Name, nil
			case "description":
				return item.Description, nil
			case "query":
				return item.Query, nil
			}
			return "", fmt.Errorf("unknown field key: %v", fieldKey)
		},
		SetFieldSub: func(item *types.SavedQuery, fieldKey, val string) (string, error) {
			switch fieldKey {
			case "name":
				item.Name = val
			case "description":
				item.Description = val
			case "query":
				item.Query = val
			default:
				return "", fmt.Errorf("unknown field key: %v", fieldKey)
			}
			return "", nil
		},
		GetTitleSub: func(item types.SavedQuery) string {
			return item.Name
		},
		GetDescriptionSub: func(item types.SavedQuery) string {
			return fmt.Sprintf("%s\nQuery: %s", item.Description, item.Query)
		},
		UpdateSub: func(data *types.SavedQuery) (identifier string, err error) {
			result, err := connection.Client.UpdateSavedQuery(data.ID, data.ToPatch())
			return result.Name, err
		},
	}

	return scaffoldedit.NewEditAction("saved query", "saved queries", cfg, funcs,
		scaffoldedit.Options{
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.SavedQueryRead, types.SavedQueryWrite},
				XPermissions: []types.Capability{types.SavedQueryRead, types.SavedQueryWrite},
			}})
}

func delete() action.Pair {
	return scaffolddelete.NewDeleteAction("saved query",
		func(dryrun bool, id string, _ *pflag.FlagSet) error {
			if dryrun {
				_, err := connection.Client.GetSavedQuery(id)
				return err
			}
			return connection.Client.DeleteSavedQuery(id)
		},
		func(params scaffolddelete.DataParameters) ([]multiselectlist.SelectableItem[string], error) {
			lr, err := scaffold.CollectToLimit(params.QueryOptions, connection.Client.ListSavedQueries)
			if err != nil {
				return nil, err
			}

			return listitem.WrapAssets(lr), nil
		}, scaffolddelete.Options{
			QueryOptionsFlags: scaffold.QOInclude{Everything: true},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.SavedQueryRead, types.SavedQueryWrite},
				XPermissions: []types.Capability{types.SavedQueryWrite},
			},
		})
}

func show() action.Pair {
	return scaffold.NewBasicAction("show", "display a saved query",
		"Display the full details of a saved query by its ID.",
		func(fs *pflag.FlagSet) (_ []scaffold.Result, addtlCmds tea.Cmd) {
			id := fs.Arg(0)
			sq, err := connection.Client.GetSavedQuery(id)
			if err != nil {
				return []scaffold.Result{{Output: err.Error()}}, nil
			}
			return []scaffold.Result{{Output: fmt.Sprintf("Name:        %s\nDescription: %s\nQuery:       %s",
				sq.Name, sq.Description, sq.Query), Success: true}}, nil
		},
		scaffold.BasicOptions{
			Aliases: []string{"print", "get"},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.SavedQueryRead},
				XPermissions: []types.Capability{types.SavedQueryRead},
			},
			ValidateArgs: func(fs *pflag.FlagSet) (invalid string, err error) {
				if fs.NArg() != 1 {
					return phrases.Exactly1ArgRequired("saved query ID"), nil
				}
				return "", nil
			},
		})
}
