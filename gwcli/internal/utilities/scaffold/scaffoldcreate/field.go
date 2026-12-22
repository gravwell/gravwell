/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package scaffoldcreate

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/gravwell/gravwell/v4/gwcli/internal/clilog"
	"github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet"
	ft "github.com/gravwell/gravwell/v4/gwcli/internal/stylesheet/flagtext"
	"github.com/gravwell/gravwell/v4/gwcli/internal/utilities/validate"

	"github.com/spf13/pflag"
)

// FlagConfig defines settings for customizing how the flag for this field is displayed and handled.
// All flag configuration is optional.
type FlagConfig struct {
	Name      string // Longform flag (ex: --flagname).
	Usage     string // Description displayed with -h.
	Shorthand rune   // Shortform flag (ex: -f). Omitted if unset.
}

// A Field defines a single data point that will be passed to the create function.
type Field struct {
	// user-facing identifier of this field.
	Title string
	// This field must be populated prior to calling createFunc.
	// Ineffectual for BoolProviders.
	Required     bool
	Flag         FlagConfig // OPTIONAL. Control how this field's flag is handled.
	DefaultValue string     // OPTIONAL. Default flag and TI value
	Order        int        // OPTIONAL. Top-Down (highest to lowest) display order of this field.

	Provider FieldProvider
}

// NewField composes a Field from the required parameters.
func NewField(title string, required bool, provider FieldProvider) Field {
	return Field{Title: title, Required: required, Provider: provider}
}

// Returns a FlagSet built from the given fields.
//
// If Flag.Name is empty, it will be derived from Title.
//
// All flags are read as strings (subject to change).
func generateFlagSetFromFields(fields map[string]Field) pflag.FlagSet {
	var flags pflag.FlagSet
	for key, f := range fields {
		if f.Flag.Name == "" {
			f.Flag.Name = ft.DeriveFlagName(f.Title) // sanitize
		} else {
			f.Flag.Name = ft.DeriveFlagName(f.Flag.Name) // sanitize
		}

		fields[key] = f

		// install flag
		if _, isBoolParam := f.Provider.(*BoolProvider); isBoolParam { // as bool
			// install flag
			if f.Flag.Shorthand != 0 {
				flags.BoolP(f.Flag.Name, string(f.Flag.Shorthand), false, f.Flag.Usage)
			} else {
				flags.Bool(
					f.Flag.Name,
					false,
					f.Flag.Usage)
			}
		} else { // as string
			// install flag
			if f.Flag.Shorthand != 0 {
				flags.StringP(f.Flag.Name, string(f.Flag.Shorthand), f.DefaultValue, f.Flag.Usage)
			} else {
				flags.String(
					f.Flag.Name,
					f.DefaultValue, // default flag value
					f.Flag.Usage)
			}
		}

	}

	return flags
}

// Attempts to set flag values into their respective fields.
// Returns a list of required fields that did not recieve values and the first Set error that occurred (if one did).
//
// The caller must invoke Provider.SetArgs on every field before calling setValuesFromFlags, since
// a required field may be satisfied entirely by SetArgs-driven prepopulation rather than an
// explicit flag.
func setValuesFromFlags(fs *pflag.FlagSet, fields map[string]Field) (missingRequireds []string, err error) {
	if !fs.Parsed() {
		clilog.Writer.Errorf("attempted to set values from unparsed flagset")
		return nil, clilog.ErrInternal{}
	}
	for key := range fields {
		flagName := fields[key].Flag.Name
		changed := fs.Changed(flagName)
		// BoolProviders require special handling:
		// 1. They cannot be required as what would the point be?
		// 2. Bool flags must be handled as standalones; they must not interfere with other flags.
		_, isBoolProvider := fields[key].Provider.(*BoolProvider)

		// An explicit flag should always take priority over whatever SetArgs populated.
		if changed {
			var v string
			if isBoolProvider {
				b, err := fs.GetBool(flagName)
				if err != nil {
					return nil, err
				}
				v = strconv.FormatBool(b)
			} else if v, err = fs.GetString(flagName); err != nil {
				return nil, err
			}

			if invalid := fields[key].Provider.Set(v); invalid != "" {
				return nil, fmt.Errorf("%s is not a valid input to --%s: %s", v, fields[key].Flag.Name, invalid)
			}
		}

		// A required field is missing if it has no value and/or Satisfied() reports a problem.
		// Checking Satisfied() (not just Get()) ensures a field satisfied by SetArgs-driven
		// prepopulation (rather than an explicit flag) is not misreported as missing. This
		// mirrors createModel.checkSatisfaction's required check.
		if fields[key].Required && !isBoolProvider &&
			(fields[key].Provider.Get() == "" || fields[key].Provider.Satisfied() != "") {
			missingRequireds = append(missingRequireds, fields[key].Flag.Name)
		}
	}
	return missingRequireds, nil
}

// FieldName returns a struct suited for Name inputs.
// Order == 100.
func FieldName(singular string) Field {
	return Field{
		Title:    ft.Name.Name(),
		Required: true,
		Flag: FlagConfig{
			Name:      ft.Name.Name(),
			Usage:     ft.Name.Usage(singular),
			Shorthand: rune(ft.Name.Shorthand()[0]),
		},
		Order:    100,
		Provider: &TextProvider{},
	}
}

// FieldDescription returns a struct suited for Description inputs.
// Order == 90.
func FieldDescription(singular string) Field {
	return Field{
		Title:    ft.Description.Name(),
		Required: false,
		Flag: FlagConfig{
			Name:      ft.Description.Name(),
			Usage:     ft.Description.Usage(singular),
			Shorthand: rune(ft.Description.Shorthand()[0]),
		},
		Order:    90,
		Provider: &TextProvider{},
	}
}

// FieldPath returns a struct suited for file path specification inputs.
// Order == 80.
func FieldPath(singular string, required bool) Field {
	return Field{
		Title:    ft.Path.Name(),
		Required: required,
		Flag: FlagConfig{
			Name:      ft.Path.Name(),
			Usage:     ft.Path.Usage(singular),
			Shorthand: rune(ft.Path.Shorthand()[0]),
		},
		Order:    80,
		Provider: &PathProvider{},
	}
}

// FieldLabels returns a struct suited for taking in labels as "<1>,<2>,<3>".
// Order == 70.
func FieldLabels() Field {
	return Field{
		Title:    "Labels",
		Required: false,
		Flag: FlagConfig{
			Name:  "labels",
			Usage: "comma-separated list of labels to apply",
		},
		Order: 70,
		Provider: &TextProvider{
			CustomInit: func() textinput.Model {
				ti := stylesheet.NewTI("", true)
				ti.Placeholder = "label1,label2,label3,..."
				return ti
			},
		},
	}
}

// GetLabelsFromField extracts the actual labels from a FieldLabels.
// Returns nil if the field was not populated
func GetLabelsFromField(f Field) []string {
	var lbls []string
	exploded := strings.SplitSeq(strings.TrimSpace(f.Provider.Get()), ",")
	for s := range exploded {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		lbls = append(lbls, s)
	}

	return lbls
}

// FieldFrequency returns a struct suitable for taking in the frequency of something occurring as a cron string.
// Attaches uniques.CronRuneValidator and shorthand -c.
// Order == 50.
func FieldFrequency() Field {
	return Field{
		Title:    "Frequency",
		Required: true,
		Flag: FlagConfig{
			Name:      ft.Frequency.Name(),
			Usage:     ft.Frequency.Usage(),
			Shorthand: rune(ft.Frequency.Shorthand()[0]),
		},
		Order: 50,
		Provider: &TextProvider{
			CustomInit: func() textinput.Model {
				ti := stylesheet.NewTI("", false)
				ti.Placeholder = "* * * * *"
				ti.Validate = validate.CronRuneValidator
				return ti
			},
		},
	}
}

// FieldPassword returns a struct suitable for taking in a password (using the appropriate echo mode).
func FieldPassword(required bool, fc FlagConfig, order int) Field {
	return Field{
		Title:    "Password",
		Required: required,
		Flag:     fc,
		Order:    order,
		Provider: &TextProvider{
			CustomInit: func() textinput.Model {
				ti := stylesheet.NewTI("", !required)
				ti.EchoMode = textinput.EchoPassword
				return ti
			},
		},
	}
}

var DefaultFieldGroupSelectionFlags = FlagConfig{
	Name:  "groups",
	Usage: "Groups IDs to associate to the item",
}

// FieldSearchDuration returns a struct suitable for taking in a search duration.
func FieldSearchDuration(required bool, order int) Field {
	return Field{
		Title:    "Duration",
		Required: required,
		Flag: FlagConfig{
			Name:  "duration",
			Usage: "Time span the query will look back over",
		},
		Provider: &TextProvider{
			CustomInit: func() textinput.Model {
				ti := stylesheet.NewTI("", false)
				ti.Placeholder = "1h2m3s4ms"
				ti.Validate = func(s string) error {
					_, err := time.ParseDuration(s)
					return err
				}
				return ti
			},
		},
		Order: order,
	}
}
