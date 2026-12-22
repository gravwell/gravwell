/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package stylesheet

/**
 * Prebuilt, commonly-used models for stylistic consistency.
 */

import (
	"time"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/hotkeys"
)

const TIWidth = 60

const ( // list bubble modifiers
	// How long should a status message appear in a list bubble
	StatusMessageLifetime = 3 * time.Second
)

// NewTI creates a textinput with common attributes that respect the current stylesheet.
// defVal sets the default value in the TI and its placeholder.
// optional just sets the placeholder to "(optional)".
// If stylesheet.NoColor is set, no placeholders will be set.
func NewTI(defVal string, optional bool) textinput.Model {
	ti := textinput.New()
	ti.Prompt = ""
	ti.Width = 20
	ti.Blur()
	ti.SetValue(defVal)

	ti.KeyMap.WordForward.SetKeys("ctrl+right", "alt+right", "alt+f")
	ti.KeyMap.WordBackward.SetKeys("ctrl+left", "alt+left", "alt+b")
	if !NoColor {
		if optional {
			ti.Placeholder = "(optional)"
		} else {
			ti.Placeholder = defVal
		}
	}
	return ti
}

// NewTA creates a textarea with common attributes that respect the current stylesheet.
func NewTA() textarea.Model {
	ta := textarea.New()
	ta.Prompt = ""
	ta.Blur()
	//ta.FocusedStyle =  Cur.ComposableSty.FocusedBorder // TODO

	ta.KeyMap.WordForward.SetKeys("ctrl+right", "alt+right", "alt+f")
	ta.KeyMap.WordBackward.SetKeys("ctrl+left", "alt+left", "alt+b")
	return ta
}

//#region For Cobra Usage

type spnr struct {
	notice string // additional text displayed alongside the spinner
	spnr   spinner.Model
}

func (s spnr) Init() tea.Cmd {
	return s.spnr.Tick
}

func (s spnr) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var toRet tea.Cmd
	s.spnr, toRet = s.spnr.Update(msg)
	return s, toRet
}

func (s spnr) View() string {
	v := s.spnr.View()
	if s.notice != "" {
		v += "\t" + Cur.SpinnerText.Render(s.notice)
	}
	return v
}

// CobraSpinner creates a new BubbleTea program with just a spinner.
// Intended for use in non-script mode Cobra to show processes are occurring.
// Start the spinner with
//
//	go p.Run()
//
// When you are done waiting, call p.Quit() from a different (or the main) goroutine.
func CobraSpinner(notice string) (p *tea.Program) {
	return tea.NewProgram(spnr{notice: notice,
		spnr: NewSpinner()},
		tea.WithoutSignalHandler(),
		tea.WithInput(nil)) // we do not want the spinner to capture sigints when it is run on its own
}

//#endregion For Cobra Usage

// NewSpinner provides a consistent spinner interface.
// Intended for integration with an existing Model (eg. from interactive mode).
// Add a spinner.Model to your action struct and instantiate it with this.
func NewSpinner() spinner.Model {
	return spinner.New(
		spinner.WithSpinner(spinner.Moon),
		spinner.WithStyle(Cur.Spinner))
}

// Table generates the skeleton of a properly styled table
func Table() *table.Table {
	tbl := table.New().
		Border(Cur.TableSty.BorderType).
		BorderStyle(Cur.TableSty.BorderStyle).
		StyleFunc(func(row, col int) lipgloss.Style {
			// row 0 is the header
			// (weave.ToTable feeds it in as an ordinary row so it can wrap. See TableColumnContentWidth)
			// Body-row parity is shifted by one to compensate, so the first body row still renders as it did before.
			if row == 0 {
				return Cur.TableSty.HeaderCells
			}
			if row%2 == 1 {
				return Cur.TableSty.EvenCells
			}
			return Cur.TableSty.OddCells
		}).BorderRow(true)

	return tbl
}

// TableColumnContentWidth returns the usable content width (in columns) for a single table
// cell under the current stylesheet, after accounting for TableSty.EvenCells's fixed column
// width and horizontal padding. Used to pre-wrap header text so it fits within the same width
// its column renders at, as opposed to it getting truncated.
// Returns 0 if the current stylesheet does not lock columns to a fixed width (ex: Plain()),
// in which case header pre-wrapping should get skipped.
func TableColumnContentWidth() int {
	w := Cur.TableSty.EvenCells.GetWidth()

	if w <= 0 {
		return 0
	}

	if content := w - Cur.TableSty.EvenCells.GetHorizontalPadding(); content > 0 {
		return content
	}

	return 0
}

// NewList creates and returns a new list.Model with customized defaults.
// items must fit the listsupport.Item interface in order to be used with the delegate. However,
// because Go cannot interface arrays, you must pass in your items as []list.Item.
func NewList(items []list.Item, width, height int, singular, plural string) list.Model {
	// update the styles on the default delegate to wrap properly
	dlg := list.NewDefaultDelegate()
	dlg.Styles.SelectedTitle = dlg.Styles.SelectedTitle.Foreground(Cur.PrimaryText.GetForeground())
	dlg.Styles.SelectedDesc = dlg.Styles.SelectedDesc.Foreground(Cur.SecondaryText.GetForeground())

	l := list.New(items, dlg, width, height)
	// list.DefaultKeyMap, but has the quits removed and conflicting filter keys reassigned.
	hotkeys.ApplyToList(&l.KeyMap)
	l.SetSpinner(spinner.Moon)
	l.SetStatusBarItemName(singular, plural)
	l.SetShowTitle(false)

	l.StatusMessageLifetime = StatusMessageLifetime

	return l
}

// The ListItem interface defines the basic values an item must be able to provide prior to casting to list.ListItem for NewList().
// list will cast the item to this interface when interacting with it.
type ListItem interface {
	Title() string
	Description() string
	FilterValue() string
}
