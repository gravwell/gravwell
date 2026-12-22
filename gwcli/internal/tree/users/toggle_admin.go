package users

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/gravwell/gravwell/v4/client"
	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/confirmation"
	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/annotations"
	"github.com/gravwell/gravwell/v4/gwcli/internal/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/listitem"
	"github.com/gravwell/gravwell/v4/gwcli/internal/mother"
	"github.com/gravwell/gravwell/v4/gwcli/internal/state"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet"
	ft "github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/flagtext"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/hotkeys"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/treeutils"
	"github.com/gravwell/gravwell/v4/ingest/log"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// This file implements the interactive toggle-admin action.

func toggleAdmin() action.Pair {
	cmd := treeutils.GenerateAction("toggle-admin", "toggle a user's admin status",
		"Toggle admin status for a user. Optionally use --grant or --revoke to set explicitly.",
		func(c *cobra.Command, args []string) error {
			uid, grant, revoke, err := toggleAdminGetFlags(c.Flags())
			if err != nil {
				return err
			}
			if uid == 0 {
				// no uid specified; try interactive mode
				if state.Interactive() {
					return mother.Spawn(c.Root(), c, args)
				}
				return errors.New("--uid must be set and nonzero")
			}

			// non-interactive path
			uc, err := connection.Client.GetUser(uid)
			if err != nil {
				if strings.Contains(err.Error(), "no such user") {
					return errors.New("Unknown user ID: " + strconv.FormatInt(int64(uid), 10))
				}
				return err
			}

			success, err := setAdmin(uc.User, grant, revoke)
			if err != nil {
				return err
			}
			fmt.Fprintln(c.OutOrStdout(), success)
			return nil
		},
		treeutils.GenerateActionOptions{
			// promoting/demoting another user's admin status is inherently admin-only
			Requirements: annotations.Requirements{UserIsAdmin: true},
		},
	)
	fs := toggleAdminFlagSet()
	cmd.Flags().AddFlagSet(fs)

	m := &toggleAdminModel{}
	m.Reset()

	return action.NewPair(cmd, m)
}

// Set admin on the given user according to the states of grant and revoke.
func setAdmin(u types.User, grant, revoke bool) (success string, _ error) {
	u.Admin = !u.Admin
	if grant && revoke { // er, something is probably wrong
		clilog.Writer.Warn("both grant and revoke were set, failing out...")
		return "", clilog.ErrInternal{}
	}
	if grant {
		u.Admin = true
	} else if revoke {
		u.Admin = false
	}
	if _, err := connection.Client.UpdateUser(u.ID, u.ToPatch()); err != nil {
		return "", err
	}
	return fmt.Sprintf("user '%s' admin status set to %v\n", u.Username, u.Admin), nil
}

// set flags
func toggleAdminFlagSet() *pflag.FlagSet {
	fs := &pflag.FlagSet{}
	ft.UID.Register(fs)
	fs.Bool("grant", false, "explicitly grant admin status. No-op if the user is already an admin. Mutually exclusive with --revoke")
	fs.Bool("revoke", false, "explicitly revoke admin status. No-op if the user is already a normal user. Mutually exclusive with --grant")
	return fs
}

// get flags
func toggleAdminGetFlags(fs *pflag.FlagSet) (uid int32, grant, revoke bool, err error) {
	uid, err = fs.GetInt32(ft.UID.Name())
	if err != nil {
		clilog.GetFlag(err)
		return
	} else if uid == connection.CurrentUser().ID {
		return uid, false, false, errors.New("you cannot set your own admin status")
	}
	grant, err = fs.GetBool("grant")
	if err != nil {
		clilog.GetFlag(err)
		return
	}
	revoke, err = fs.GetBool("revoke")
	if err != nil {
		clilog.GetFlag(err)
		return
	}

	if grant && revoke {
		return uid, grant, revoke, ft.ErrMutuallyExclusive("grant", "revoke")
	}

	return
}

//#region interactive

// toggleAdminModel presents a multi-select list of users and toggles admin status on each selected user.
type toggleAdminModel struct {
	selecting bool // we are either selection or confirming (or done, but that is handled by the other bool)

	grant, revoke bool

	uList list.Model

	selectedUser types.User

	confirm confirmation.Model

	done bool
}

func (c *toggleAdminModel) SetArgs(_ *pflag.FlagSet, tokens []string, width, height int) (invalid string, onStart tea.Cmd, err error) {
	fs := toggleAdminFlagSet()
	if err := fs.Parse(tokens); err != nil {
		return "", nil, err
	}
	var uid int32
	uid, c.grant, c.revoke, err = toggleAdminGetFlags(fs)
	if err != nil {
		return "", nil, err
	}

	if uid != 0 { // if UID was given, we can skip directly to setting
		u, err := connection.Client.GetUser(uid)
		if err != nil {
			if strings.Contains(err.Error(), "no such user") {
				return "Unknown user ID: " + strconv.FormatInt(int64(uid), 10), nil, nil
			}
			return "", nil, err
		}
		c.done = true
		success, err := setAdmin(u.User, c.grant, c.revoke)
		if err != nil {
			return "", nil, err
		}
		return "", tea.Println(success), nil
	}

	users, err := client.Collect(types.QueryOptions{}, connection.Client.ListUsers, -1)
	if err != nil {
		clilog.Writer.Error("failed to get the list of users", log.KV("error", err))
		return "", nil, fmt.Errorf("failed to get the list of users")
	}
	var itms = make([]list.Item, 0, len(users))
	for _, user := range users {
		if user.ID == connection.CurrentUser().ID {
			continue
		}
		itms = append(itms, listitem.NewUserItem(user, false))
	}
	itms = slices.Clip(itms)
	if len(itms) == 0 {
		return "there are no users", nil, nil
	}
	c.uList = stylesheet.NewList(itms, width, height, "user", "users")
	c.confirm.Init([]string{"user selection"}, uint(width), uint(height))
	return "", nil, nil
}

func (c *toggleAdminModel) Update(msg tea.Msg) (cmd tea.Cmd) {
	if c.done {
		return nil // do nothing
	}

	if c.selecting {
		// check for a selection
		if hotkeys.Match(msg, hotkeys.Invoke, hotkeys.Select) {
			c.selecting = false // move to confirming
			var err error
			if c.selectedUser, err = listitem.GetUser(&c.uList); err != nil {
				c.done = true // bail out
				return tea.Println(err)
			}
			a, b := "", ""
			if c.grant || !c.selectedUser.Admin {
				a = "Granting"
				b = "to"
			} else if c.revoke || c.selectedUser.Admin {
				a = "Revoking"
				b = "from"
			}
			c.confirm.HeaderLines = []string{a + " admin status", b + " " + c.selectedUser.Username}

			return nil
		}
		c.uList, cmd = c.uList.Update(msg)
		return cmd
	}
	// we are in confirmation mode
	var (
		selectionMade, confirmed bool
		ret                      uint
	)
	c.confirm, cmd, selectionMade, confirmed, ret = c.confirm.Update(msg)
	if !selectionMade {
		return cmd
	}

	// are we done or are we returning?
	if !confirmed { // nope, reselect user

		// sanity check:
		// we only supplied a single stage to return to; if we were given something else, something is horribly wrong
		if ret != 0 {
			clilog.Writer.Error("user selected non-0 choice", log.KV("choice", ret), log.KV("confirmation view", c.confirm.View()))
		}

		c.selecting = true
		return nil
	}

	// submit
	success, err := setAdmin(c.selectedUser, c.grant, c.revoke)
	c.done = true
	if err != nil {
		return tea.Println(err)
	}
	return tea.Println(success)
}

func (c *toggleAdminModel) View() string {
	if c.selecting {
		return c.uList.View()
	}
	return c.confirm.View()
}

func (c *toggleAdminModel) Done() bool {
	return c.done
}

func (c *toggleAdminModel) Reset() error {
	c.selecting = true

	c.grant = false
	c.revoke = false

	c.uList = list.Model{}

	c.selectedUser = types.User{}

	c.confirm = confirmation.Model{}

	c.done = false
	return nil
}
