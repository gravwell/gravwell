/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

// Package weave transmogrifies Go structs into alternative forms.
// It is primarily used for orchestrating arbitrary types into a specified format (CSV, JSON).
// The package also contains functionality for generating flat string mappings of dot-qualified struct fields.
package weave

import (
	"encoding"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"go/format"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss/table"
	"github.com/charmbracelet/x/ansi"
)

//#region errors

// Errors returned by weave; compare with errors.Is.
var (
	ErrNotAStruct  = errors.New("given value is not a struct or pointer to a struct")
	ErrStructIsNil = errors.New("given value is nil")
)

//#endregion

// StringMapStruct maps the given struct's field to string versions of that field.
// Includes all fields, exported and unexported.
//
// Consider GoFormatStruct instead, as that will call this *and* return valid Go.
//
// sts is any collection of unique struct types. It must not contain duplicate types.
//
// exportedOnly will limit the mapped types to types that are... er... exported.
// Setting this to false will generate string mappings for all fields, including private ones.
//
// As Go variable names cannot include '.', you must provide a rune to replace them with.
// This should probably be '_'.
//
// If includeStructPrefix, each variable (left-side) will be prefixed with the package name and struct name.
// Anonymous structs will be named as anonX to ensure valid identifiers.
//
// ex:
//
//	type too struct {
//		mu fauxInt
//		yu int16
//	}
//
// will turn into:
//
//	mu string = "mu"
//	yu string = "yu"
//
// or
//
//	weave_too_mu string = "mu"
//	weave_too_yu string = "yu"
//
// Leverages StructFields and reflection under the hood.
func StringMapStruct(sts []any, exportedOnly bool, dotReplacement rune, includeStructPrefix bool) (string, error) {
	// TODO replace exportedOnly with enumerations "ExportAll", "ExportNative", "ExportNone"
	var (
		sb strings.Builder
		// the number of anonymous structs we've seen; used to index them for uniqueness
		anonCount uint
		// set of known structs to prevent invalid code from duplications
		seen = make(map[string]bool, len(sts))
	)

	for _, st := range sts {
		{ // duplicate check
			if st == nil {
				return "", ErrStructIsNil
			}
			to := reflect.TypeOf(st)
			if to.Kind() == reflect.Pointer { // deference for consistency
				to = to.Elem()
			}
			toStr := to.String()
			if _, found := seen[toStr]; found {
				return "", errors.New("structs must be unique to produce valid code. Duplicate type: " + toStr)
			}
			seen[toStr] = true
		}
		// get field representations
		dqFields, err := StructFields(st, exportedOnly)
		if err != nil {
			return "", err
		}
		if len(dqFields) == 0 {
			continue
		}
		// generate prefix, with an eye for top-level anonymous structs
		var prefix string
		if includeStructPrefix {
			to := reflect.TypeOf(st)
			if to.Kind() == reflect.Pointer { // deference for consistency
				to = to.Elem()
			}
			// anonymous structs' ToString will be "struct {x type, y type, ...}".
			// This a valid identifier does not make.
			// Instead, we coerce them to anon<idx>.
			if typeIsAnonymous(to) {
				prefix = "anon" + strconv.FormatUint(uint64(anonCount), 10)
				anonCount += 1
			} else {
				prefix = to.String()
			}
			if len(prefix) < 1 { // sanity check before we futz around with indices
				panic("impossible state: prefix is empty despite handling for anonymous structs")
			}
			prefix += string(dotReplacement)
		}
		// coerce and write each field
		for _, dqField := range dqFields {
			var variableForm = dqField
			// sanitize periods
			variableForm = strings.ReplaceAll(prefix+variableForm, ".", string(dotReplacement))
			// ensure the mapping is accessible
			variableForm = string(unicode.ToUpper(rune(variableForm[0]))) + variableForm[1:]

			fmt.Fprintf(&sb, "%s string = \"%s\"\n", variableForm, dqField)
		}
		// add an extra newline between elements
		sb.WriteRune('\n')
	}

	// chip newlines
	return strings.TrimSpace(sb.String()), nil
}

// Returns if the type is named or not.
// Intended for use with structs.
// Prefer reflect.Field.Anonymous if evaluating a field.
func typeIsAnonymous(t reflect.Type) bool {
	// While reflect.Field has Anonymous, reflect.Type does not.
	// Therefore, we have to rely on less direct methods.
	// Currently soln based on: https://www.reddit.com/r/golang/comments/3ooy86/detect_an_anonymous_struct_using_reflection/
	return t.Name() == "" && t.PkgPath() == ""
}

// GoFormatStructs returns a Go package with the given structs' fields string-mapped as constants.
// Includes package and type prefix in variables names.
//
// exportedOnly will only write out fields that the struct exports.
//
// pkgDesc sets the package description.
// Each element will be written as its own line, prefixed with "//" and suffixed with "\n".
// pkgDesc may be left blank.
//
// ex:
//
//	package x
//
//	const (
//		struct1_field1 = "field1"
//		struct1_field2 = "field2"
//		struct2_nestedStruct_field1 = "nestedStruct.field1"
//		struct2_nestedStruct_field2 = "nestedStruct.field2"
//	)
//
// Leverages StringMapStruct.
func GoFormatStructs(sts []any, exportedOnly bool, dotReplacement rune, pkg string, pkgDesc ...string) (string, error) {
	// unicode property(/ies) sourced from the Perl docs: https://perldoc.perl.org/perlunicode#Unicode-Character-Properties
	// NOTE: does not currently match some special characters despite being valid for Go's identifier rules.
	var pkgIdentifier = regexp.MustCompile(`^[\pL_]\w*$`)

	if !pkgIdentifier.MatchString(pkg) {
		return "", errors.New("package name must be a valid Go identifier. " +
			"See https://go.dev/ref/spec#Identifiers for more information")
	}

	var sb strings.Builder
	// prepare the package
	for _, line := range pkgDesc {
		sb.WriteString("//" + line + "\n")
	}

	sb.WriteString("// Code generated by weave - DO NOT EDIT.\n" +
		"package " + pkg + "\n\n" +
		"const (\n")

	// string-map
	maps, err := StringMapStruct(sts, exportedOnly, dotReplacement, true)
	if err != nil {
		return "", err
	}
	sb.WriteString(maps)

	sb.WriteString(")")

	// clean up and write out
	b, err := format.Source([]byte(sb.String()))
	if err != nil {
		return "", err
	}

	return string(b), nil
}

// ToCSV takes an array of arbitrary struct `st` and the *ordered* columns to
// include/exclude and returns a string containing the csv representation of the
// data contained therein.
//
// ! Returns the empty string if columns is empty.
//
// ! Returns just the header if no data are given or they are not structs.
func ToCSV[Any any](st []Any, columns []string, options CSVOptions) string {
	if len(columns) < 1 { // superfluous request
		return ""
	}
	hdr := csvRow(headerNames(columns, options.Aliases))

	// test that there is actually data and that (at least the first) is a struct.
	// if later structs do not match, that is a caller issue
	if len(st) < 1 { // job's done
		return hdr
	}
	columnMap, err := buildColumnMap(st[0], columns)
	if err != nil {
		return hdr
	}

	var csv strings.Builder
	csv.WriteString(hdr)
	for _, row := range cells(st, columns, columnMap,
		json.JoinOptions(DefaultEncodeOptions, options.EncodingOptions)) {
		line := csvRow(row)
		if line == "" { // a lone empty cell would be a blank line, which CSV readers skip
			line = `""`
		}
		csv.WriteString("\n" + line)
	}
	return csv.String()
}

// csvRow joins fields into a CSV row, quoting each as needed.
func csvRow(fields []string) string {
	quoted := make([]string, len(fields))
	for i, f := range fields {
		quoted[i] = csvField(f)
	}
	return strings.Join(quoted, ",")
}

// headerNames returns columns with any aliases substituted.
func headerNames(columns []string, aliases map[string]string) []string {
	names := make([]string, len(columns))
	for i, col := range columns {
		names[i] = col
		if alias, found := aliases[col]; found {
			names[i] = alias
		}
	}
	return names
}

// cells returns the text of each column (see cellString) for each element of st.
// Columns that are not in columnMap are empty.
func cells[Any any](st []Any, columns []string, columnMap map[string][]int, opts json.Options) [][]string {
	rows := make([][]string, len(st))
	for i, s := range st {
		rows[i] = make([]string, len(columns))
		v := reflect.ValueOf(s)
		for k, col := range columns {
			// NOTE(rlandau): do NOT use FieldByIndex, as it panics if the indices walk a nil.
			if index := columnMap[col]; index != nil {
				rows[i][k] = cellString(fieldByIndexNoPanic(v, index), opts)
			}
		}
	}
	return rows
}

// csvField returns field as a CSV token, quoted (with interior quotes doubled) if it would
// otherwise be misread: if it contains a comma, quote, or line break, or begins with whitespace
// (as encoding/csv's Writer does).
func csvField(field string) string {
	if field == "" || (!strings.ContainsAny(field, ",\"\r\n") && field[0] != ' ' && field[0] != '\t') {
		return field
	}
	return `"` + strings.ReplaceAll(field, `"`, `""`) + `"`
}

// a custom version of reflect.Value.FieldByIndex that halts traversal on nil, rather than panicking.
func fieldByIndexNoPanic(start reflect.Value, index []int) reflect.Value {
	step := start
	for _, fidx := range index {
		if step.Kind() == reflect.Pointer {
			if step.IsNil() {
				break
			}
			step = step.Elem()
		}
		step = step.Field(fidx)
	}
	// we have reached the end of the indices or a nil
	return step
}

// cellString coerces a reflect value into the text of a CSV or table cell.
// It renders opaque types by type=checking their .OpaqueValue();
// honours encoding.TextMarshaler;
// uses String() for structs that have it;
// and JSON-encodes slices, arrays, maps, and other structs so they are unambiguous
// (["a b","c"] rather than [a b c], {"D":1} rather than {1}).
//
// Nil pointers are empty cells; anything else falls back to fmt's %v.
func cellString(v reflect.Value, opts json.Options) string {
	if !v.IsValid() || (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil() {
		return ""
	}
	if v.CanInterface() { // unexported values can't have methods called on them
		if ov, ok := reflect.TypeAssert[OpaqueValue](v); ok {
			return cellString(reflect.ValueOf(ov.OpaqueValue()), opts)
		}
		if tm, ok := reflect.TypeAssert[encoding.TextMarshaler](v); ok {
			if b, err := tm.MarshalText(); err == nil {
				return string(b)
			}
		}
		if s, ok := reflect.TypeAssert[fmt.Stringer](v); ok && reflect.Indirect(v).Kind() == reflect.Struct {
			return s.String()
		}
	}
	if v.Kind() == reflect.Pointer { // a pointer has its target's methods, so only deref after
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.Struct:
		// we rely on the JSON marshaler here to ensure that
		// 1) custom marshaling is preserved and
		// 2) they print unambiguously (ex: as `["a b","c"]`` rather than `[a b c]`)`
		if v.CanInterface() { // json/v2 writes nil slices and maps as [] and {}
			b, err := json.Marshal(v.Interface(), opts)
			// a struct of only unexported fields would encode as {}; %v at least shows its values
			hidesFields := v.Kind() == reflect.Struct && string(b) == "{}" && v.NumField() > 0
			if err == nil && !hidesFields {
				return string(b)
			}
		}
	}
	// fall back to Sprintf for now to ensure SOMETHING gets printed
	return fmt.Sprintf("%v", v)
}

// ToTable when given an array of an arbitrary struct and the list of *fully-qualified* fields,
// outputs a table containing the data in the array of the struct.
// If ToTable encounters a nil pointer while traversing the data,
// it leaves the cell (and the cells of all child fields) empty.
//
// ! Returns the empty string if data or columns are empty, or the data are not structs.
func ToTable[Any any](st []Any, columns []string, options TableOptions) string {
	if len(st) < 1 || len(columns) < 1 { // superfluous request
		return ""
	}

	columnMap, err := buildColumnMap(st[0], columns)
	if err != nil { // not a struct
		return ""
	}

	rows := cells(st, columns, columnMap, DefaultEncodeOptions)

	// generate the table
	var tbl *table.Table
	if options.Base != nil {
		tbl = options.Base()
	} else {
		tbl = table.New()
	}

	headers := headerNames(columns, options.Aliases)

	// Wrap header titles that are too wide for their column, preferring to break after '.'.
	// We deliberately do NOT use tbl.Headers(). lipgloss/table hard caps header rows to a
	// single line and always truncates overflowing header text without a way to opt out.
	// Feeding the header in as an ordinary row instead lets it use the same wrap-capable
	// path body cells already get.
	if options.HeaderWrapWidth > 0 {
		for i := range headers {
			headers[i] = ansi.Wrap(headers[i], options.HeaderWrapWidth, ".")
		}
	}
	tbl.Rows(append([][]string{headers}, rows...)...)

	return tbl.Render()
}

// transmogrification struct for outputting complex numbers that encoding/json
// otherwise doesn't support
type gComplex[t float32 | float64] struct {
	Real      t
	Imaginary t
}

// ToJSON transforms an array of instances of an arbitrary struct into a JSON array containing the data in the array.
// Keys are sorted alphabetically.
//
// Columns is a list of *fully-dot-qualified* fields (ex: a.b.c, z.d, z.e) to include.
// Each column (or its alias) is nested by its dots, so a.b and a.c share the object "a".
// If both a column and one of its parents (ex: a and a.b) are given, the later one wins.
//
// If no data or columns are given, prints "[]".
// If the data are not structs (or pointers to them), returns "[]" and an error.
func ToJSON[Any any](st []Any, columns []string, options JSONOptions) (string, error) {
	if len(st) < 1 || len(columns) < 1 { // superfluous request
		return "[]", nil
	}

	columnMap, err := buildColumnMap(st[0], columns)
	if err != nil {
		return "[]", err
	}
	opts := json.JoinOptions(DefaultEncodeOptions, options.EncodingOptions)

	rows := make([]map[string]any, len(st))
	for i, s := range st {
		rows[i] = map[string]any{}
		structVO := reflect.ValueOf(s) // fieldByIndexNoPanic handles a (nil) pointer row
		for _, col := range columns {
			fIndex := columnMap[col]
			if fIndex == nil {
				continue
			}
			// if there is an alias, we write that as the key instead
			key := col
			if alias, found := options.Aliases[col]; found {
				key = alias
			}
			// a nil anywhere on the path stops the walk there, and jsonValue makes it a JSON null
			setPath(rows[i], strings.Split(key, "."), jsonValue(fieldByIndexNoPanic(structVO, fIndex), opts))
		}
	}
	b, err := json.Marshal(rows, opts)
	return string(b), err
}

// setPath sets m[path[0]][path[1]]...[path[n]] = v, creating nested objects as needed.
func setPath(m map[string]any, path []string, v any) {
	for _, p := range path[:len(path)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[path[len(path)-1]] = v
}

// jsonValue coerces the given data into its JSON type so type mapping are more consistent.
// It relies on json.Marshal, except where it can't (ex: for unexported and `complex` fields).
// These fields are marshaled via `Kind` switch.
//
// Nil pointers and interfaces become nil (JSON null).
func jsonValue(data reflect.Value, opts json.Options) any {
	if data.CanInterface() {
		if b, err := json.Marshal(data.Interface(), opts); err == nil {
			return jsontext.Value(b)
		}
	}

	// field is unencodable (ex: NaN, complex, a channel); fall back to by-kind handling
	switch data.Kind() {
	case reflect.Pointer, reflect.Interface:
		if data.IsNil() {
			return nil
		}
		return jsonValue(data.Elem(), opts)
	case reflect.Bool:
		return data.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return data.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return data.Uint()
	case reflect.Float32, reflect.Float64:
		f := data.Float()
		// JSON has no NaN or Inf, so this is a crap-shoot; just make it consistent
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return strconv.FormatFloat(f, 'g', -1, 64)
		}
		if data.Kind() == reflect.Float32 { // encode at 32-bit precision (0.1, not 0.10000000149011612)
			return float32(f)
		}
		return f
	case reflect.Complex64, reflect.Complex128:
		// complex numbers have no JSON representation, fall back to our wrapper
		v := data.Complex()
		if data.Kind() == reflect.Complex64 {
			return gComplex[float32]{Real: float32(real(v)), Imaginary: float32(imag(v))}
		}
		return gComplex[float64]{Real: real(v), Imaginary: imag(v)}
	case reflect.String:
		return data.String()
	case reflect.Array, reflect.Slice:
		// rebuild element by element to retain proper typing
		arr := make([]any, data.Len())
		for i := range arr {
			arr[i] = jsonValue(data.Index(i), opts)
		}
		return arr
	default:
		return fmt.Sprintf("%v", data)
	}
}

// FindQualifiedField when given a fully qualified column name (ex: "outerstruct.innerstruct.field"),
// finds the associated field, if it exists.
//
// Qualifications follow Go's rules for nested structs, including embedded
// variable promotion.
//
// Returns the field, whether or not it was found, the index path (for
// FieldByIndex) to the field (more on this below), and any errors.
//
// ! st must be a struct
func FindQualifiedField(qualCol string, st any) (field reflect.StructField, found bool, index []int, err error) {
	// Design Note:
	// Index path is returned because field.Index is NOT reliable for some
	// nested fields. Fields do not necessarily know their complete index path
	// for the given parent struct and therefore using field.Index in FieldByIndex
	// can cause unexpected, erroneous results (generally fetching items at a
	// higher depth than the field actually is).
	// The returned index path is composed of the known indices of every field
	// touched during traversal, returning a complete path.

	// pre checks
	if qualCol == "" {
		return reflect.StructField{}, false, nil, nil
	}
	if st == nil {
		return reflect.StructField{}, false, nil, ErrStructIsNil
	}
	t := reflect.TypeOf(st)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return reflect.StructField{}, false, nil, ErrNotAStruct
	}

	index = make([]int, 0)

	exploded := strings.Split(qualCol, ".")
	field.Type = t
	// iterate down the field tree until we run out of qualifications or cannot
	// locate the next qualification
	for _, e := range exploded {
		if field.Type.Kind() == reflect.Pointer {
			field.Type = field.Type.Elem() // dereference
		}
		field, found = field.Type.FieldByName(e)
		if !found { // no value found
			//fmt.Printf("Found no value for qualifier '%s' at depth %d\n", e, i)
			return reflect.StructField{}, false, nil, nil
		}
		// build path
		index = append(index, field.Index...)
	}
	// if we reached the end of the loop, we have our final field
	return field, true, index, nil

}

// StructFields returns the dot-qualified name of every field in the struct *definition*, as they are ordered internally.
// These qualified names are the expected format for the output modules in this package.
func StructFields(st any, exportedOnly bool) (columns []string, err error) {
	if st == nil {
		return nil, ErrStructIsNil
	}
	to := reflect.TypeOf(st)
	if to.Kind() == reflect.Pointer { // dereference
		to = to.Elem()
	}
	if to.Kind() != reflect.Struct { // prerequisite
		return nil, ErrNotAStruct
	}
	numFields := to.NumField()
	columns = []string{}

	// for each field:
	//	if the field is not a struct, append its dot-qualified name.
	//	if the field is a struct, recur into it until we reach non-struct fields.
	for i := range numFields {
		columns = append(columns, innerStructFields("", to.Field(i), exportedOnly)...)
	}

	return columns, nil
}

// innerStructFields is a helper function for StructFields, returning the
// qualified name of the given field or the list of qualified names of its
// children, if a struct.
// Operates recursively on the given field if it is a struct.
// Operates down the struct, in field-order.
func innerStructFields(qualification string, field reflect.StructField, exportedOnly bool) []string {
	var columns = []string{}

	// do not operate on unexported fields if exportedOnly
	if exportedOnly && !field.IsExported() {
		return columns
	}

	// dereference
	if field.Type.Kind() == reflect.Pointer {
		field.Type = field.Type.Elem()
	}

	var dq = field.Name
	if qualification != "" {
		dq = qualification + "." + field.Name
	}

	// ! Time, and OpaqueValue implementors, require special handling.
	// time.Time is technically a struct composed of unexported fields; the
	// same shape shows up deliberately in this repo's Optional[T]/Nullable[T]
	// wrapper types (client/types), which mark themselves via OpaqueValue.
	// If we delve into one of these (with exportedOnly) like a normal struct,
	// we will find no exported fields and thus skip the field entirely; without
	// exportedOnly, we would instead leak its unexported internals as
	// nonsensical qualified names (e.g. "DeletedAt.value"). Either way, the
	// field itself is what the caller actually wants, so treat it as a leaf.
	//
	// Note this can't be generalized to "struct with no exported fields" --
	// an ordinary struct embedding an unexported-named type (e.g. one
	// embedding a lowercase-named struct from another package) also has no
	// *directly* exported fields, yet still needs recursing into to reach
	// the exported fields nested inside. Opacity is a property of type
	// intent, not field shape, so it must be an explicit opt-in.
	if field.Type.Kind() == reflect.Struct &&
		field.Type != reflect.TypeFor[time.Time]() &&
		!field.Type.Implements(opaqueValueType) {
		// delve into each subfield
		for subfield := range field.Type.Fields() {
			columns = append(columns, innerStructFields(dq, subfield, exportedOnly)...)
		}
	} else {
		columns = append(columns, dq)
	}

	return columns
}

// OpaqueValue is implemented by types that represent a single value rather than a set of fields.
// OpaqueValue()'s return value will be used in place of walking the type's fields,
// immediately halting recursion.
//
// In ToJSON, a type's marshaler will take precedence for the actual output.
//
// Implement it on a value receiver; StructFields checks the field's type, not a pointer to it.
type OpaqueValue interface {
	OpaqueValue() any
}

var opaqueValueType = reflect.TypeFor[OpaqueValue]()

// Given a struct and the desired fields (columns), maps the full, qualified
// field names to their complete index chain. If a field is not found in the
// struct, its value is set to nil in the map.
// Errors if st is not a struct or pointer to one.
func buildColumnMap(st any, columns []string) (columnMap map[string][]int, err error) {
	// deconstruct the first struct to validate requested columns
	// coordinate columns
	columnMap = make(map[string][]int, len(columns)) // column name -> recursive field indices
	for i := range columns {
		// map column names to their field indices
		// if a name is not found, nil it so it can be skipped later
		_, fo, index, err := FindQualifiedField(columns[i], st)
		if err != nil {
			return nil, err
		}
		if !fo {
			columnMap[columns[i]] = nil
			continue
		}
		columnMap[columns[i]] = index
	}
	return
}
