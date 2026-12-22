package tree

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold"
	"github.com/spf13/pflag"
)

// This file provides the tags action accessible at root.

func showTags() action.Pair {
	return scaffold.NewBasicAction("tags", "list all tags on the system",
		"Displays a list of all tags currently on the system."+
			" Tags are the basic categorization scheme Gravwell uses to organize data."+
			" See: https://docs.gravwell.io/ingesters/ingesters.html#tags",
		func(fs *pflag.FlagSet) (_ []scaffold.Result, addtlCmds tea.Cmd) {
			tags, err := connection.Client.GetTags()
			if err != nil {
				return []scaffold.Result{{Output: err.Error()}}, nil
			}
			return []scaffold.Result{{Output: strings.Join(tags, ", "), Success: true}}, nil
		}, scaffold.BasicOptions{})
}
