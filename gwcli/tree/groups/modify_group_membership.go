/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package groups

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/gwcli/action"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/confirmation"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/multiselectlist"
	"github.com/gravwell/gravwell/v4/gwcli/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/annotations"
	"github.com/gravwell/gravwell/v4/gwcli/internal/listitem"
	"github.com/gravwell/gravwell/v4/gwcli/mother"
	"github.com/gravwell/gravwell/v4/gwcli/stylesheet"
	ft "github.com/gravwell/gravwell/v4/gwcli/stylesheet/flagtext"
	"github.com/gravwell/gravwell/v4/gwcli/utilities/scaffold"
	"github.com/gravwell/gravwell/v4/gwcli/utilities/treeutils"
	"github.com/gravwell/gravwell/v4/ingest/log"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const heightBuffer = 8

type stage uint

const (
	stgUsers        stage = iota // select users
	stgGroups                    // select groups
	stgConfirmation              // confirm and submit changes
	stgDone                      // job's done
)

type membershipChanges struct {
	users  multiselectlist.Model[int32]
	groups multiselectlist.Model[int32]

	stage stage

	// selects are set when leaving the group stage.
	selectedUIDs []int32
	selectedGIDs []int32

	confirm confirmation.Model

	fs *pflag.FlagSet

	add bool // not add == remove
}

// modGroupUsers generates an action suitable for either adding or removing users from a collection of groups.
// It powers both associate and disassociate.
func modGroupUsers(use, short, long string, aliases []string, add bool) action.Pair {
	pair := action.NewPair(treeutils.GenerateAction(use, short, long,
		func(c *cobra.Command, args []string) error {
			x, err := c.Flags().GetBool(ft.NoInteractive.Name())
			if err != nil {
				clilog.GetFlag(err)
			}

			givenUIDs, err := c.Flags().GetUintSlice("uid")
			if err != nil {
				clilog.GetFlag(err)
			}
			givenGIDs, err := c.Flags().GetUintSlice("gid")
			if err != nil {
				clilog.GetFlag(err)
			}
			if len(givenUIDs) < 1 || len(givenGIDs) < 1 {
				if x { // if we are in no-interactive, this is fatal
					return errors.New("you must specify at least one group (--gid) and at least one user (--uid)")
				}
				return mother.Spawn(c.Root(), c, args)
			}
			if add {
				clilog.Writer.Info("Autonomously adding users to groups", log.KV("UIDs", givenUIDs), log.KV("GIDs", givenGIDs))
			} else {
				clilog.Writer.Info("Autonomously removing users from groups", log.KV("UIDs", givenUIDs), log.KV("GIDs", givenGIDs))
			}

			// validate IDs so we can fast fail
			validGIDs, validUIDs := make([]int32, len(givenGIDs)), make([]int32, len(givenUIDs))
			for i, gid := range givenGIDs {
				if gid > math.MaxInt32 {
					return errors.New("Group IDs must satisfy 0 < gid <=" + strconv.FormatInt(math.MaxInt32, 10))
				}
				validGIDs[i] = int32(gid)
			}
			for i, uid := range givenUIDs {
				if uid > math.MaxInt32 {
					return errors.New("User IDs must satisfy 0 < uid <=" + strconv.FormatInt(math.MaxInt32, 10))
				}
				validUIDs[i] = int32(uid)
			}

			results, failures := changeMembership(add, validUIDs, validGIDs)
			for _, res := range results {
				if res.Success {
					fmt.Fprintln(c.OutOrStdout(), res.Output)
				} else {
					fmt.Fprintln(c.ErrOrStderr(), res.Output)
				}
			}

			// any failed pair fails the command, so scripts don't mistake a partial change for a full one
			return scaffold.ResultsError(failures, uint(len(results)))
		}, treeutils.GenerateActionOptions{
			CommandAliases: aliases,
			// modifying group membership is currently restricted to admins, matching admin.go's pattern
			Requirements: annotations.Requirements{UserIsAdmin: true}}),
		newMembershipChangesInteractive(add))

	pair.Action.Flags().AddFlagSet(membershipFlagset(add))
	return pair
}

// changeMembership adds/removes each user to/from each group.
// Extracted to ensure uniformity across interactivity states.
func changeMembership(add bool, uids, gids []int32) (results []scaffold.Result, failures uint) {
	results = make([]scaffold.Result, 0, len(uids)*len(gids))
	for _, gid := range gids {
		for _, uid := range uids {
			var res scaffold.Result
			if add {
				if err := connection.Client.AddUserToGroup(uid, gid); err != nil {
					res.Output = fmt.Sprintf("Failed to add user ID %d to group %d: %v", uid, gid, err)
				} else {
					// the user may have already been a part of this group, but we can't tell so.... Job's done.
					res = scaffold.Result{Output: fmt.Sprintf("Added user ID %d to group %d", uid, gid), Success: true}
				}
			} else {
				err := connection.Client.DeleteUserFromGroup(uid, gid)
				switch {
				case errors.Is(err, client.ErrNotFound):
					// the backend 404s when the user is not in the group (or does not exist),
					// which is the end state we want anyways
					res = scaffold.Result{Output: fmt.Sprintf("User ID %d is not in group %d", uid, gid), Success: true}
				case err != nil:
					res.Output = fmt.Sprintf("Failed to remove user ID %d from group %d: %v", uid, gid, err)
				default:
					res = scaffold.Result{Output: fmt.Sprintf("Removed user ID %d from group %d", uid, gid), Success: true}
				}
			}
			if !res.Success {
				failures++
			}
			results = append(results, res)
		}
	}
	return results, failures
}

func newMembershipChangesInteractive(add bool) *membershipChanges {
	m := &membershipChanges{
		confirm: confirmation.Model{},
		add:     add,
	}
	m.Reset()
	m.fs = membershipFlagset(m.add)
	return m
}

func membershipFlagset(add bool) *pflag.FlagSet {
	fs := &pflag.FlagSet{}
	if add {
		fs.UintSlice("uid", nil, "ID of users to insert into each group")
		fs.UintSlice("gid", nil, "ID of groups into which to each user should be inserted")
	} else {
		fs.UintSlice("uid", nil, "ID of users to remove from each group")
		fs.UintSlice("gid", nil, "ID of groups from which users should be subtracted")
	}

	return fs
}

func (m *membershipChanges) SetArgs(parentFS *pflag.FlagSet, tokens []string, width, height int) (
	invalid string, onStart tea.Cmd, err error) {

	// TODO we need to check for flags for preselections!

	// build each list from the set of users and groups
	glr, err := client.Collect(types.QueryOptions{}, connection.Client.ListGroups, -1)
	if err != nil {
		return "", nil, err
	} else if len(glr) < 1 {
		return "", nil, errors.New("no groups available. Please create one before attempting to change its users")
	}
	ulr, err := client.Collect(types.QueryOptions{}, connection.Client.ListUsers, -1)
	if err != nil {
		return "", nil, err
	} else if len(ulr) < 1 {
		clilog.Writer.Warn("membershipChanges made it to SetArgs with zero users!", scaffold.IdentifyCaller())
		return "", nil, errors.New("I don't know how you managed to get here with zero users, but you have no users to modify the group membership of")
	}

	// build the user list
	userItems := make([]multiselectlist.SelectableItem[int32], len(ulr))
	GIDToUIDs := make(map[int32][]int32) // inverse user -> groups mapping so we don't have to hit the backend again
	{
		var grpIDssb strings.Builder // reused each cycle
		for i, user := range ulr {
			grpIDssb.Reset()
			for _, grp := range user.Groups {
				fmt.Fprint(&grpIDssb, grp.ID, " ")
				GIDToUIDs[grp.ID] = append(GIDToUIDs[grp.ID], user.ID)
			}

			var desc = "(no groups)"
			if gids := strings.TrimSpace(grpIDssb.String()); gids != "" {
				desc = fmt.Sprintf("Groups: %v", gids)
			}

			ui := listitem.NewUserItem(user, false) // TODO selected
			ui.DescriptionOverride = desc

			userItems[i] = ui
		}
	}
	m.users = multiselectlist.New(userItems, width, max(0, height-heightBuffer), multiselectlist.Options{})
	m.users.SetShowStatusBar(true) // TODO set status message styling
	m.users.StatusMessageLifetime = stylesheet.StatusMessageLifetime
	m.users.Title = "Users"

	// build the group list
	groupItems := make([]multiselectlist.SelectableItem[int32], len(glr))
	{
		for i, grp := range glr {
			desc := "(no users)"
			uids := GIDToUIDs[grp.ID]
			if len(uids) > 0 {
				desc = fmt.Sprintf("(Member UIDs: %v)", uids)
			}

			gi := listitem.NewGroupItem(grp, false) // TODO selected
			gi.DescriptionOverride = desc

			groupItems[i] = gi
		}
	}
	m.groups = multiselectlist.New(groupItems, width, max(0, height-heightBuffer), multiselectlist.Options{})
	m.groups.SetShowStatusBar(true) // TODO set status message styling
	m.groups.StatusMessageLifetime = stylesheet.StatusMessageLifetime
	m.groups.Title = "Groups"

	m.confirm.Init([]string{"user selection", "group selection"}, uint(width), uint(height))
	return "", nil, nil
}

func (m *membershipChanges) Update(msg tea.Msg) tea.Cmd {
	// if this is a window size message, make sure it is passed to every stage
	if wsm, ok := msg.(tea.WindowSizeMsg); ok {
		wsm.Height = max(0, wsm.Height-heightBuffer)
		var cmds = make([]tea.Cmd, 3)
		m.users, cmds[0] = m.users.Update(wsm)
		m.groups, cmds[1] = m.groups.Update(wsm)
		m.confirm, cmds[2], _, _, _ = m.confirm.Update(wsm)
		return tea.Batch(cmds...)
	}

	var cmd tea.Cmd
	switch m.stage {
	case stgUsers:
		// display the users in the list
		m.users, cmd = m.users.Update(msg)
		if m.users.Done() {
			m.users.Undone() // in case we come back

			if len(m.users.GetSelectedItems()) < 1 {
				return m.users.NewStatusMessage("you must select at least 1 user")
			}
			m.stage = stgGroups
		}
	case stgGroups:
		m.groups, cmd = m.groups.Update(msg)
		if m.groups.Done() {
			m.groups.Undone() // in case we come back

			if len(m.groups.GetSelectedItems()) < 1 {
				return m.groups.NewStatusMessage("you must select at least 1 group")
			}
			m.stage = stgConfirmation
		}

		// fetch selections
		var sbUIDs strings.Builder
		selected := m.users.GetSelectedItems()
		m.selectedUIDs = make([]int32, len(selected))
		for i, itm := range selected {
			m.selectedUIDs[i] = itm.ID()
			sbUIDs.WriteString(strconv.FormatInt(int64(itm.ID()), 10))
			sbUIDs.WriteString(" ")
		}
		var sbGIDs strings.Builder
		selected = m.groups.GetSelectedItems()
		m.selectedGIDs = make([]int32, len(selected))
		for i, itm := range selected {
			m.selectedGIDs[i] = itm.ID()
			sbGIDs.WriteString(strconv.FormatInt(int64(itm.ID()), 10))
			sbGIDs.WriteString(" ")
		}

		if m.add {
			m.confirm.HeaderLines = []string{
				"Adding " + strconv.FormatInt(int64(len(m.selectedUIDs)), 10) + " users",
				"[" + strings.TrimSpace(sbUIDs.String()) + "]",
				"to",
				strconv.FormatInt(int64(len(m.selectedGIDs)), 10) + " groups",
				"[" + strings.TrimSpace(sbGIDs.String()) + "]"}
		} else {
			m.confirm.HeaderLines = []string{
				"Removing " + strconv.FormatInt(int64(len(m.selectedUIDs)), 10) + " users",
				"[" + strings.TrimSpace(sbUIDs.String()) + "]",
				"from",
				strconv.FormatInt(int64(len(m.selectedGIDs)), 10) + " groups",
				"[" + strings.TrimSpace(sbGIDs.String()) + "]"}
		}

	case stgConfirmation:
		var (
			done   bool
			submit bool
			choice uint
		)
		m.confirm, cmd, done, submit, choice = m.confirm.Update(msg)
		if !done {
			return cmd
		}
		if submit { // for each group, attempt to add each user
			results, failures := changeMembership(m.add, m.selectedUIDs, m.selectedGIDs)
			if failures == 0 {
				m.stage = stgDone
			}
			return tea.Batch(cmd, scaffold.TeaPrintlnResults(results))
		}
		// return to the selected stage
		m.stage = stage(choice)
	default:
		clilog.Writer.Error("unknown stage", log.KV("stage", m.stage))
		m.stage = stgDone
	}
	return cmd
}

func (m *membershipChanges) View() string {
	switch m.stage {
	case stgUsers:
		return m.users.View()
	case stgGroups:
		return m.groups.View()
	case stgConfirmation:
		return m.confirm.View()
	}
	clilog.Writer.Error("unknown stage", log.KV("stage", m.stage))
	return clilog.ErrInternal{}.Error()
}

func (m *membershipChanges) Reset() error {
	m.users = multiselectlist.Model[int32]{}
	m.groups = multiselectlist.Model[int32]{}

	m.stage = 0

	m.selectedUIDs = nil
	m.selectedGIDs = nil

	m.confirm = confirmation.Model{}

	// don't touch add!

	return nil
}

func (m *membershipChanges) Done() bool {
	return m.stage == stgDone
}
