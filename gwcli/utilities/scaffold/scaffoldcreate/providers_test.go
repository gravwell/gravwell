/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package scaffoldcreate_test

import (
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/gravwell/gravwell/v4/gwcli/bubbles/multiselectlist"
	"github.com/gravwell/gravwell/v4/gwcli/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/testsupport"
	"github.com/gravwell/gravwell/v4/gwcli/stylesheet"
	"github.com/gravwell/gravwell/v4/gwcli/stylesheet/hotkeys"
	"github.com/gravwell/gravwell/v4/gwcli/stylesheet/sigils"
	"github.com/gravwell/gravwell/v4/gwcli/utilities/scaffold/scaffoldcreate"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The hint displayed beneath the text area while it has taken over the pane.
// It is focus-dependent: space/↵ only press the "return" button once the text area has been
// blurred. While the text area is focused they are ordinary text input and the only way out is
// walking the cursor off the content.
//
// The focused hint deliberately avoids promising "top/bottom line": hotkeys.MoveCursor gates on
// logical line, not visual row, so on wrapped content ↑/↓ can reach the button mid-paragraph.
const (
	wantTATakeoverHintFocused = sigils.UpDown + " past the content to reach return"
	wantTATakeoverHintBlurred = sigils.UpDown + " move • space/" + sigils.Enter + " return"
)

func TestTextProvider(t *testing.T) {
	t.Run("simple get set", func(t *testing.T) {
		t.Parallel()
		var customInitCalled bool
		p := scaffoldcreate.NewField("title0", false, &scaffoldcreate.TextProvider{
			CustomInit: func() textinput.Model {
				ti := stylesheet.NewTI("", true)
				ti.Width = 50
				customInitCalled = true
				return ti
			},
		})
		p.Provider.Initialize("def", false)
		if p.Provider.Get() != "def" {
			t.Fatal("failed to get default value out of provider")
		} else if !customInitCalled {
			t.Fatal("custom init was not called")
		}
		p.Provider.Set("new val")
		if p.Provider.Get() != "new val" {
			t.Fatal("failed to get set value out of provider")
		}
	})
	t.Run("full mother cycle + hook set args to alter the TI", func(t *testing.T) {
		t.Parallel()
		// tests that TextProvider both successfully applies a CustomSetArgs and operates as expected over the course of a full Mother cycle
		var (
			invocationCount = 0
			charLimit       = 2
		)
		provider := &scaffoldcreate.TextProvider{CustomSetArgs: func(m textinput.Model) textinput.Model {
			// count invocations and set the TI's char limit so we have something to check that TIs are being updated
			invocationCount += 1
			m.CharLimit = charLimit
			return m
		}}
		f := scaffoldcreate.NewField("invoke", false, provider)
		f.Flag.Shorthand = 't'
		var create string
		pair := scaffoldcreate.NewCreateAction("test",
			map[string]scaffoldcreate.Field{"t": f},
			func(fields map[string]scaffoldcreate.Field, fs *pflag.FlagSet) (id any, invalid string, err error) {
				create = fields["t"].Provider.Get()
				return 0, "", nil
			},
			scaffoldcreate.Options{})

		// manually execute SetArg
		f.Provider.SetArgs(0, 0)
		if invocationCount != 1 {
			t.Fatal("invocation count did not increment with SetArgs")
		}

		// manually execute Mother cycle
		testsupport.CheckSetArgs(t, pair.Model.SetArgs, &pflag.FlagSet{}, nil, 0, 0, false, nil, false)
		pair.Model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}}) // enter some characters into the field
		pair.Model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}})
		pair.Model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
		{
			v := pair.Model.View()
			// slice up the view and check for our inputs, limited to 2 by CharLimit
			_, after, found := strings.Cut(v, "invoke:")
			if !found {
				t.Fatal("failed to find field \"invoke\" in view:\n", testsupport.Uncloak(v))
			}
			before, _, _ := strings.Cut(after, "\n")
			if before = strings.TrimSpace(before); before != "ab" {
				t.Fatal("bad value after \"invoke\" field title:", testsupport.ExpectedActual("ab", before))
			}
		}
		pair.Model.Update(testsupport.SendHotkey(hotkeys.CursorDown))
		pair.Model.Update(testsupport.SendHotkey(hotkeys.Invoke)) // submit

		if create != "ab" { // create should have been set as part of submission
			t.Fatal("bad value from createFunc", testsupport.ExpectedActual("ab", create))
		}
		pair.Model.Reset()
		if x := provider.Get(); x != "" {
			t.Fatal("provider value not destroyed by Reset. Lingering value: ", x)
		}
		charLimit = 5

		testsupport.CheckSetArgs(t, pair.Model.SetArgs, &pflag.FlagSet{}, []string{"-t=Wo hui ying wen"}, 0, 0, false, nil, false)
		if x := provider.Get(); x != "Wo hu" { // should be limited by our CharLimit
			t.Fatal("bad value after second SetArgs", testsupport.ExpectedActual("Wo hu", x))
		}

	})
}

func TestTextProvider_RequiredSatisfaction(t *testing.T) {
	t.Run("required and empty is unsatisfied", func(t *testing.T) {
		p := scaffoldcreate.NewField("", true, &scaffoldcreate.TextProvider{})
		p.Provider.Initialize("", true)
		assert.NotEmpty(t, p.Provider.Satisfied())
		assert.Empty(t, p.Provider.Set("something"))
		assert.Empty(t, p.Provider.Satisfied())
	})
	t.Run("required with a default is satisfied immediately", func(t *testing.T) {
		p := scaffoldcreate.NewField("", true, &scaffoldcreate.TextProvider{})
		p.Provider.Initialize("the-default", true)
		assert.Empty(t, p.Provider.Satisfied())
	})
}

func TestPathProvider(t *testing.T) {
	t.Run("accept completion", func(t *testing.T) {
		// set PWD and create some files to test path completion against
		tDir := t.TempDir()
		t.Chdir(tDir)
		{
			f, err := os.Create("f1.txt")
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		{
			f, err := os.Create("f2.txt")
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
		{
			// directory with 3 files inside of it:
			// x1
			// x2
			// x3
			if err := os.Mkdir("xdir", 0755); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(path.Join("xdir", "x1.txt"))
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			f, err = os.Create(path.Join("xdir", "x2.txt"))
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			f, err = os.Create(path.Join("xdir", "x3.txt"))
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
		}

		provider := &scaffoldcreate.PathProvider{}
		f := scaffoldcreate.NewField("path", true, provider)
		pair := scaffoldcreate.NewCreateAction("test",
			map[string]scaffoldcreate.Field{"path": f},
			func(fields map[string]scaffoldcreate.Field, fs *pflag.FlagSet) (id any, invalid string, err error) {
				return 0, "", nil
			}, scaffoldcreate.Options{})
		testsupport.CheckSetArgs(t, pair.Model.SetArgs, &pflag.FlagSet{}, nil, 80, 60, false, nil, false)

		// before we enter anything, check for suggestions
		pair.Model.Update(nil)
		{
			v := pair.Model.View()
			lines := strings.Split(v, "\n")
			if len(lines) < 3 {
				t.Fatalf("unexpected line count while parsing view '%s'", testsupport.Uncloak(v))
			}
			// first line should be our field
			if _, _, found := strings.Cut(lines[0], "path:"); !found {
				t.Fatal("first line does not contain expected title. Line: ", lines[0])
			}
			// second line should contain our completions
			lines[1] = strings.TrimSpace(lines[1])
			wantSuggestions := []string{"f1.txt", "f2.txt", "xdir"}
			if suggestions := strings.Split(lines[1], " "); !slices.Equal(suggestions, wantSuggestions) {
				t.Fatal(testsupport.ExpectedActual(wantSuggestions, suggestions))
			}
		}

		t.Run("completion of partial values", func(t *testing.T) {
			testsupport.TypeUpdate(pair.Model.Update, "f1")
			pair.Model.Update(testsupport.SendHotkey(hotkeys.Complete))
			if val := provider.Get(); val != "f1.txt" {
				t.Fatal("autocomplete failed", testsupport.ExpectedActual("f1.txt", val))
			}
			// clear
			provider.Set("")
			// test manual autocompletion to a file in a subdirectory
			testsupport.TypeUpdate(pair.Model.Update, "xdir/x1")
			pair.Model.Update(testsupport.SendHotkey(hotkeys.Complete))
			if val := provider.Get(); val != "xdir/x1.txt" {
				t.Fatal("autocomplete failed", testsupport.ExpectedActual("xdir/x1.txt", val))
			}
		})

	})
}

func TestPathProviderTildeExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if f, err := os.Create(path.Join(home, "somefile")); err != nil {
		t.Fatal(err)
	} else {
		f.Close()
	}

	provider := &scaffoldcreate.PathProvider{}
	provider.Initialize("", false)

	provider.Set("~/somefile")
	want := path.Join(home, "somefile")
	if got := provider.Get(); got != want {
		t.Fatal("tilde value was not expanded", testsupport.ExpectedActual(want, got))
	}

	provider.Set("~weird")
	if got := provider.Get(); got != "~weird" {
		t.Fatal("unsupported tilde form should be returned unchanged", testsupport.ExpectedActual("~weird", got))
	}
}

func TestPathProvider_RequiredSatisfaction(t *testing.T) {
	t.Run("required and empty is unsatisfied", func(t *testing.T) {
		p := scaffoldcreate.NewField("", true, &scaffoldcreate.PathProvider{})
		p.Provider.Initialize("", true)
		assert.NotEmpty(t, p.Provider.Satisfied())
		assert.Empty(t, p.Provider.Set("/some/path"))
		assert.Empty(t, p.Provider.Satisfied())
	})
	t.Run("required with a default is satisfied immediately", func(t *testing.T) {
		p := scaffoldcreate.NewField("", true, &scaffoldcreate.PathProvider{})
		p.Provider.Initialize("/the/default", true)
		assert.Empty(t, p.Provider.Satisfied())
	})
}

func TestMSLProvider(t *testing.T) {
	// Spin up an MSL as a Field and test that it can:
	// 1. enter takeover mode
	// 2. select and deselect items
	// 3. exit takeover mode
	// 4. and fetch selected items
	t.Parallel()
	items := []multiselectlist.SelectableItem[string]{
		&multiselectlist.DefaultSelectableItem[string]{Title_: "1", Description_: "desc1", ID_: "one"},
		&multiselectlist.DefaultSelectableItem[string]{Title_: "2", Description_: "desc2", ID_: "two"},
		&multiselectlist.DefaultSelectableItem[string]{Title_: "3", Description_: "desc3", Selected_: true, ID_: "three"},
	}

	t.Run("hide description", func(t *testing.T) {
		baseProvider := scaffoldcreate.NewMSLProvider(items,
			scaffoldcreate.MSLOptions{ListOptions: multiselectlist.Options{HideDescription: true}},
		)
		f := scaffoldcreate.NewField("msl", true, baseProvider)
		f.Provider.Initialize("", false)
		f.Provider.SetArgs(40, 20)
		// enter takeover mode
		_, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select))
		if !takeover {
			t.Fatal("failed to enter takeover mode")
		}
		kind, view, _ := f.Provider.View(true, 40)
		if kind != scaffoldcreate.Takeover {
			t.Error("incorrect view kind", testsupport.ExpectedActual(scaffoldcreate.Takeover, kind))
		}
		want := testsupport.LinesTrimSpace(`   List                                                               
                                                                      
  3 items                                                             
                                                                      
│ [ ] 1                                                               
                                                                      
  [ ] 2                                                               
                                                                      
  [✓] 3                                                               
                                                                      
                                                                      
                                                                      
                                                                      
                                                                      
                                                                      
                                                                      
                                                                      
                                                                      
                                                                      
  ↑ cursor up • ↓ cursor down • \ filter • shift+← clear filter • ↹ accept • ctrl+\ cancel filter • esc quit • ? more
  space select • ↵ continue`)
		if view = testsupport.LinesTrimSpace(view); view != want {
			t.Fatal("incorrect no descriptions view", testsupport.ExpectedActual(testsupport.Uncloak(want), testsupport.Uncloak(view)))
		}

	})

	var f scaffoldcreate.Field
	{
		baseProvider := scaffoldcreate.NewMSLProvider(items,
			scaffoldcreate.MSLOptions{ListOptions: multiselectlist.Options{}},
		)
		baseProvider.RequireAtLeast = 2
		f = scaffoldcreate.NewField("msl", true, baseProvider)
	}

	f.Provider.Initialize(f.DefaultValue, f.Required)

	t.Run("set nonexistent value", func(t *testing.T) {
		// set dne
		if invalid := f.Provider.Set("does not exist"); invalid == "" {
			t.Fatal("successfully set nonexistent value")
		}
	})

	// initial get should only return the preselected item
	selected := f.Provider.Get()
	if selected != "three" {
		t.Fatal("incorrect selected", testsupport.ExpectedActual("three", selected))
	}
	// with only a single item selected, the field should be unsatisfied
	if invalid := f.Provider.Satisfied(); invalid == "" {
		t.Fatal("Provider should be unsatisfied due to only having a single item selected")
	}
	t.Run("do not enter takeover mode if unselected", func(t *testing.T) {
		// an update that *would* invoke takeover mode should be ignored if not selected
		_, takeover := f.Provider.Update(false, testsupport.SendHotkey(hotkeys.Select))
		if takeover {
			t.Error("takeover mode entered while not selected")
		}
		kind, _, _ := f.Provider.View(false, 80)
		if kind == scaffoldcreate.Takeover {
			t.Error("view believed it was in takeover mode")
		}
	})
	t.Run("enter takeover mode when selected", func(t *testing.T) {
		clilog.InitializeFromArgs(nil) // ensure the logger is spinning
		_, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select))
		if !takeover {
			t.Fatal("failed to enter takeover mode while selected")
		}
		kind, _, _ := f.Provider.View(true, 80)
		if kind != scaffoldcreate.Takeover {
			t.Error("view did not believe it was in takeover mode")
		}
		t.Run("select all the first 2 items; deselect the last item", func(t *testing.T) {
			// select the first item
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select)); !takeover {
				t.Fatal("update after first item exited takeover mode")
			}
			if inv := f.Provider.Satisfied(); inv != "" {
				t.Errorf("provider is not satisfied despite 2 items being selected. Reason: %s", inv)
			}
			// select the second item
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.CursorDown)); !takeover {
				t.Fatal("update during second item exited takeover mode")
			}
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select)); !takeover {
				t.Fatal("update after second item exited takeover mode")
			}
			if inv := f.Provider.Satisfied(); inv != "" {
				t.Errorf("provider is not satisfied despite 3 items being selected. Reason: %s", inv)
			}
			// deselect the third item
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.CursorDown)); !takeover {
				t.Fatal("update during third item exited takeover mode")
			}
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select)); !takeover {
				t.Fatal("update after third item exited takeover mode")
			}
			if inv := f.Provider.Satisfied(); inv != "" {
				t.Errorf("provider is not satisfied despite 2 items being selected. Reason: %s", inv)
			}
			// ensure view agrees we are in takeover mode
			kind, _, _ := f.Provider.View(false, 80)
			if kind != scaffoldcreate.Takeover {
				t.Error("view did not believe it was in takeover mode")
			}
			if x := f.Provider.Get(); x != "one,two" {
				t.Error("incorrect selected items.", testsupport.ExpectedActual("one,two", x))
			}
		})
		t.Run("invoke to exit; ensure we can reenter", func(t *testing.T) {
			// exit the list
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Invoke)); takeover {
				t.Fatal("invoke hotkey did not trigger an exit")
			}
			// ensure view agrees we have left takeover mode
			if kind, _, _ := f.Provider.View(false, 80); kind == scaffoldcreate.Takeover {
				t.Error("view believes it is still in takeover mode")
			}
			// reenter the list
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select)); !takeover {
				t.Fatal("failed to reenter takeover mode")
			}
			// ensure view agrees we are in takeover mode
			if kind, _, _ := f.Provider.View(false, 80); kind != scaffoldcreate.Takeover {
				t.Error("view did not believe it was in takeover mode")
			}
			// move around a bit
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.CursorUp)); !takeover {
				t.Fatal("incorrect time to leave takeover mode")
			}
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.CursorUp)); !takeover {
				t.Fatal("incorrect time to leave takeover mode")
			}
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.CursorDown)); !takeover {
				t.Fatal("incorrect time to leave takeover mode")
			}
			// ensure view agrees we are in takeover mode
			if kind, _, _ := f.Provider.View(false, 80); kind != scaffoldcreate.Takeover {
				t.Error("view did not believe it was in takeover mode")
			}
			// exit the list
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Invoke)); takeover {
				t.Fatal("invoke hotkey did not trigger an exit")
			}
			// ensure view agrees we have left takeover mode
			if kind, _, _ := f.Provider.View(false, 80); kind == scaffoldcreate.Takeover {
				t.Error("view believes it is still in takeover mode")
			}
		})
	})
}

// tests thats MSLs operate as normal when no list is given at create time.
// A common scenario: list is composed of options that are queried from the server and thus not available until SetArgs.
func TestMSLProviderLateBinding(t *testing.T) {
	t.Parallel()
	var f scaffoldcreate.Field
	items := []multiselectlist.SelectableItem[string]{
		&multiselectlist.DefaultSelectableItem[string]{Title_: "1", Description_: "desc1", ID_: "one"},
	}
	{
		baseProvider := scaffoldcreate.NewMSLProvider(nil, scaffoldcreate.MSLOptions{
			SetArgsInsertItems: func(currentItems []multiselectlist.SelectableItem[string]) (_ []multiselectlist.SelectableItem[string]) {
				return items // reset to current state of items array
			},
		})
		baseProvider.RequireAtMost = 2
		f = scaffoldcreate.NewField("msl", true, baseProvider)
	}

	f.Provider.Initialize("", false)
	if selected := f.Provider.Get(); selected != "" { // just making sure this doesn't panic
		t.Errorf("selected contains data: %v", selected)
	}
	f.Provider.SetArgs(80, 60)
	if invalid := f.Provider.Set("one"); invalid != "" {
		t.Error("failed to mark \"one\" as selected: ", invalid)
	} else if selected := f.Provider.Get(); selected != "one" {
		t.Error("incorrect selected items after selecting item one")
	}

	// reroll, check that the list was updated properly
	items = []multiselectlist.SelectableItem[string]{
		&multiselectlist.DefaultSelectableItem[string]{Title_: "1", Description_: "desc1", ID_: "one"},
		&multiselectlist.DefaultSelectableItem[string]{Title_: "2", Description_: "desc2", ID_: "two"},
	}
	f.Provider.Reset()
	f.Provider.SetArgs(80, 60)
	if selected := f.Provider.Get(); selected != "" { // one should have been reset to unselected
		t.Error("incorrect selected state after setting args again", testsupport.ExpectedActual("", selected))
	}
	// try to set both
	if invalid := f.Provider.Set("one"); invalid != "" {
		t.Error("failed to mark \"one\" as selected: ", invalid)
	}
	if invalid := f.Provider.Set("two"); invalid != "" {
		t.Error("failed to mark \"two\" as selected: ", invalid)
	}
	if selected := f.Provider.Get(); selected != "one,two" { // one should have been reset to unselected
		t.Error("incorrect selected state after setting args again", testsupport.ExpectedActual("one,two", selected))
	}

}

func TestBooleanProvider(t *testing.T) {
	t.Run("get/set, satisfied", func(t *testing.T) {
		t.Parallel()
		p := scaffoldcreate.NewField("reaper", false, &scaffoldcreate.BoolProvider{})
		p.Provider.Initialize("unused", false)

		if invalid := p.Provider.Satisfied(); invalid != "" {
			t.Error("bool providers should never be unsatisfied")
		}

		// get default
		if b, err := strconv.ParseBool(p.Provider.Get()); err != nil {
			t.Fatal(err)
		} else if b {
			t.Error("checkbox should be false")
		}

		if invalid := p.Provider.Set("true"); invalid != "" {
			t.Fatalf("failed to set: %s", invalid)
		}
		// get the set value
		if b, err := strconv.ParseBool(p.Provider.Get()); err != nil {
			t.Fatal(err)
		} else if !b {
			t.Error("checkbox should be true")
		}

		if invalid := p.Provider.Satisfied(); invalid != "" {
			t.Error("bool providers should never be unsatisfied")
		}
	})
	t.Run("full mother cycle with initial value", func(t *testing.T) {
		t.Parallel()
		initial := true
		f := scaffoldcreate.Field{Title: "chelicerate", Required: false, DefaultValue: strconv.FormatBool(initial), Provider: &scaffoldcreate.BoolProvider{}}
		f.Provider.Initialize(f.DefaultValue, false)

		// get default
		if b, err := strconv.ParseBool(f.Provider.Get()); err != nil {
			t.Fatal(err)
		} else if !b {
			t.Error("checkbox should be true")
		}
		// run a cycle
		f.Provider.SetArgs(0, 0)
		f.Provider.Update(false, nil)
		f.Provider.View(false, 0)
		if b, err := strconv.ParseBool(f.Provider.Get()); err != nil {
			t.Fatal(err)
		} else if b != initial {
			t.Fatal("provider is no longer initial value", testsupport.ExpectedActual(initial, b))
		}
		f.Provider.Reset()
		if b, err := strconv.ParseBool(f.Provider.Get()); err != nil {
			t.Fatal(err)
		} else if b != initial {
			t.Fatal("provider is no longer initial value", testsupport.ExpectedActual(initial, b))
		}
		// run a cycle, but change the value this time
		f.Provider.SetArgs(0, 0)
		f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select))
		f.Provider.View(false, 0)
		if b, err := strconv.ParseBool(f.Provider.Get()); err != nil {
			t.Fatal(err)
		} else if b == initial {
			t.Fatal("provider is still initial value after toggling", testsupport.ExpectedActual(initial, b))
		}
		f.Provider.Reset()
		if b, err := strconv.ParseBool(f.Provider.Get()); err != nil {
			t.Fatal(err)
		} else if b != initial {
			t.Fatal("provider is not initial value after reset", testsupport.ExpectedActual(initial, b))
		}
	})
	t.Run("view", func(t *testing.T) {
		t.Parallel()
		f := scaffoldcreate.Field{Title: "ghost", Required: false, Provider: &scaffoldcreate.BoolProvider{}}
		f.Provider.Initialize("unused", false)
		f.Provider.SetArgs(0, 0)
		f.Provider.Update(false, nil)

		kind, view, sl := f.Provider.View(false, 0)
		want := stylesheet.Checkbox(false) // reminder: titles are added later, by scaffoldcreate
		if kind != scaffoldcreate.TitleValue {
			t.Error("bad kind", testsupport.ExpectedActual(scaffoldcreate.TitleValue, kind))
		}
		if sl != "" {
			t.Errorf("why does second line have a value? '%s'", sl)
		}
		if want != view {
			t.Error("incorrect view (whitespace stripped)", testsupport.ExpectedActual(want, view))
		}

	})
}

func TestNumberProvider(t *testing.T) {
	t.Run("get/set, satisfied", func(t *testing.T) {
		t.Parallel()
		p := scaffoldcreate.NewField("", false, &scaffoldcreate.NumberProvider{})
		p.Provider.Initialize("", false)

		assert.Empty(t, p.Provider.Satisfied(), "without a default value, port should be valid (0)")
		assert.Equal(t, "0", p.Provider.Get(), "without a default value, port should default to 0")

		// set a valid value
		assert.Empty(t, p.Provider.Set("5001"))
		// get the set value
		assert.Equal(t, "5001", p.Provider.Get())
		// check that the field is satisfied
		assert.Empty(t, p.Provider.Satisfied())

		assert.NotEmpty(t, p.Provider.Set("01 non-number 65"))
		// get the originally set value
		assert.Equal(t, "5001", p.Provider.Get())
		// check that the field is satisfied
		assert.Empty(t, p.Provider.Satisfied())
	})
	t.Run("full mother cycle with initial value", func(t *testing.T) {
		t.Parallel()
		initial := "-15"
		f := scaffoldcreate.Field{Title: "chelicerate", Required: false, DefaultValue: initial, Provider: &scaffoldcreate.NumberProvider{}}
		f.Provider.Initialize(f.DefaultValue, false)
		f.Provider.ToggleFocus(true)

		// get default
		assert.Equal(t, "-15", f.Provider.Get())
		// run a cycle
		f.Provider.SetArgs(0, 0)
		f.Provider.Update(false, nil)
		f.Provider.View(false, 0)
		assert.Equal(t, "-15", f.Provider.Get(), "provider is no longer initial value")

		// check default survives a reset
		f.Provider.Reset()
		assert.Equal(t, "-15", f.Provider.Get(), "provider is no longer initial value")

		// run a cycle, but change the value this time
		f.Provider.SetArgs(0, 0)
		for range 3 { // delete initial value
			f.Provider.Update(true, tea.KeyMsg{Type: tea.KeyBackspace})
		}
		for _, r := range "-99" {
			f.Provider.Update(true, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		f.Provider.View(false, 0)
		assert.Equal(t, "-99", f.Provider.Get(), "provider does not have updated value")

		f.Provider.Reset()
		assert.Equal(t, "-15", f.Provider.Get(), "provider was not reset to initial value")
	})
	t.Run("required and empty is unsatisfied", func(t *testing.T) {
		t.Parallel()
		p := scaffoldcreate.NewField("", true, &scaffoldcreate.NumberProvider{})
		p.Provider.Initialize("", true)
		assert.NotEmpty(t, p.Provider.Satisfied(), "a required field with no default should not be satisfied by its 0 fallback")
		assert.Equal(t, "0", p.Provider.Get())

		assert.Empty(t, p.Provider.Set("42"))
		assert.Empty(t, p.Provider.Satisfied())
	})
	t.Run("non-numeric input is still rejected regardless of required", func(t *testing.T) {
		t.Parallel()
		p := scaffoldcreate.NewField("", true, &scaffoldcreate.NumberProvider{})
		p.Provider.Initialize("", true)
		assert.NotEmpty(t, p.Provider.Set("not-a-number"))
	})
}

func TestTextAreaProvider(t *testing.T) {
	t.Parallel()

	t.Run("full cycle, no modifiers set", func(t *testing.T) {
		baseProvider := &scaffoldcreate.TextAreaProvider{}
		f := scaffoldcreate.NewField("test", false,
			baseProvider,
		)
		t.Run("the basics", func(t *testing.T) {
			f.Provider.Initialize("my default value", false)
			assert.Equal(t, "my default value", f.Provider.Get())
			f.Provider.Set("my second value")
			assert.Equal(t, "my second value", f.Provider.Get())
		})
		t.Run("full cycle", func(t *testing.T) {
			f.Provider.SetArgs(50, 20)
			_, takeover := f.Provider.Update(false, nil)
			assert.False(t, takeover)
			vk, val, second := f.Provider.View(false, 0)
			assert.Equal(t, scaffoldcreate.TitleValue, vk)
			actual, actualSecond := scaffoldcreate.DefaultTextAreaUnselectedText(false)
			assert.Equal(t, actual, val)
			assert.Equal(t, actualSecond, second)
			assert.Equal(t, "", f.Provider.Satisfied())
			// now check when selected
			vk, val, second = f.Provider.View(true, 0)
			assert.Equal(t, scaffoldcreate.TitleValue, vk)
			actual, actualSecond = scaffoldcreate.DefaultTextAreaUnselectedText(true)
			assert.Equal(t, actual, val)
			assert.Equal(t, actualSecond, second)
			assert.Equal(t, "", f.Provider.Satisfied())
		})
		t.Run("takeover mode", func(t *testing.T) {
			// enter takeover mode
			_, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select))
			assert.True(t, takeover)
			// make sure view agrees
			vk, val, second := f.Provider.View(true, 0)
			assert.Equal(t, scaffoldcreate.Takeover, vk)
			assert.Empty(t, second)
			// the takeover pane replaces the form's hotkey legend, so it must carry its own hint;
			// without it, the user has no indication of how to get back out.
			// Takeover focuses the text area, so the hint must be the focused variant.
			assert.Contains(t, val, wantTATakeoverHintFocused, testsupport.Uncloak(val))
			assert.NotContains(t, val, wantTATakeoverHintBlurred, testsupport.Uncloak(val))

			// pass a message into the TA
			f.Provider.Update(true, tea.KeyMsg{Type: tea.KeyEnter})
			for _, r := range "a multiline" {
				msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
				f.Provider.Update(true, msg)
			}
			f.Provider.Update(true, tea.KeyMsg{Type: tea.KeyEnter})
			for _, r := range "sentence" {
				msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
				f.Provider.Update(true, msg)
			}

			// exit takeover mode.
			// down from the last line walks the cursor off the text area and onto the return button
			_, takeover = f.Provider.Update(true, testsupport.SendHotkey(hotkeys.CursorDown))
			assert.True(t, takeover, "leaving the text area should not leave takeover mode")
			// blurred, the hint should now advertise space/↵ as the way out
			_, val, _ = f.Provider.View(true, 0)
			assert.Contains(t, val, wantTATakeoverHintBlurred, testsupport.Uncloak(val))
			assert.NotContains(t, val, wantTATakeoverHintFocused, testsupport.Uncloak(val))

			_, takeover = f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Invoke))
			assert.False(t, takeover)

			// we should get 3 lines: the two we installed and the default value (as we never back-spaced)
			{
				val := f.Provider.Get()
				lines := strings.Split(strings.TrimSpace(val), "\n")
				assert.Equal(t, []string{"my second value", "a multiline", "sentence"}, lines)
			}
		})
	})
}

// Values set from flags (ex: secrets create --value "$(cat key.pem)") or pasted interactively
// must reach Get verbatim.
// Known exceptions: \r becomes \n, tabs become 4 spaces, and other control characters are dropped.
func TestTextAreaProvider_KeepsValue(t *testing.T) {
	t.Parallel()
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" +
		strings.Repeat("MIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun\n", 25) +
		"-----END RSA PRIVATE KEY-----\n"
	tests := map[string]string{
		"pem with trailing newline": pem,
		// textarea.MaxHeight (99) is display-only; make sure it never truncates content
		"more lines than MaxHeight": strings.Repeat(pem, 5),
		"single long line":          strings.Repeat("QUJD", 2000),
		"blank lines and padding":   "\n\n  leading\n\n\ntrailing  \n\n",
		"unicode":                   "héllo 世界 🔑 é ﷽",
		"shell metacharacters":      `'single' "double" \back\slash $HOME ` + "`tick` ; | & > < * ? ~ # !",
		"whitespace only":           "   \n ",
	}
	newProvider := func() scaffoldcreate.FieldProvider {
		f := scaffoldcreate.NewField("", false, &scaffoldcreate.TextAreaProvider{})
		f.Provider.Initialize("", false)
		// narrow, as in a real terminal, so soft-wrapping must not leak into the value
		f.Provider.SetArgs(40, 20)
		return f.Provider
	}
	for name, val := range tests {
		t.Run(name+"/set", func(t *testing.T) {
			p := newProvider()
			assert.Empty(t, p.Set(val))
			assert.Equal(t, val, p.Get())
		})
		t.Run(name+"/paste", func(t *testing.T) {
			p := newProvider()
			_, takeover := p.Update(true, testsupport.SendHotkey(hotkeys.Select))
			require.True(t, takeover)
			// bracketed paste arrives as a single KeyMsg holding the whole clipboard
			p.Update(true, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(val), Paste: true})
			assert.Equal(t, val, p.Get())
		})
	}
}

func TestTextAreaProvider_RequiredSatisfaction(t *testing.T) {
	t.Run("required and empty is unsatisfied", func(t *testing.T) {
		p := scaffoldcreate.NewField("", true, &scaffoldcreate.TextAreaProvider{})
		p.Provider.Initialize("", true)
		assert.NotEmpty(t, p.Provider.Satisfied())
		assert.Empty(t, p.Provider.Set("content"))
		assert.Empty(t, p.Provider.Satisfied())
	})
	t.Run("required with a default is satisfied immediately", func(t *testing.T) {
		p := scaffoldcreate.NewField("", true, &scaffoldcreate.TextAreaProvider{})
		p.Provider.Initialize("the default body", true)
		assert.Empty(t, p.Provider.Satisfied())
	})
}

// The takeover hint used to claim "space/↵ return" unconditionally, but Update() only treats those
// keys as the return button once the text area has been blurred; while it is focused they are
// ordinary text input that silently lands in the user's content.
// Walks a full takeover: type the key while focused (content grows, takeover holds), step off the
// text area onto the return button, then press the same key to actually leave.
func TestTextAreaProviderTakeoverFocus(t *testing.T) {
	t.Parallel()

	const initial = "content"

	tests := []struct {
		name string // description of this test case
		// a keypress that presses the return button while the text area is blurred
		key tea.KeyMsg
		// the provider's value after that key is fed to the focused text area
		wantValue string
	}{
		// note the runes: bubbletea populates them for a real space keypress, which is exactly why
		// the text area consumes it as input rather than as a button press
		{"space", tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}, initial + " "},
		{"enter", tea.KeyMsg{Type: tea.KeyEnter}, initial + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := scaffoldcreate.NewField("test", false, &scaffoldcreate.TextAreaProvider{})
			f.Provider.Initialize(initial, false)
			f.Provider.SetArgs(50, 20)

			// enter takeover mode; doing so focuses the text area
			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select)); !takeover {
				t.Fatal("failed to enter takeover mode")
			}

			// while focused, the key is just text input
			_, takeover := f.Provider.Update(true, tt.key)
			assert.True(t, takeover, "%s exited takeover mode while the text area was focused", tt.name)
			assert.Equal(t, tt.wantValue, f.Provider.Get(), "%s was not taken as text input", tt.name)
			vk, val, _ := f.Provider.View(true, 0)
			assert.Equal(t, scaffoldcreate.Takeover, vk)
			assert.Contains(t, val, wantTATakeoverHintFocused, testsupport.Uncloak(val))
			assert.NotContains(t, val, wantTATakeoverHintBlurred, testsupport.Uncloak(val))

			// the cursor sits on the last line, so down moves off the text area and onto the button
			_, takeover = f.Provider.Update(true, testsupport.SendHotkey(hotkeys.CursorDown))
			assert.True(t, takeover, "reaching the return button should not leave takeover mode")
			vk, val, _ = f.Provider.View(true, 0)
			assert.Equal(t, scaffoldcreate.Takeover, vk)
			assert.Contains(t, val, wantTATakeoverHintBlurred, testsupport.Uncloak(val))
			assert.NotContains(t, val, wantTATakeoverHintFocused, testsupport.Uncloak(val))

			// blurred, the same key presses the return button instead of typing
			_, takeover = f.Provider.Update(true, tt.key)
			assert.False(t, takeover, "%s did not press the return button while blurred", tt.name)
			if vk, _, _ := f.Provider.View(true, 0); vk == scaffoldcreate.Takeover {
				t.Error("view still believes it is in takeover mode")
			}
			assert.Equal(t, tt.wantValue, f.Provider.Get(), "pressing the return button altered the value")
		})
	}
}

// ESC (Mother.unsetAction) calls Reset() directly instead of exiting takeover mode
// through Update(), so Reset() must clear the provider's takeover flag itself. Otherwise
// View() and Update() keep treating the field as if it still owns the pane the next time
// it's used.
func TestTextAreaProviderResetClearsTakeover(t *testing.T) {
	t.Parallel()

	f := scaffoldcreate.NewField("test", false, &scaffoldcreate.TextAreaProvider{})
	f.Provider.Initialize("initial", false)
	f.Provider.SetArgs(50, 20)

	// enter takeover mode, as pressing [space] would
	if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select)); !takeover {
		t.Fatal("failed to enter takeover mode")
	}
	if vk, _, _ := f.Provider.View(true, 0); vk != scaffoldcreate.Takeover {
		t.Fatal("expected to be in takeover mode before Reset")
	}

	// simulate ESC out of the action
	f.Provider.Reset()

	if vk, _, _ := f.Provider.View(true, 0); vk == scaffoldcreate.Takeover {
		t.Error("Reset() did not clear takeover mode; View() still reports Takeover")
	}
	// an ordinary keystroke (not the select hotkey) should not be swallowed as takeover input
	if _, takeover := f.Provider.Update(true, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}}); takeover {
		t.Error("Reset() did not clear takeover mode; Update() still routes input to the takeover pane")
	}
}

// TestTextAreaProviderTakeoverSingleLineBothArrowsExit checks the case the focused hint's wording
// leans on: for an empty/single-line text area, top and bottom are the same line, so BOTH ↑ and ↓
// must reach the return button, not just ↓ (the only direction the other takeover tests exercise).
func TestTextAreaProviderTakeoverSingleLineBothArrowsExit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		key  tea.KeyMsg
	}{
		{"up", testsupport.SendHotkey(hotkeys.CursorUp)},
		{"down", testsupport.SendHotkey(hotkeys.CursorDown)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := scaffoldcreate.NewField("test", false, &scaffoldcreate.TextAreaProvider{})
			f.Provider.Initialize("", false) // empty: a single, zero-length logical line
			f.Provider.SetArgs(50, 20)

			if _, takeover := f.Provider.Update(true, testsupport.SendHotkey(hotkeys.Select)); !takeover {
				t.Fatal("failed to enter takeover mode")
			}
			vk, val, _ := f.Provider.View(true, 0)
			assert.Equal(t, scaffoldcreate.Takeover, vk)
			assert.Contains(t, val, wantTATakeoverHintFocused, testsupport.Uncloak(val))

			_, takeover := f.Provider.Update(true, tt.key)
			assert.True(t, takeover, "%s should reach the return button, not exit takeover", tt.name)
			vk, val, _ = f.Provider.View(true, 0)
			assert.Equal(t, scaffoldcreate.Takeover, vk)
			assert.Contains(t, val, wantTATakeoverHintBlurred, testsupport.Uncloak(val))
			assert.NotContains(t, val, wantTATakeoverHintFocused, testsupport.Uncloak(val))
		})
	}
}
