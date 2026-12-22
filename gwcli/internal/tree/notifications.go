package tree

import (
	"maps"
	"slices"

	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/annotations"
	"github.com/gravwell/gravwell/v4/gwcli/internal/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold/scaffoldlist"
	"github.com/spf13/pflag"
)

func notifications() action.Pair {
	return scaffoldlist.NewListAction("view your notifications", "review your notifications, new or previously seen", types.Notification{},
		func(fs *pflag.FlagSet, _ scaffoldlist.DataParameters) ([]types.Notification, error) {
			seen, err := fs.GetBool("seen")
			if err != nil {
				clilog.GetFlag(err)
			}
			var notifs types.NotificationSet
			if !seen {
				notifs, err = connection.Client.MyNewNotifications()
			} else {
				notifs, err = connection.Client.MyNotifications()
			}
			if err != nil {
				return nil, err
			}
			return slices.Collect(maps.Values(notifs)), nil
		},
		nil,
		scaffoldlist.Options{
			Use: "notifications",
			AddtlFlags: func() *pflag.FlagSet {
				fs := &pflag.FlagSet{}
				fs.Bool("seen", false, "include notifications you've already seen")
				return fs
			},
			Requirements: annotations.Requirements{
				IPermissions: []types.Capability{types.NotificationRead},
				XPermissions: []types.Capability{types.NotificationRead},
			},
			DefaultColumns: []string{
				"Sender", "Msg", "Broadcast", "Level",
			},
			QueryOptionsFlags: scaffold.QOOmit{
				Everything: true,
			},
		},
	)
}
