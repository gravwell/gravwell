/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

/*
Package scaffoldcreate provides a template for building actions that create new data or configuration.

Create actions are composed of Fields and a CreateFunc:

1) Fields define the inputs users have access to and how they are displayed.
Each field defines details (title, flag info, etc) and a provider.
Providers are the heavy-lifters of fields and provide the logic and views of each field.
Providers must fit the the Provider interface; a handful of common Providers are also provided.
Similarly, prefer using the prebuilt fields (ex: scaffoldcreate.FieldName) for common fields as they have an appropriate Provider attached.

2) CreateFunc is the function called when the user submits the create form.
It can access field data via fields[<>].Provider.Get().
*/
package scaffoldcreate

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewjam/rfc5424"
	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/mother"
	"github.com/gravwell/gravwell/v4/gwcli/internal/state"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet"
	ft "github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/flagtext"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/hotkeys"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/phrases"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/scaffold"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/treeutils"
	"github.com/gravwell/gravwell/v4/ingest/log"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const createErrLifetime time.Duration = 5 * time.Second

// CreateFuncT defines the format of the subroutine that must be passed for creating data.
// The function's return values must be:
//
// the id of the newly created value (likely as returned by the Gravwell backend)
//
// a reason the create attempt was invalid (or the empty string)
//
// and an error that occurred (or nil). This is different than an invalid reason and is likely a bubbling up of an error from the client library.
type CreateFuncT func(fields map[string]Field, fs *pflag.FlagSet) (id any, invalid string, err error)

// NewCreateAction returns an action pair (covering interactive and non-interactive use) capable of creating new data based on user input.
// You must tell the create action what kind of data it accepts (in the form of fields) and
// what function to pass the populated fields to in order to actually *create* the thing (in the form of a CreateFunc).
//
// Singular is the singular version of the noun you are creating. Ex: "macro", "resource", "query".
//
// On success, prints phrases.SuccessfullyCreatedItem().
func NewCreateAction(singular string, fields map[string]Field, createFunc CreateFuncT, opts Options) action.Pair {
	// nil check singular
	if singular = strings.TrimSpace(singular); singular == "" {
		clilog.Writer.Error("singular noun cannot be empty. Defaulting to \"UNKNOWN\"", scaffold.IdentifyCaller())
		singular = "UNKNOWN"
	}

	// check that every field has a provider
	for key := range fields {
		if fields[key].Provider == nil {
			clilog.Writer.Error("field is missing a provider", attachLogInfo(key)...)
			delete(fields, key)
		}
	}
	// pull createFlags from provided fields
	var createFlags = generateFlagSetFromFields(fields)

	// pull required flags from cfg to set usage
	requiredFlags := make([]string, 0)
	for _, v := range fields {
		if v.Required && v.Flag.Name != "" {
			txt := "--" + v.Flag.Name + "=" + ft.Mandatory("string")
			requiredFlags = append(requiredFlags, txt)
		}
	}
	cmd := treeutils.GenerateAction(
		"create",                 // use
		"create a "+singular,     // short
		"Create a new "+singular, // long
		func(c *cobra.Command, s []string) error {
			// immediately validate arguments
			if opts.ValidateArgs != nil {
				if inv, err := opts.ValidateArgs(c.Flags()); err != nil {
					return err
				} else if inv != "" {
					return errors.New(inv)
				}
			}

			// Run per-invocation setup/prepop for every field, mirroring createModel.SetArgs's
			// own per-field SetArgs loop. Some providers (ex: kits build --rebuild) populate
			// required fields entirely through SetArgs without the caller ever passing the
			// corresponding flag, so this must run before setValuesFromFlags decides what's missing.
			for key := range fields {
				fields[key].Provider.SetArgs(defaultWidth, defaultHeight)
			}

			// check and set flags; spool up mother to prompt for missing required flags if !non-interactive
			if mr, err := setValuesFromFlags(c.Flags(), fields); err != nil {
				return err
			} else if mr != nil {
				if state.Interactive() {
					return mother.Spawn(c.Root(), c, s)
				}
				return errors.New(phrases.MissingRequiredFields(mr))
			}

			// if all files were valid and we aren't missing any requires, we can attempt to jump directly into creation.
			// gather all values to pass to the create func

			// attempt to create the new X
			if id, inv, err := createFunc(fields, c.Flags()); err != nil {
				clilog.Writer.Warn("failed to create item", scaffold.IdentifyCaller(), log.KVErr(err))
				return err
			} else if inv != "" { // some of the flags were invalid
				fmt.Fprintln(c.OutOrStdout(), inv)
				return errors.New(inv)
			} else if opts.IDIsSuccessMessage {
				fmt.Fprint(c.OutOrStdout(), id)
			} else {
				fmt.Fprint(c.OutOrStdout(), phrases.SuccessfullyCreatedItem(singular, id))
			}
			return nil
		}, treeutils.GenerateActionOptions{Usage: strings.Join(requiredFlags, " ")})
	opts.Apply(cmd)

	cmd.Flags().AddFlagSet(&createFlags)

	// initialize every field
	for key := range fields {
		fields[key].Provider.Initialize(fields[key].DefaultValue, fields[key].Required)
	}

	return action.NewPair(cmd, newCreateModel(fields, singular, createFunc, opts))
}

//#region interactive mode (model) implementation

const (
	defaultWidth  = 80 // default wrap width, used before initial WinMsgSz arrives
	defaultHeight = 60 // default wrap height, used for non-interactive SetArgs invocations
)

type mode uint // state of the interactive application

const (
	inputting mode = iota // user entering data
	quitting              // done
)

type inputs struct {
	selected uint     // currently focused item (index correlates to "ordered"+1 (submit))
	err      string   // a reason inputs are invalid. Currently only holds the most-recently set error. Disables submit if set.
	ordered  []string // list of keys, ordered at create-time by Config.Field.Order
	takeover string   // key of the field currently running the show
}

// interactive model that builds out inputs based on the read-only Config supplied on creation.
type createModel struct {
	mode mode

	width int // tty width

	singular string // "macro", "search", etc

	fields map[string]Field // RO configuration provided by the caller

	inputs             inputs
	longestTitleLength int // max len(field.Title) across all fields; set at create time for title alignment

	createErr string // the reason the last create failed (not for invalid parameters)

	// current state of the flagset, Reset to addtlFlagFunc + installFlags
	fs pflag.FlagSet

	options Options

	cf CreateFuncT // function to create the new entity
}

// SubmitSelect returns if the select button is currently selected by the user.
func (c *createModel) SubmitSelected() bool {
	return c.inputs.selected == uint(len(c.inputs.ordered))
}

// Creates and returns a create Model, ready for interactive usage via Mother.
func newCreateModel(fields map[string]Field, singular string, createFunc CreateFuncT, opts Options) *createModel {
	c := &createModel{
		mode:     inputting,
		width:    defaultWidth,
		singular: singular,
		fields:   fields,
		inputs: inputs{
			ordered: slices.Collect(maps.Keys(fields)),
		},
		options: opts,
		cf:      createFunc,
	}

	// set flags by mining fields and, if applicable, tacking on additional flags
	c.fs = generateFlagSetFromFields(fields)
	if c.options.AddtlFlags != nil {
		addtlFlags := c.options.AddtlFlags()
		c.fs.AddFlagSet(addtlFlags)
	}

	slices.SortStableFunc(c.inputs.ordered, func(aKey, bKey string) int {
		// sort on order, then alpha on title
		switch {
		case fields[aKey].Order < fields[bKey].Order:
			return 1
		case fields[aKey].Order > fields[bKey].Order:
			return -1
		}
		return strings.Compare(fields[aKey].Title, fields[bKey].Title)
	})

	// compute longestFieldLength for title column alignment in View()
	for _, field := range fields {
		if titleLen := len(field.Title); titleLen > c.longestTitleLength {
			c.longestTitleLength = titleLen
		}
	}

	// focus the first input
	if len(c.inputs.ordered) > 0 {
		c.fields[c.inputs.ordered[0]].Provider.ToggleFocus(true)
	}

	return c
}

// Init is unused. It just exists so we can feed createModel into teatest.
func (c *createModel) Init() tea.Cmd {
	return nil
}

func (c *createModel) Update(msg tea.Msg) tea.Cmd {
	if c.mode == quitting {
		return nil
	} else if c.inputs.takeover != "" {
		cmd, takeover := c.fields[c.inputs.takeover].Provider.Update(true, msg) // takeover mode implies selected
		if !takeover {
			c.inputs.takeover = ""
		}
		return cmd

	}
	if sizeMsg, ok := msg.(tea.WindowSizeMsg); ok {
		c.width = sizeMsg.Width
		// forward this message to each field
		var cmds []tea.Cmd
		for i, key := range c.inputs.ordered {
			if cmd, _ := c.fields[key].Provider.Update(i == int(c.inputs.selected), msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if len(cmds) > 0 {
			return tea.Batch(cmds...)
		}
		return nil
	} else if hotkeys.Match(msg, hotkeys.CursorUp) {
		c.focusPrevious()
		return textinput.Blink
	} else if hotkeys.Match(msg, hotkeys.CursorDown) {
		c.focusNext()
		return textinput.Blink
	} else if hotkeys.Match(msg, hotkeys.Invoke, hotkeys.Select) && c.SubmitSelected() {
		// double check that all fields are satisfied
		c.checkSatisfaction(false)
		if c.inputs.err != "" {
			return nil
		}
		id, invalid, err := c.cf(c.fields, &c.fs)
		if err != nil {
			c.createErr = err.Error()
			time.AfterFunc(createErrLifetime, func() func() {
				origErr := c.createErr
				return func() {
					// if the error has not changed since we set this timer, clear it
					if c.createErr == origErr {
						c.createErr = ""
					}
				}
			}())
			return nil
		} else if invalid != "" {
			c.inputs.err = invalid
			return nil
		}
		// done, die
		c.mode = quitting
		if c.options.IDIsSuccessMessage {
			return tea.Println(id)
		}
		return tea.Println(phrases.SuccessfullyCreatedItem(c.singular, id))
	}
	if c.SubmitSelected() { // if submit is selected and it wasn't handled above, we don't care about it
		return nil
	}

	// pass the message to the currently selected input

	p := c.selectedField().Provider
	cmd, takeover := p.Update(true, msg)
	if takeover {
		c.inputs.takeover = c.inputs.ordered[c.inputs.selected]
	}
	c.checkSatisfaction(false)
	return cmd
}

func (c *createModel) selectedField() Field {
	return c.fields[c.inputs.ordered[c.inputs.selected]]
}

// sets inputs.err to the reason of the first invalid field, then exits.
// Empties inputs.err out iff every field is satisfied.
//
// If selcetedOnly is set, only the currently selected field is checked.
func (c *createModel) checkSatisfaction(selectedOnly bool) {
	check := func(f Field) bool {
		if f.Required && f.Provider.Get() == "" {
			c.inputs.err = phrases.MissingRequiredFields([]string{f.Title})
			return true
		}

		if invalid := f.Provider.Satisfied(); invalid != "" {
			c.inputs.err = invalid
			return true
		}
		c.inputs.err = ""
		return false
	}
	if selectedOnly {
		check(c.selectedField())
		return
	}
	for _, key := range c.inputs.ordered {
		if check(c.fields[key]) {
			return
		}
	}
}

// Blurs the current input, selects and focuses the next one c.inputs.ordered.
func (c *createModel) focusNext() {
	c.focusInput(false)
	c.inputs.selected += 1
	if c.inputs.selected > uint(len(c.inputs.ordered)) { // jump to start
		c.inputs.selected = 0
	}
	c.focusInput(true)
}

// Blurs the current input, selects and focuses the previous one in c.inputs.ordered.
func (c *createModel) focusPrevious() {
	c.focusInput(false)

	if c.inputs.selected == 0 { // wrap to submit button
		c.inputs.selected = uint(len(c.inputs.ordered))
	} else {
		c.inputs.selected -= 1
	}
	c.focusInput(true)
}

// focusInput toggles the focus on the currently selected input (doing nothing if submit is selected).
// If !focus, blurs the input.
func (c *createModel) focusInput(focus bool) {
	if c.SubmitSelected() {
		return
	}
	key := c.inputs.ordered[c.inputs.selected]
	c.fields[key].Provider.ToggleFocus(focus)
}

// View composes each field's view into a set, using the total width of TitleValue views to center Line and second-line views.
func (c *createModel) View() string {
	if c.inputs.takeover != "" {
		_, v, _ := c.fields[c.inputs.takeover].Provider.View(true, c.width)
		return v
	}

	// View operates in two passes:
	// one to collect and measure the width of TitleValue views
	// one to center remaining views and compose the final, returned view.

	views, setWidth := c.collectViewValues()
	if setWidth == 0 { // if we somehow have no TitleValues, use the entire pane
		setWidth = c.width
	}

	// build final lines, centering Line/secondLine entries under modalWidth
	centerSty := lipgloss.NewStyle().Width(setWidth).AlignHorizontal(lipgloss.Center)
	lines := make([]string, len(views))
	for i, v := range views {
		if v.toCenter {
			lines[i] = centerSty.MaxHeight(2).Render(v.content)
		} else {
			lines[i] = v.content
		}
	}

	// compose the titles and inputs
	mainView := lipgloss.JoinVertical(lipgloss.Left, lines...)

	// generate submit button centered under the modal
	var sbtn = stylesheet.ViewSubmitButton(c.SubmitSelected(), setWidth, c.inputs.err, c.createErr)

	// Tack on the hotkey legend so users know how to interact with the fields (notably, that space enters select fields).
	// Rendered unbounded. bubbles' help truncation drops the trailing "space select" entry first,
	// which could silently hide the exact hint this footer exists to show when on narrow panes.
	return lipgloss.NewStyle().AlignHorizontal(lipgloss.Left).Render(mainView) + "\n" + sbtn + "\n" + hotkeys.DefaultView(0)
}

// a material is a component view, collected from a Field.
type material struct {
	content  string
	toCenter bool // should this line be centered in the final composition
}

// collectViewValues gathers the material views, composes TitleValues, and measures the greatest line-width seen amongst the TitleValues.
//
// Returns the views (ordered as c.inputs.ordered) and the widest TitleView seen in the set.
// The width should be used to center lines tagged with toCenter.
func (c *createModel) collectViewValues() (views []material, setWidth int) {
	views = make([]material, 0, len(c.inputs.ordered))
	for i, key := range c.inputs.ordered {
		field := c.fields[key]
		kind, value, secondLine := c.fields[key].Provider.View(i == int(c.inputs.selected), c.width)

		switch kind {
		case TitleValue:
			// left-pad so all titles are right-aligned to a consistent column width
			padding := strings.Repeat(" ", c.longestTitleLength-len(field.Title))
			pip := stylesheet.Pip(c.inputs.selected, uint(i))
			var styledTitle string
			if field.Required {
				styledTitle = stylesheet.RequiredTitle(field.Title)
			} else {
				styledTitle = stylesheet.OptionalTitle(field.Title)
			}
			line := padding + pip + styledTitle + value
			views = append(views, material{content: line, toCenter: false})
			if w := lipgloss.Width(line); w > setWidth {
				setWidth = w
			}
		case Line:
			views = append(views, material{
				content:  stylesheet.Pip(c.inputs.selected, uint(i)) + value,
				toCenter: true,
			})
		}
		// attach second line, if provided; always centered
		if secondLine != "" {
			views = append(views, material{content: secondLine, toCenter: true})
		}
	}

	return slices.Clip(views), setWidth
}

func (c *createModel) Done() bool {
	return c.mode == quitting
}

func (c *createModel) Reset() error {
	c.mode = inputting

	for _, key := range c.inputs.ordered {
		c.fields[key].Provider.Reset()
	}

	c.fs = pflag.FlagSet{} // rebuilt in SetArgs
	c.createErr = ""
	c.inputs.err = ""
	c.inputs.selected = 0
	c.inputs.takeover = ""
	c.focusInput(true)
	return nil
}

func (c *createModel) SetArgs(_ *pflag.FlagSet, tokens []string, width, height int) (
	invalid string, onStart tea.Cmd, err error) {
	c.fs = generateFlagSetFromFields(c.fields)
	if c.options.AddtlFlags != nil {
		c.fs.AddFlagSet(c.options.AddtlFlags())
	}

	if err := c.fs.Parse(tokens); err != nil {
		return err.Error(), nil, nil
	}
	if c.options.ValidateArgs != nil {
		if inv, err := c.options.ValidateArgs(&c.fs); err != nil {
			return "", nil, err
		} else if inv != "" {
			return inv, nil, nil
		}
	}

	// call SetArg hooks
	for _, key := range c.inputs.ordered {
		c.fields[key].Provider.SetArgs(width, height)
	}

	if _, err := setValuesFromFlags(&c.fs, c.fields); err != nil {
		return "", nil, err
	}

	c.width = width

	// set the error immediately based on starting satisfaction states.
	// This is really just to set the error to the first missing required field's error.
	c.checkSatisfaction(false)
	return "", nil, nil
}

// attachLogInfo returns 3 SDParams that are useful to attach to most/every log: key, type, and caller identity.
func attachLogInfo(key string) []rfc5424.SDParam {
	return []rfc5424.SDParam{
		{Name: "field_key", Value: key},
		scaffold.IdentifyCaller(),
	}
}
