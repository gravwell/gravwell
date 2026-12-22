/*************************************************************************
 * Copyright 2025 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package ingest

/*
Interactive usage currently only supports selecting a single file each invokation due to limitations in the filepicker bubble.
*/

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/filegrabber"
	"github.com/gravwell/gravwell/v4/gwcli/internal/action"
	"github.com/gravwell/gravwell/v4/gwcli/internal/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/connection"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet"
	"github.com/spf13/pflag"
)

const maxPickerHeight int = 50

type mode = string

const (
	picking   mode = "picking"   // user is selecting an item to upload
	ingesting mode = "ingesting" // a file has been selected and is being uploaded
	done      mode = "done"
)

// ingestResultMsg carries a single result from the ingestion identified by ch.
// If done, ch has been closed: every result has been delivered.
type ingestResultMsg struct {
	ch   <-chan ingestResult // carried so we don't leak results between sessions
	res  ingestResult
	done bool
}

// waitForResult blocks until a result is available on ch (or ch is closed) and delivers it as an ingestResultMsg.
func waitForResult(ch <-chan ingestResult) tea.Cmd {
	return func() tea.Msg {
		res, ok := <-ch
		return ingestResultMsg{ch: ch, res: res, done: !ok}
	}
}

// ensure we satisfy the action interface
var _ action.Model = Initial()

type ingest struct {
	boxWidth int // width of the filepicker view, inside of its box

	width  int // current known maximum width of the terminal
	height int // current known maximum height of the terminal
	mode   mode
	err    error // error displayed under file picker; cleared on key entry
	// results of the current ingestion; nil unless in ingesting mode.
	// Closed when all results are in.
	ingestResultsCh <-chan ingestResult

	mod mod // modifier pane

	spinner spinner.Model

	fg filegrabber.FileGrabber // mildly upgraded filepicker
}

// Initial returns a pointer to a new ingest action.
// It is ready for use/.SetArgs().
func Initial() *ingest {
	i := &ingest{
		fg:   filegrabber.New(true, false),
		mode: picking,

		mod: NewMod(),
	}
	i.fg.DirAllowed = false
	i.fg.FileAllowed = true
	i.fg.ShowSize = true

	return i
}

func (i *ingest) Update(msg tea.Msg) tea.Cmd {
	switch i.mode {
	case done: // wait for mother to take over
		return nil
	case ingesting: // wait for results
		switch msg := msg.(type) {
		case spinner.TickMsg:
			var cmd tea.Cmd
			i.spinner, cmd = i.spinner.Update(msg)
			return cmd
		case ingestResultMsg:
			if msg.ch != i.ingestResultsCh { // a straggler from a different session
				return nil
			}
			if !msg.done { // channel closed; all results are in
				i.mode = done
				return nil
			}
			var resultCmd tea.Cmd
			// spit the result above the current TUI
			if msg.res.err == nil {
				resultCmd = tea.Printf("successfully ingested file %v", msg.res.path)
			} else {
				s := fmt.Sprintf("failed to ingest file %v: %v", msg.res.path, msg.res.err)
				clilog.Writer.Warn(s)
				resultCmd = tea.Println(stylesheet.Cur.ErrorText.Render(s))
			}

			return tea.Batch(resultCmd, waitForResult(i.ingestResultsCh))
		}
		return nil
	default: //case picking:
		if keyMsg, ok := msg.(tea.KeyMsg); ok {
			i.err = nil
			// on tab, switch view
			if keyMsg.Type == tea.KeyTab || keyMsg.Type == tea.KeyShiftTab {
				// switch focus
				i.mod.focused = !i.mod.focused
				return textinput.Blink
			}
		}
		// intercept window size messages
		if wsMsg, ok := msg.(tea.WindowSizeMsg); ok {
			if wsMsg.Width == 0 || wsMsg.Height == 0 {
				// throw it away
				return nil
			}
			i.width = wsMsg.Width
			// need to save off 3 cells
			// left border (1) +
			// right border (1) +
			// center divider btwn file names and size/permissions (1)
			inner := wsMsg.Width - 3
			// left side (pip+permissions+size) and right size (file/dir name) should each be half of the remainder
			// NOTE(rlandau): this is not used as we can only view a filepicker as a complete unit;
			// we can not compose the left and right individually until we implement pathbasket.

			i.boxWidth = inner

			i.height = wsMsg.Height

			var cmds = make([]tea.Cmd, 2)
			// ensure this makes it to both panes
			i.mod, cmds[0] = i.mod.update(msg)
			// intercept the widths sent to filegrabber
			wsMsg.Width = i.boxWidth
			i.fg, cmds[1] = i.fg.Update(wsMsg)
			return tea.Batch(cmds...)
		}

		// pass message to mod view or fp, depending on focus
		var cmd tea.Cmd
		if i.mod.focused {
			i.mod, cmd = i.mod.update(msg)
		} else {
			i.fg, cmd = i.fg.Update(msg)
			// check for file selection (and thus, attempt ingestion)
			if didSelect, path := i.fg.DidSelectFile(msg); didSelect {
				// validate selections and modifiers prior to ingestion
				if path == "" {
					i.err = errEmptyPath
					return cmd
				}
				// check that src is empty or a valid IP
				src := i.mod.srcTI.Value()
				if src != "" {
					if _, err := netip.ParseAddr(src); err != nil {
						// set error and return
						i.err = err
						return cmd
					}
				}

				tag := strings.TrimSpace(i.mod.tagTI.Value())
				var err error
				tag, err = determineTag(path, tag, "")
				if err != nil {
					if errors.Is(err, errNoTagSpecified) {
						i.err = errors.New("a tag must be specified for this file")
					} else {
						i.err = err
					}
					return cmd
				}

				i.mode = ingesting

				// spin ingestion off into goroutine
				clilog.Writer.Infof("ingesting file %v with parameters: tag='%v' src='%v' ignore=%v local=%v",
					path, tag, src, i.mod.ignoreTS, i.mod.localTime)
				// copy everything the goroutine needs; the model may move on before it runs.
				// The channel is buffered so the goroutine can always finish, even if we are reset.
				var (
					ignoreTS  = i.mod.ignoreTS
					localTime = i.mod.localTime
					ch        = make(chan ingestResult, 1)
				)
				i.ingestResultsCh = ch
				go func() {
					_, err := connection.Client.IngestFile(path, tag, src, ignoreTS, localTime)
					ch <- ingestResult{path, err}
					close(ch)
				}()

				// start a spinner and wait
				i.spinner = stylesheet.NewSpinner()
				return tea.Batch(cmd, i.spinner.Tick, waitForResult(ch))
			}

			// Did the user select a disabled file?
			// This is only necessary to display an error to the user.
			if didSelect, path := i.fg.DidSelectDisabledFile(msg); didSelect {
				// Let's clear the selectedFile and display an error.
				i.err = errors.New(path + " is not a valid file for ingestion")
				return nil
			}
		}

		return cmd
	}
}

func (i *ingest) View() string {
	switch i.mode {
	case done:
		return ""
	case ingesting: // display JUST a spinner; file statuses will be printed above the TUI for us
		return i.spinner.View()
	default:
		breadcrumbs := i.breadcrumbsView(i.width)
		modifiers := i.mod.view(i.width)
		// compose views
		return lipgloss.JoinVertical(lipgloss.Center,
			breadcrumbs,
			i.pickerView(lipgloss.Height(breadcrumbs), lipgloss.Height(modifiers)),
			modifiers,
		)
	}
}

//#region view helpers

func (i *ingest) breadcrumbsView(termWidth int) string {
	maxFrameSize := stylesheet.Cur.ComposableSty.ComplimentaryBorder.GetHorizontalFrameSize()
	availWidth := termWidth - maxFrameSize

	path := i.fg.CurrentDirectory
	if availWidth < 0 {
		return path
	}
	// determine if we need to truncate
	if overflowing := len(path) - availWidth; overflowing > 0 {
		path = path[overflowing:] // left trim the overflow
	}

	return stylesheet.Cur.ComposableSty.ComplimentaryBorder.Render(path)
}

// ! pickerView pulls double-duty here.
// It returns a string to be displayed (as usual),
// AND updates the height of the filepicker based on the heights of all other elements.
//
// Normally, this would be done in the Update handling for a WindowSizeMessage.
// However, elements may change height based on key inputs (such as ShortHelp -> FullHelp).
// This is the most reliable way to get a static height to work with.
func (i *ingest) pickerView(breadcrumbsHeight, modifiersHeight int) string {
	// Width > maxWidth is a hacky way to ensure file names are truncated, not wrapped.
	expandToEdgesSty := lipgloss.NewStyle().MaxWidth(i.boxWidth).Width(i.boxWidth + 100)
	wrapSty := lipgloss.NewStyle().Width(i.boxWidth)

	errHelp := wrapSty.Render(i.errHelpView())

	// subtract available height according to the heights of all other elements
	newHeight := i.height - (breadcrumbsHeight + modifiersHeight + lipgloss.Height(errHelp) +
		max(stylesheet.Cur.ComposableSty.FocusedBorder.GetVerticalFrameSize(), stylesheet.Cur.ComposableSty.UnfocusedBorder.GetVerticalFrameSize()) +
		1) // include an extra line buffer
	if newHeight > 0 { // don't bother setting a negative height
		i.fg.SetHeight(min(newHeight, maxPickerHeight))
	}

	var s = lipgloss.JoinVertical(lipgloss.Center,
		expandToEdgesSty.Render(i.fg.View()),
		errHelp)
	if i.mod.focused {
		return stylesheet.Cur.ComposableSty.UnfocusedBorder.
			AlignHorizontal(lipgloss.Center).Render(s)
	} else {
		return stylesheet.Cur.ComposableSty.FocusedBorder.
			AlignHorizontal(lipgloss.Center).Render(s)
	}
}

func (i *ingest) errHelpView() string {
	if i.err != nil {
		return stylesheet.Cur.ErrorText.Render(i.err.Error())
	} else {
		return i.fg.ViewHelp() // display help keys for submission and changing focus
	}
}

//#endregion

func (i *ingest) Done() bool {
	return i.mode == done
}

func (i *ingest) Reset() error {
	i.mode = picking
	i.err = nil
	i.ingestResultsCh = nil

	i.mod = i.mod.reset()

	i.fg.Reset()

	return nil
}

// SetArgs places the filepicker in the user's pwd and sets defaults based on flag.
func (i *ingest) SetArgs(fs *pflag.FlagSet, tokens []string, width, height int) (
	invalid string, onStart tea.Cmd, err error) {

	rawFlags := initialLocalFlagSet()
	rawFlags.AddFlagSet(fs)
	if err := rawFlags.Parse(tokens); err != nil {
		return "", nil, err
	}
	flags, invalids, err := transmogrifyFlags(&rawFlags)
	if err != nil {
		return "", nil, err
	}
	if len(invalids) > 0 {
		// concatenate invalids and return them
		var full strings.Builder
		for _, reason := range invalids {
			full.WriteString(reason + "\n")
		}
		return full.String(), nil, nil
	}

	pairs, err := parsePairs(rawFlags.Args())
	if err != nil {
		return err.Error(), nil, nil
	}

	// if one+ files were given, try to ingest immediately
	if len(pairs) > 0 {
		ch := autoingest(flags, pairs)
		if cap(ch) == 0 {
			return errNothingToIngest.Error(), nil, nil
		}
		i.ingestResultsCh = ch
		i.mode = ingesting
		i.spinner = stylesheet.NewSpinner()
		return "", tea.Batch(i.spinner.Tick, waitForResult(ch)), nil
	}

	// prepare the interactive action
	i.mod.tagTI.SetValue(flags.defaultTag)
	i.mod.srcTI.SetValue(flags.src)

	if flags.dir != "" {
		i.fg.CurrentDirectory = flags.dir
	}

	i.width = width
	i.height = height

	return "", i.fg.Init(), nil
}
