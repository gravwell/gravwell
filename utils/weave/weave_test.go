/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package weave

import (
	"encoding/csv"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"go/format"
	"math"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
	"github.com/google/uuid"
)

type fauxInt int

type too struct {
	mu fauxInt
	yu int16
}

type inner struct {
	foo string
	too *too
}

type outer struct {
	inner
	a        int
	b        uint
	c        *float32
	d        string
	Exported float64
}

func TestStringMapStruct(t *testing.T) {
	tests := []struct {
		name string
		in   []any
		// exportedOnly == false
		dot           rune
		prefix        bool
		expectedError bool
		expected      string
	}{
		{"error: single int", []any{5}, '_', false, true, ""},
		{"error: alias", []any{fauxInt(3)}, '_', true, true, ""},
		{"flat struct", []any{too{}}, '_', false, false,
			"Mu string = \"mu\"\n" +
				"Yu string = \"yu\""},
		{"error: duplicate", []any{too{}, too{1, 2}}, '_', false, true, ""},
		{"flat-struct-with-prefix",
			[]any{too{}}, '-', true, false,
			"Weave-too-mu string = \"mu\"\n" +
				"Weave-too-yu string = \"yu\""},
		{"nested_struct-with-prefix",
			[]any{outer{}}, '_', true, false,
			`Weave_outer_inner_foo string = "inner.foo"
Weave_outer_inner_too_mu string = "inner.too.mu"
Weave_outer_inner_too_yu string = "inner.too.yu"
Weave_outer_a string = "a"
Weave_outer_b string = "b"
Weave_outer_c string = "c"
Weave_outer_d string = "d"
Weave_outer_Exported string = "Exported"`},
		{"multiple structs", []any{outer{}, too{}, inner{}, struct{}{}, struct{ a int }{}}, '-', false, false,
			`Inner-foo string = "inner.foo"
Inner-too-mu string = "inner.too.mu"
Inner-too-yu string = "inner.too.yu"
A string = "a"
B string = "b"
C string = "c"
D string = "d"
Exported string = "Exported"

Mu string = "mu"
Yu string = "yu"

Foo string = "foo"
Too-mu string = "too.mu"
Too-yu string = "too.yu"

A string = "a"`},
		{"multiple structs with prefix", []any{outer{}, too{}, inner{}, struct{}{}, struct{ a int }{}, struct{ b complex128 }{}}, '-', true, false,
			`Weave-outer-inner-foo string = "inner.foo"
Weave-outer-inner-too-mu string = "inner.too.mu"
Weave-outer-inner-too-yu string = "inner.too.yu"
Weave-outer-a string = "a"
Weave-outer-b string = "b"
Weave-outer-c string = "c"
Weave-outer-d string = "d"
Weave-outer-Exported string = "Exported"

Weave-too-mu string = "mu"
Weave-too-yu string = "yu"

Weave-inner-foo string = "foo"
Weave-inner-too-mu string = "too.mu"
Weave-inner-too-yu string = "too.yu"

Anon0-a string = "a"

Anon1-b string = "b"`},
		{"empty_anonymous_struct_no_prefix", []any{struct{}{}}, '_', false, false, ""},
		{"empty_anonymous_struct_prefix", []any{struct{}{}}, '_', true, false, ""},
		{"nested_anonymous_structs_prefix", []any{struct {
			s struct{} // shouldn't print
			b struct {
				a   string
				str string
				st  struct {
					z int
				}
			}
		}{}}, '_', true, false,
			`Anon0_b_a string = "b.a"
Anon0_b_str string = "b.str"
Anon0_b_st_z string = "b.st.z"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual, err := StringMapStruct(tt.in, false, tt.dot, tt.prefix)
			if err != nil {
				if tt.expectedError {
					return
				}
				t.Fatal(err)
			} else if tt.expectedError {
				t.Fatal("expected error, but none occurred")
			}
			if actual != tt.expected {
				t.Fatalf("Expected: '%s'\nActual: '%s'", tt.expected, actual)
			}
		})
	}

	// additional tests for exportedOnly
	st := struct {
		Exp struct {
			A int
			b uint
		}
		unexp string
	}{}
	t.Run("exported+only+with+prefix", func(t *testing.T) {
		expected := `Anon0+Exp+A string = "Exp.A"`
		actual, err := StringMapStruct([]any{st}, true, '+', true)
		if err != nil {
			t.Fatal(err)
		}
		if actual != expected {
			t.Fatalf("Expected: '%s'\nActual: '%s'", expected, actual)
		}
	})
	t.Run("exported;only;no;prefix", func(t *testing.T) {
		expected := `Exp;A string = "Exp.A"`
		actual, err := StringMapStruct([]any{st}, true, ';', false)
		if err != nil {
			t.Fatal(err)
		}
		if actual != expected {
			t.Fatalf("Expected: '%s'\nActual: '%s'", expected, actual)
		}
	})

}

func TestToCSV(t *testing.T) {
	const longCSVLineCount = 17000

	type args struct {
		st      []any
		columns []string
		options CSVOptions
	}

	var c float32 = 5.0123

	tests := []struct {
		name string
		args args
		want string
	}{
		{"∃!c∃!r",
			args{
				st: []any{
					outer{
						a:   10,
						b:   0,
						c:   &c,
						d:   "D",
						foo: "FOO"}},
				columns: []string{"a"}},
			"a\n" + "10",
		},
		{"∃c∃!r",
			args{
				st: []any{
					outer{
						a:   10,
						b:   0,
						c:   &c,
						d:   "D",
						foo: "FOO"}},
				columns: []string{"a", "c"}},
			"a,c\n" + "10,5.0123",
		},
		{"too ∀c2r, ordered as struct",
			args{
				st: []any{
					too{mu: 1, yu: 2}, too{mu: 3, yu: 4}},
				columns: []string{
					"mu", "yu",
				}},
			"mu,yu\n" + "1,2\n" + "3,4",
		},
		{"∃!c∃!r, deeply nested",
			args{
				st: []any{
					outer{too: &too{mu: 5}},
				},
				columns: []string{
					"too.mu",
				}},
			"too.mu\n" + "5",
		},
		{"∃c∃!r, deeply nested",
			args{
				st: []any{
					outer{too: &too{mu: 5, yu: 6}},
				},
				columns: []string{
					"too.mu", "too.yu",
				}},
			"too.mu,too.yu\n" + "5,6",
		},
		{"∃c∃!r, deeply nested",
			args{
				st: []any{
					outer{too: &too{mu: 5, yu: 6}, a: 10000, Exported: -87.5},
				},
				columns: []string{
					"Exported", "too.mu", "too.yu", "a",
				}},
			"Exported,too.mu,too.yu,a\n" + "-87.5,5,6,10000",
		},
		{"∀c∃!r, ordered as struct",
			args{
				st: []any{
					outer{
						foo: "FOO", too: &too{mu: 5, yu: 1},
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145}},
				columns: []string{
					"foo", "too.mu", "too.yu", "a", "b", "c", "d", "Exported", "too.mu",
				}},
			"foo,too.mu,too.yu,a,b,c,d,Exported,too.mu\n" + "FOO,5,1,10,0,5.0123,D,3.145,5",
		},
		{"∀c∃!r, ordered randomly",
			args{
				st: []any{
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145}},
				columns: []string{
					"c", "foo", "Exported", "d", "a", "b",
				}},
			"c,foo,Exported,d,a,b\n" + "5.0123,FOO,3.145,D,10,0",
		},
		{"∀c5r, ordered randomly",
			args{
				st: []any{
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        57,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        10,
						b:        256,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D!",
						Exported: 3.145}},
				columns: []string{
					"c", "foo", "Exported", "d", "a", "b",
				}},
			"c,foo,Exported,d,a,b\n" +
				"5.0123,FOO,3.145,D,10,0\n" +
				"5.0123,FOO,3.145,D,57,0\n" +
				"5.0123,FOO,3.145,D,10,256\n" +
				"5.0123,FOO,3.145,D,10,0\n" +
				"5.0123,FOO,3.145,D!,10,0",
		},
		{"∀c5r, ordered randomly, aliased",
			args{
				st: []any{
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        57,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        10,
						b:        256,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D!",
						Exported: 3.145}},
				columns: []string{
					"c", "foo", "Exported", "d", "a", "b",
				},
				options: CSVOptions{
					Aliases: map[string]string{"Exported": "exp", "b": "Beetsies"},
				},
			},
			"c,foo,exp,d,a,Beetsies\n" +
				"5.0123,FOO,3.145,D,10,0\n" +
				"5.0123,FOO,3.145,D,57,0\n" +
				"5.0123,FOO,3.145,D,10,256\n" +
				"5.0123,FOO,3.145,D,10,0\n" +
				"5.0123,FOO,3.145,D!,10,0",
		},
		{"∃c2r, non-existent column 'missing' and 'foobar'",
			args{
				st: []any{
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145}},
				columns: []string{
					"c", "foo", "Exported", "missing", "d", "a", "b", "foobar",
				}},
			"c,foo,Exported,missing,d,a,b,foobar\n" + "5.0123,FOO,3.145,,D,10,0,\n" + "5.0123,FOO,3.145,,D,10,0,",
		},
		{"superfluous, no columns",
			args{
				st: []any{
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145},
					outer{
						foo:      "FOO",
						a:        10,
						b:        0,
						c:        &c,
						d:        "D",
						Exported: 3.145}},
				columns: []string{}},
			"",
		},
		{"superfluous, no data",
			args{
				st:      []any{},
				columns: []string{"c", "foo", "Exported", "missing", "d", "a", "b", "foobar"}},
			"c,foo,Exported,missing,d,a,b,foobar", // should print columns, but not data
		},
		{"superfluous, no data, unmatched aliases",
			args{
				st:      []any{},
				columns: []string{"c", "foo", "Exported", "missing", "d", "a", "b", "foobar"},
				options: CSVOptions{Aliases: map[string]string{"Exported": "exp"}},
			},
			"c,foo,exp,missing,d,a,b,foobar", // should print columns, matched aliases, but no data
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToCSV(tt.args.st, tt.args.columns, tt.args.options); got != tt.want {
				t.Errorf("\n---ToCSVHash()---\n'%v'\n---want---\n'%v'", got, tt.want)
			}
		})
	}

	// values (and aliases) holding commas, quotes, line breaks or leading spaces must be quoted,
	// so the output reads back as the same rows and columns
	t.Run("quoting", func(t *testing.T) {
		type row struct {
			Name, Description string
			Labels            []string
		}
		data := []row{
			{Name: "plain", Description: "no specials", Labels: []string{"a", "b"}},
			{Name: "comma", Description: "this, that, and the other"},
			{Name: "quote", Description: `say "hi"`},
			{Name: "newline", Description: "line one\nline two\r\nline three"},
			{Name: " leading space", Description: ""},
		}
		got := ToCSV(data, []string{"Name", "Description", "Labels"}, CSVOptions{Aliases: map[string]string{"Labels": "tags, all"}})
		want := "Name,Description,\"tags, all\"\n" +
			"plain,no specials,\"[\"\"a\"\",\"\"b\"\"]\"\n" + // slices are JSON-encoded
			"comma,\"this, that, and the other\",[]\n" +
			"quote,\"say \"\"hi\"\"\",[]\n" +
			"newline,\"line one\nline two\r\nline three\",[]\n" +
			"\" leading space\",,[]"
		if got != want {
			t.Fatalf("\n---got---\n%v\n---want---\n%v", got, want)
		}
		records, err := csv.NewReader(strings.NewReader(got)).ReadAll()
		if err != nil {
			t.Fatal("output is not valid CSV: ", err)
		}
		if len(records) != len(data)+1 {
			t.Fatalf("read back %d records, want %d", len(records), len(data)+1)
		}
		if records[0][2] != "tags, all" {
			t.Errorf("header alias read back as %q", records[0][2])
		}
		for i, d := range data {
			// encoding/csv normalizes \r\n inside quoted fields to \n
			if r := records[i+1]; r[0] != d.Name || r[1] != strings.ReplaceAll(d.Description, "\r\n", "\n") {
				t.Errorf("row %d read back as %q", i, r)
			}
		}
	})

	t.Run("not a struct", func(t *testing.T) {
		m := map[int]float32{}

		want := "some,column,names"

		// as it can't be walked, should print as if there was no data
		if got := ToCSV([]map[int]float32{m}, []string{"some", "column", "names"}, CSVOptions{}); got != want {
			t.Errorf("expected: \"%v\", actual: \"%v\"", want, got)
		}
	})

	// test against significant amounts of data
	t.Run("long data", func(t *testing.T) {
		// set up the data and structures
		type innerInnerInnerNest struct {
			iiin string
		}
		type innerInnerNest struct {
			innerInnerInnerNest
			iin string
		}
		type innerNest struct {
			innerInnerNest
			in string
		}
		type nest struct {
			innerNest
			n string
		}

		var data = make([]nest, longCSVLineCount)
		for i := range longCSVLineCount {
			data[i] = nest{
				n:   fmt.Sprintf("%dN", i),
				in:  "IN",
				iin: "IIN", iiin: "IIIN",
			}
		}

		var expectedSB strings.Builder
		expectedSB.Grow(longCSVLineCount * 16)    // roughly 14-16B per line; better overallocate
		expectedSB.WriteString("n,in,iin,iiin\n") // header
		for i := range longCSVLineCount {
			expectedSB.WriteString(
				fmt.Sprintf("%dN,IN,IIN,IIIN\n", i),
			)
		}

		actual := ToCSV(data, []string{"n", "in", "iin", "iiin"}, CSVOptions{})
		expected := strings.TrimSpace(expectedSB.String()) // chomp newline
		if actual != expected {
			// count newlines in parallel
			actualCountDone := make(chan int)
			var actualCount int
			// check line length
			go func() {
				actualCountDone <- strings.Count(actual, "\n")
				close(actualCountDone)
			}()

			expectedCountDone := make(chan int)
			var expectedCount int
			go func() {
				expectedCountDone <- strings.Count(expected, "\n")
				close(expectedCountDone)
			}()

			// wait for children
			actualCount = <-actualCountDone
			expectedCount = <-expectedCountDone

			if actualCount != expectedCount {
				t.Errorf("# of lines in actual (%d) <> # of lines in expected (%d)", actualCount, expectedCount)
			}

			t.Errorf("actual does not match expected!\n---actual---\n%s\n---expected---\n%s\n", actual, expected)
		}
	})

	t.Run("ptr", func(t *testing.T) {
		// define struct with pointer
		type ptrstruct struct {
			a   int
			ptr *struct {
				b *int
			}
		}

		t.Run("is not nil, has subvalue", func(t *testing.T) {
			ptrval := 5
			st := ptrstruct{
				a:   1,
				ptr: &struct{ b *int }{b: &ptrval},
			}

			want := "a,ptr.b\n" +
				"1,5"

			actual := ToCSV([]ptrstruct{st}, []string{"a", "ptr.b"}, CSVOptions{})

			if actual != want {
				t.Errorf("\n---ToCSVHash()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
		t.Run("is not nil, does not have subvalue", func(t *testing.T) {
			st := ptrstruct{
				a:   1,
				ptr: &struct{ b *int }{},
			}

			want := "a,ptr.b\n" +
				"1,"

			actual := ToCSV([]ptrstruct{st}, []string{"a", "ptr.b"}, CSVOptions{})

			if actual != want {
				t.Errorf("\n---ToCSVHash()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
		t.Run("is nil", func(t *testing.T) {
			st := ptrstruct{
				a: 1,
			}

			want := "a,ptr,ptr.b\n" +
				"1,,"

			actual := ToCSV([]ptrstruct{st}, []string{"a", "ptr", "ptr.b"}, CSVOptions{})

			if actual != want {
				t.Errorf("\n---ToCSVHash()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
	})

	// nested pointers
	type ptrstruct struct {
		a int
		b string
	}
	type inner struct {
		inptr *int
		p     *ptrstruct
	}
	type outer struct {
		inner
		z uint
	}

	t.Run("embedded pointers, all initialized", func(t *testing.T) {
		inptrVal := -9
		ptrStructVal := ptrstruct{a: 0, b: "B"}
		v := outer{z: 10, inptr: &inptrVal, p: &ptrStructVal}
		actual := ToCSV([]outer{v}, []string{"z", "inptr", "p", "a", "b"}, CSVOptions{})
		expected := "z,inptr,p,a,b\n" +
			"10,-9,{0 B},,"
		if actual != expected {
			t.Errorf("\n---ToCSVHash()---\n'%v'\n---want---\n'%v'", actual, expected)
		}
	})
}

func TestToTable(t *testing.T) {
	t.Run("superfluous", func(t *testing.T) {
		actual := ToTable[any](nil, []string{"A", "B", "c"}, TableOptions{})

		if actual != "" {
			t.Errorf("string mismatch.\nactual%s\nexpected the empty string", actual)
		}
	})

	type d1 struct {
		one string
		Two string
	}
	type d0 struct {
		A      int
		B      int
		c      string
		depth1 d1
	}

	t.Run("depth 0, all columns", func(t *testing.T) {
		actualData := []d0{
			{A: 1, B: 2, c: "c"},
			{A: 1, B: 2, c: "c"},
		}

		expectedRows := [][]string{
			{"1", "2", "c"},
			{"1", "2", "c"},
		}
		expectedHeader := []string{"A", "B", "c"}

		expected := table.New().Rows(append([][]string{expectedHeader}, expectedRows...)...).Render()

		actual := ToTable(actualData, []string{"A", "B", "c"}, TableOptions{})
		if actual != expected {
			t.Errorf("string mismatch.\nactual%s\nexpected%s", actual, expected)
		}
	})
	t.Run("depth 1, all columns", func(t *testing.T) {
		actualData := []d0{
			{A: 1, B: 2, c: "c", depth1: d1{one: "ein", Two: "zwei"}},
			{A: 1, B: 2, c: "c", depth1: d1{one: "ein", Two: "zwei"}},
		}
		actual := ToTable(actualData, []string{"A", "B", "c", "depth1.one", "depth1.Two"}, TableOptions{})

		expectedRows := [][]string{
			{"1", "2", "c", "ein", "zwei"},
			{"1", "2", "c", "ein", "zwei"},
		}
		expectedHeader := []string{"A", "B", "c", "depth1.one", "depth1.Two"}
		expected := table.New().Rows(append([][]string{expectedHeader}, expectedRows...)...).Render()

		if actual != expected {
			t.Errorf("string mismatch.\nactual\n%s\nexpected\n%s", actual, expected)
		}
	})
	t.Run("depth 1, some columns", func(t *testing.T) {
		actualData := []d0{
			{A: 1, B: 2, c: "c", depth1: d1{one: "one", Two: "Two"}},
			{A: 1, B: 2, c: "c", depth1: d1{one: "one", Two: "Two"}},
		}
		actual := ToTable(actualData, []string{"A", "depth1.one", "depth1.Two"}, TableOptions{})

		expectedRows := [][]string{
			{"1", "one", "Two"},
			{"1", "one", "Two"},
		}
		expectedHeader := []string{"A", "depth1.one", "depth1.Two"}
		expected := table.New().Rows(append([][]string{expectedHeader}, expectedRows...)...).Render()

		if actual != expected {
			t.Errorf("string mismatch.\nactual\n%s\nexpected\n%s", actual, expected)
		}
	})
	t.Run("depth 1, some columns, varying data", func(t *testing.T) {
		actualData := []d0{
			{A: 1, B: 2, c: "c", depth1: d1{one: "one", Two: "Two"}},
			{A: 3, B: 4, c: "c2", depth1: d1{one: "one2", Two: "Two2"}},
		}
		actual := ToTable(actualData, []string{"A", "depth1.one", "depth1.Two"}, TableOptions{})

		expectedRows := [][]string{
			{"1", "one", "Two"},
			{"3", "one2", "Two2"},
		}
		expectedHeader := []string{"A", "depth1.one", "depth1.Two"}
		expected := table.New().Rows(append([][]string{expectedHeader}, expectedRows...)...).Render()

		if actual != expected {
			t.Errorf("string mismatch.\nactual\n%s\nexpected\n%s", actual, expected)
		}
	})
	t.Run("with column aliases", func(t *testing.T) {
		actualData := []d0{
			{A: 1, B: 2, c: "c", depth1: d1{one: "one", Two: "Two"}},
			{A: 3, B: 4, c: "c2", depth1: d1{one: "one2", Two: "Two2"}},
		}
		actual := ToTable(actualData, []string{"A", "depth1.one", "depth1.Two"},
			TableOptions{
				Aliases: map[string]string{"A": "a", "depth1.Two": "d1Two"},
			},
		)

		expectedRows := [][]string{
			{"1", "one", "Two"},
			{"3", "one2", "Two2"},
		}
		expectedHeader := []string{"a", "depth1.one", "d1Two"}
		expected := table.New().Rows(append([][]string{expectedHeader}, expectedRows...)...).Render()

		if actual != expected {
			t.Errorf("string mismatch.\nactual\n%s\nexpected\n%s", actual, expected)
		}
	})

	type e1 struct {
		Alpha *float32
		beta  float64
	}
	type d1p struct {
		e1
		one *string
	}
	type d0p struct {
		A       *int
		B       int
		c       *string
		D       string
		depth1p *d1p
	}

	t.Run("depth 0, w/ pointers and all columns", func(t *testing.T) {
		A, c := 1, "c"

		actualData := []d0p{
			{A: &A, B: 2, c: &c},
			{A: &A, B: 2, c: &c},
		}
		actual := ToTable(actualData, []string{"A", "B", "c"}, TableOptions{})

		expectedRows := [][]string{
			{"1", "2", "c"},
			{"1", "2", "c"},
		}
		expectedHeader := []string{"A", "B", "c"}
		expected := table.New().Rows(append([][]string{expectedHeader}, expectedRows...)...).Render()

		if actual != expected {
			t.Errorf("string mismatch.\nactual\n%s\nexpected\n%s", actual, expected)
		}
	})

	t.Run("depth 1, w/ pointers, embed, and all columns", func(t *testing.T) {
		// data for pointers
		A, c, one := 1, "c", "one"
		var Alpha float32 = 3.14
		depth1p := d1p{Alpha: &Alpha, beta: 6.28, one: &one}

		actualData := []d0p{
			{A: &A, B: 2, c: &c, D: "D", depth1p: &depth1p},
			{A: &A, B: 2, c: &c, D: "D", depth1p: &depth1p},
		}
		actual := ToTable(actualData, []string{"A", "B", "c", "D", "depth1p.Alpha", "depth1p.beta", "depth1p.one"}, TableOptions{})

		expectedRows := [][]string{
			{"1", "2", "c", "D", "3.14", "6.28", "one"},
			{"1", "2", "c", "D", "3.14", "6.28", "one"},
		}
		expectedHeader := []string{"A", "B", "c", "D", "depth1p.Alpha", "depth1p.beta", "depth1p.one"}
		expected := table.New().Rows(append([][]string{expectedHeader}, expectedRows...)...).Render()

		if actual != expected {
			t.Errorf("string mismatch.\nactual\n%s\nexpected\n%s", actual, expected)
		}
	})

	t.Run("depth 1, w/ pointers, embed, custom style, and all columns", func(t *testing.T) {
		styleFunc := func() *table.Table {
			return table.New().Border(lipgloss.OuterHalfBlockBorder()).StyleFunc(func(row, col int) lipgloss.Style {
				return lipgloss.NewStyle().Width(5).Foreground(lipgloss.Color("#AABBCC")) // set set row and column width
			})
		}

		// data for pointers
		A, c, one := 1, "c", "one"
		var Alpha float32 = 3.14
		depth1p := d1p{Alpha: &Alpha, beta: 6.28, one: &one}

		actualData := []d0p{
			{A: &A, B: 2, c: &c, D: "D", depth1p: &depth1p},
			{A: &A, B: 2, c: &c, D: "D", depth1p: &depth1p},
		}
		actual := ToTable(actualData,
			[]string{"A", "B", "c", "D", "depth1p.Alpha", "depth1p.beta", "depth1p.one"},
			TableOptions{Base: styleFunc})

		expectedRows := [][]string{
			{"1", "2", "c", "D", "3.14", "6.28", "one"},
			{"1", "2", "c", "D", "3.14", "6.28", "one"},
		}
		expectedHeader := []string{"A", "B", "c", "D", "depth1p.Alpha", "depth1p.beta", "depth1p.one"}
		expected := styleFunc().Rows(append([][]string{expectedHeader}, expectedRows...)...).Render()

		if actual != expected {
			t.Errorf("string mismatch.\nactual\n%s\nexpected\n%s", actual, expected)
		}
	})

	t.Run("header wrapping", func(t *testing.T) {
		actualData := []d0{{A: 1, B: 2, c: "c"}}

		// short headers should be left untouched, even with wrapping enabled
		short := ToTable(actualData, []string{"A", "B", "c"}, TableOptions{HeaderWrapWidth: 10})
		noWrap := ToTable(actualData, []string{"A", "B", "c"}, TableOptions{})
		if short != noWrap {
			t.Errorf("a header that already fits should render identically regardless of HeaderWrapWidth.\nwith HeaderWrapWidth\n%s\nwithout\n%s", short, noWrap)
		}

		// a long, dot-qualified header should wrap rather than get truncated with "…"
		long := ToTable(actualData, []string{"A", "B", "c"}, TableOptions{
			Aliases:         map[string]string{"c": "a.very.long.dot.qualified.header"},
			HeaderWrapWidth: 10,
		})
		if strings.Contains(long, "…") {
			t.Errorf("header was truncated instead of wrapped:\n%s", long)
		}
		// every fragment of the dot-qualified title should still be present somewhere,
		// broken across lines at the '.' boundaries rather than dropped or hard-truncated.
		for _, fragment := range []string{"a.very.", "long.dot.", "qualified.", "header"} {
			if !strings.Contains(long, fragment) {
				t.Errorf("expected wrapped header to still contain fragment %q:\n%s", fragment, long)
			}
		}
	})
}

func TestToJSON(t *testing.T) {
	t.Run("superfluous", func(t *testing.T) {
		var err error
		var a1, a2 string
		a1, err = ToJSON[any](nil, []string{"A", "B", "c"}, JSONOptions{})
		if err != nil {
			t.Error("Expected no error, got: ", err)
		}
		a2, err = ToJSON[any]([]any{}, nil, JSONOptions{})
		if err != nil {
			t.Error("Expected no error, got: ", err)
		}

		if a1 != "[]" || a2 != "[]" {
			t.Errorf("expected '[]', got (a1:%v) (a2:%v)", a1, a2)
		}
	})

	t.Run("depth 0 simple", func(t *testing.T) {
		type d0 struct {
			A int
			b int
			C string
		}
		data := []d0{
			{A: 1, b: -2, C: "C string"},
		}

		actual, err := ToJSON(data, []string{"A", "C"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if string(want) != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})

	t.Run("depth 0 all string pointers", func(t *testing.T) {
		type d0 struct {
			A *string
			b *string
			C *string
		}
		A, b, C := "1.0", "-2", "C string"
		data := []d0{
			{A: &A, b: &b, C: &C},
		}

		actual, err := ToJSON(data, []string{"A", "C"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if string(want) != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})
	t.Run("depth 0 various types", func(t *testing.T) {
		type d0 struct {
			A *string
			b *float64
			B *float64
			c *float32
			C *float32
			D uint
			E uint8
			F uint16
			G uint32
			H uint64
		}
		A, b, B := "1.0", 1.1, 2.2
		var c, C float32 = 3.3, 4.4
		var D uint = 0
		var E uint8 = 1
		var F uint16 = 2
		var G uint32 = 3
		var H uint64 = 4
		data := []d0{
			{A: &A, b: &b, B: &B, c: &c, C: &C,
				D: D, E: E, F: F, G: G, H: H},
		}

		actual, err := ToJSON(data, []string{"A", "B", "C",
			"D", "E", "F", "G", "H"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if string(want) != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})
	t.Run("depth 0 arrays", func(t *testing.T) {
		type d0 struct {
			A *[]string
			B []int
		}
		A := []string{"1", "2", "3"}
		B := []int{1, 2, 3}
		data := []d0{
			{A: &A, B: B},
		}

		actual, err := ToJSON(data, []string{"A", "B"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if string(want) != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})

	// NOTE: this test just checks that an error did not occur in parsing; it
	// does not compare the result to standard JSON encoding, as the encoder
	// cannot handle complex numbers
	t.Run("depth 0 complex", func(t *testing.T) {
		type d0 struct {
			A complex64
			B *complex128
		}
		var A complex64 = 10 + 11i
		B := complex(1.5, 8.5)
		data := []d0{
			{A: A, B: &B},
		}

		actual, err := ToJSON(data, []string{"A", "B"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		/* want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"*/

		want := "[{\"A\":{\"Real\":10,\"Imaginary\":11},\"B\":{\"Real\":1.5,\"Imaginary\":8.5}}]"

		if want != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", want, actual)
		}
	})
	t.Run("r5 depth 0 complex", func(t *testing.T) {
		type d0 struct {
			A int
			B *uint
			c string
		}
		A, B := -5, uint(1)
		data := []d0{
			{A: A, B: &B, c: "My"},
			{A: A, B: &B, c: "cat"},
			{A: A, B: &B, c: "has"},
			{A: A, B: &B, c: "a"},
			{A: A, B: &B, c: "funny"},
			{A: A, B: &B, c: "face"},
		}

		actual, err := ToJSON(data, []string{"A", "B"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if want != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", "", actual)
		}
	})
	t.Run("depth 0 unexported", func(t *testing.T) {
		type d0 struct {
			A int
			B *uint
			c string
		}
		A, B := -5, uint(1)
		data := []d0{
			{A: A, B: &B, c: "Linux or death"},
		}
		if j, err := ToJSON(data, []string{"A", "B", "c"}, JSONOptions{}); err != nil {
			t.Fatal(err)
		} else if j != `[{"A":-5,"B":1,"c":"Linux or death"}]` {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", "", j)
		}
	})
	t.Run("depth 1 simple", func(t *testing.T) {
		type d1 struct {
			A1 int
			B1 *float64
		}
		type d0 struct {
			A0     *string
			B0     string
			Depth1 d1
		}
		var A0 = "Coffee or death"
		var B0 = "donate to simply cats"
		var A1 = 5
		var B1 = 3.14
		data := []d0{
			{A0: &A0, B0: B0, Depth1: d1{A1: A1, B1: &B1}},
		}

		actual, err := ToJSON(data, []string{"A0", "B0", "Depth1.A1", "Depth1.B1"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if string(want) != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})
	// NOTE: this test must be crafted carefully because ToJSON and
	// encoding/json do not use the same sorting method.
	//
	// encoding/json sorts by struct order
	// ToJSON sorts keys alphabetically
	t.Run("r30 deep ints", func(t *testing.T) {
		const iterations = 30
		type d3 struct {
			A uint8
			B uint16
			C uint32
			D *uint64
		}
		type d2 struct {
			A2     *int64
			B2     int32
			Depth3 d3
		}
		type d1 struct {
			A1     int16
			Depth2 *d2
		}
		type d0 struct {
			A0     int8
			Depth1 d1
		}
		var (
			d3A  uint8  = math.MaxUint8
			d3B  uint16 = math.MaxUint16
			d3C  uint32 = math.MaxUint32
			d3D  uint64 = math.MaxUint64
			d2A2 int64  = math.MaxInt64
			d2B2 int32  = math.MaxInt32
			d1A1 int16  = math.MaxInt16
			d0A0 int8   = math.MaxInt8
		)

		data := make([]d0, iterations)
		for i := range iterations {
			data[i] = d0{A0: d0A0,
				Depth1: d1{A1: d1A1,
					Depth2: &d2{A2: &d2A2, B2: d2B2,
						Depth3: d3{A: d3A, B: d3B, C: d3C, D: &d3D}}}}
		}

		actual, err := ToJSON(data, []string{"A0",
			"Depth1.A1",
			"Depth1.Depth2.A2", "Depth1.Depth2.B2",
			"Depth1.Depth2.Depth3.A", "Depth1.Depth2.Depth3.B", "Depth1.Depth2.Depth3.C", "Depth1.Depth2.Depth3.D"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if want != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})
	// NOTE: this test must be crafted carefully because ToJSON and
	// encoding/json do not use the same sorting method.
	//
	// encoding/json sorts by struct order
	// ToJSON sorts keys alphabetically
	t.Run("depth 1 embedding", func(t *testing.T) {
		type d1 struct {
			C1 int
			D1 *float64
		}
		type d0 struct {
			A0 *string
			B0 float32
			d1
		}
		var A0 = "Go drink some water"
		var B0 float32 = 12.8
		var C1 = 5
		var D1 = 3.14
		data := []d0{
			{A0: &A0, B0: B0, C1: C1, D1: &D1},
		}

		actual, err := ToJSON(data, []string{"A0", "B0", "C1", "D1"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if string(want) != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})
	t.Run("depth 1 embedding w/ disordered columns", func(t *testing.T) {
		type d1 struct {
			C1 int
			D1 *float64
		}
		type d0 struct {
			A0 *string
			B0 float32
			d1
		}
		var A0 = "Go drink some water"
		var B0 float32 = 12.8
		var C1 = 5
		var D1 = 3.14
		data := []d0{
			{A0: &A0, B0: B0, C1: C1, D1: &D1},
		}

		actual, err := ToJSON(data, []string{"C1", "D1", "B0", "A0"}, JSONOptions{})
		if err != nil {
			panic(err)
		}

		var want = "["
		for _, d := range data {
			w, err := json.Marshal(d)
			if err != nil {
				panic(err)
			}
			want += string(w) + ","
		}
		want = strings.TrimSuffix(want, ",")
		want += "]"

		if string(want) != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})
	t.Run("depth 1 embedding w/ disordered columns and aliases", func(t *testing.T) {
		type d1 struct {
			C1 int
			D1 *float64
		}
		type d0 struct {
			A0 *string
			B0 float32
			d1
		}
		var A0 = "Go drink some water"
		var B0 float32 = 12.8
		var C1 = 5
		var D1 = 3.14
		data := []d0{
			{A0: &A0, B0: B0, C1: C1, D1: &D1},
		}

		actual, err := ToJSON(data, []string{"C1", "D1", "B0", "A0"},
			JSONOptions{Aliases: map[string]string{"D1": "delamain", "A0": "water_reminder", "fakecolumn": "does not matter"}})
		if err != nil {
			panic(err)
		}

		want := `[{"B0":12.8,"C1":5,"delamain":3.14,"water_reminder":"Go drink some water"}]`

		if want != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})

	// NOTE: this test must be crafted carefully because ToJSON and
	// encoding/json do not use the same sorting method.
	//
	// encoding/json sorts by struct order
	// ToJSON sorts keys alphabetically
	t.Run("r30 deep ints with aliases", func(t *testing.T) {
		const iterations = 30
		type d3 struct {
			A uint8
			B uint16
			C uint32
			D *uint64
		}
		type d2 struct {
			A2     *int64
			B2     int32
			Depth3 d3
		}
		type d1 struct {
			A1     int16
			Depth2 *d2
		}
		type d0 struct {
			A0     int8
			Depth1 d1
		}
		var (
			d3A  uint8  = math.MaxUint8
			d3B  uint16 = math.MaxUint16
			d3C  uint32 = math.MaxUint32
			d3D  uint64 = math.MaxUint64
			d2A2 int64  = math.MaxInt64
			d2B2 int32  = math.MaxInt32
			d1A1 int16  = math.MaxInt16
			d0A0 int8   = math.MaxInt8
		)

		data := make([]d0, iterations)
		for i := range iterations {
			data[i] = d0{A0: d0A0,
				Depth1: d1{A1: d1A1,
					Depth2: &d2{A2: &d2A2, B2: d2B2,
						Depth3: d3{A: d3A, B: d3B, C: d3C, D: &d3D}}}}
		}

		actual, err := ToJSON(data, []string{
			"A0",
			"Depth1.A1",
			"Depth1.Depth2.A2", "Depth1.Depth2.B2",
			"Depth1.Depth2.Depth3.A", "Depth1.Depth2.Depth3.B", "Depth1.Depth2.Depth3.C", "Depth1.Depth2.Depth3.D"},
			JSONOptions{Aliases: map[string]string{"A0": "arms_akimbo",
				"Depth1.A1":              "glass_animals",
				"Depth1.Depth2.A2":       "red_hot_chili_peppers",
				"Depth1.Depth2.B2":       "ab.abhi_the_nomad",
				"Depth1.Depth2.Depth3.A": "lex_leosis",
				"Depth1.Depth2.Depth3.B": "diveliner",
				"Depth1.Depth2.Depth3.C": "aries",
				"Depth1.Depth2.Depth3.D": "hippo_campus"}})
		if err != nil {
			panic(err)
		}

		want := `[{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807},{"ab":{"abhi_the_nomad":2147483647},"aries":4294967295,"arms_akimbo":127,"diveliner":65535,"glass_animals":32767,"hippo_campus":18446744073709551615,"lex_leosis":255,"red_hot_chili_peppers":9223372036854775807}]`
		if want != actual {
			t.Errorf("want <> actual:\nwant: '%v'\nactual: '%v'\n", string(want), actual)
		}
	})

	t.Run("traverse nil struct", func(t *testing.T) {
		// this test checks that a nil anywhere on a value's path is a JSON null, rather than a zero value

		// define struct with pointer
		type ptrstruct struct {
			a   int
			ptr *struct {
				b *int
				z uint
			}
		}

		t.Run("struct and ptr child are both initialized", func(t *testing.T) {
			ptrval := 5
			st := ptrstruct{
				a: 1,
				ptr: &struct {
					b *int
					z uint
				}{b: &ptrval},
			}

			want := "[{\"a\":1,\"ptr\":{\"b\":5,\"z\":0}}]"

			actual, err := ToJSON([]ptrstruct{st}, []string{"a", "ptr.b", "ptr.z"}, JSONOptions{})
			if err != nil {
				t.Fatal(err)
			}

			if actual != want {
				t.Errorf("\n---ToJSON()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
		t.Run("struct is initialized, but ptr child is nil", func(t *testing.T) {
			st := ptrstruct{
				a: 1,
				ptr: &struct {
					b *int
					z uint
				}{},
			}

			want := "[{\"a\":1,\"ptr\":{\"b\":null,\"z\":0}}]"

			actual, err := ToJSON([]ptrstruct{st}, []string{"a", "ptr.b", "ptr.z"}, JSONOptions{})
			if err != nil {
				t.Fatal(err)
			}

			if actual != want {
				t.Errorf("\n---ToJSON()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
		t.Run("struct is nil", func(t *testing.T) {
			st := ptrstruct{
				a: 1,
			}

			want := "[{\"a\":1,\"ptr\":{\"b\":null,\"z\":null}}]"

			actual, err := ToJSON([]ptrstruct{st}, []string{"a", "ptr.b", "ptr.z"}, JSONOptions{})
			if err != nil {
				t.Fatal(err)
			}

			if actual != want {
				t.Errorf("\n---ToJSON()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
		t.Run("multi-nested structs", func(t *testing.T) {
			// define struct with pointer
			type nest struct {
				a   int
				ptr *struct {
					b    *int
					ptr2 *struct {
						ptr3 *struct {
							z string
						}
					}
				}
			}

			st := nest{
				a: 1,
			}

			want := "[{\"a\":1,\"ptr\":{\"b\":null,\"ptr2\":{\"ptr3\":{\"z\":null}}}}]"

			actual, err := ToJSON([]nest{st}, []string{"a", "ptr.b", "ptr.ptr2.ptr3.z"}, JSONOptions{})
			if err != nil {
				t.Fatal(err)
			}

			if actual != want {
				t.Errorf("\n---ToJSON()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
		t.Run("multi-nested structs with a top-level pointer", func(t *testing.T) {
			// define struct with pointer
			type nest struct {
				a   int
				ptr *struct {
					b    *int
					ptr2 *struct {
						ptr3 *struct {
							z string
						}
					}
				}
			}

			st := &nest{
				a: 1,
			}

			want := "[{\"a\":1,\"ptr\":{\"b\":null,\"ptr2\":{\"ptr3\":{\"z\":null}}}}]"

			actual, err := ToJSON([]*nest{st}, []string{"a", "ptr.b", "ptr.ptr2.ptr3.z"}, JSONOptions{})
			if err != nil {
				t.Fatal(err)
			}

			if actual != want {
				t.Errorf("\n---ToJSON()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
	})
	/*t.Run("path collisions", func(t *testing.T) {
		// these tests all pass in variations on specifying parent+child columns in the same call
		t.Run("no pointers", func(t *testing.T) {
			type noptrs struct {
				a int
				b struct {
					c string
					d float32
				}
			}

			data := []noptrs{
				{a: 8, b: struct {
					c string
					d float32
				}{c: "10", d: 3.14}},
			}
			want := "[{\"a\":8,\"b\":\"{10}\"}]"

			got, err := ToJSON(data, []string{"a", "b.c", "b"}, JSONOptions{})
			if err != nil {
				t.Error(err)
			}
			if got != want {
				t.Errorf("\n---ToJSON()---\n'%v'\n---want---\n'%v'", got, want)
			}
		})
		t.Run("struct is nil, both parent and children columns requested", func(t *testing.T) {
			type ptrstruct struct {
				a   int
				ptr *struct {
					b *int
					z uint
				}
			}
			st := ptrstruct{
				a: 1,
			}

			want := "[{\"a\":1,\"ptr\":{\"b\":\"nil\",\"z\":0}}]"

			actual, err := ToJSON([]ptrstruct{st}, []string{"a", "ptr", "ptr.b", "ptr.z"}, JSONOptions{})
			if err != nil {
				t.Fatal(err)
			}

			if actual != want {
				t.Errorf("\n---ToJSON()---\n'%v'\n---want---\n'%v'", actual, want)
			}
		})
	})*/

}

func TestFindQualifiedField(t *testing.T) {
	type lvl3 struct {
		d int
		e struct {
			a string
			b string
		}
	}
	// strutures to test on
	type lvl2 struct {
		b  uint
		c  *string
		l3 *lvl3
	}
	type lvl1 struct {
		lvl2
		l2 lvl2
		a  string
	}

	// silence "unused" warnings as we only care about types
	c := "c"
	var _ lvl1 = lvl1{l2: lvl2{b: 0, c: &c, l3: &lvl3{d: -8,
		e: struct {
			a string
			b string
		}{a: "", b: ""}}}, b: 9, a: "a"}

	t.Run("depth 0", func(t *testing.T) {
		exp, expFound := reflect.TypeFor[lvl1]().FieldByName("a")
		got, gotFound, _, err := FindQualifiedField("a", lvl1{})
		if err != nil {
			panic(err)
		}
		if gotFound != expFound {
			t.Errorf("found mismatch: got(%v) != expected(%v)", gotFound, expFound)
		}

		if !reflect.DeepEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
			return
		}
	})
	t.Run("depth 0 pointer", func(t *testing.T) {
		exp, expFound := reflect.TypeFor[lvl2]().FieldByName("c")
		got, gotFound, _, err := FindQualifiedField("c", lvl2{})
		if err != nil {
			panic(err)
		}
		if gotFound != expFound {
			t.Errorf("found mismatch: got(%v) != expected(%v)", gotFound, expFound)
		}

		if !reflect.DeepEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
			return
		}
	})

	t.Run("promoted", func(t *testing.T) {
		exp, expFound := reflect.TypeFor[lvl1]().FieldByName("b")
		got, gotFound, _, err := FindQualifiedField("b", lvl1{})
		if err != nil {
			panic(err)
		}
		if gotFound != expFound {
			t.Errorf("found mismatch: got(%v) != expected(%v)", gotFound, expFound)
		}

		if !reflect.DeepEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
			return
		}
	})

	t.Run("promoted pointer", func(t *testing.T) {
		exp, expFound := reflect.TypeFor[lvl1]().FieldByName("c")
		got, gotFound, _, err := FindQualifiedField("c", lvl1{})
		if err != nil {
			panic(err)
		}
		if gotFound != expFound {
			t.Errorf("found mismatch: got(%v) != expected(%v)", gotFound, expFound)
		}

		if !reflect.DeepEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
		}
	})
	t.Run("named struct navigation", func(t *testing.T) {

		var expIndexPath = []int{1, 0}
		var exp = reflect.TypeFor[lvl1]().FieldByIndex(expIndexPath)

		got, _, gotIndexPath, err := FindQualifiedField("l2.b", lvl1{})
		if err != nil {
			panic(err)
		}

		if !structFieldsEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
		}

		if len(gotIndexPath) != len(expIndexPath) {
			t.Errorf("path len mismatch: gotPath(%v) != expectedPath(%v)", gotIndexPath, expIndexPath)
		}

		for i := range gotIndexPath {
			if gotIndexPath[i] != expIndexPath[i] {
				t.Errorf("path mismatch @ index [%d]: gotPath(%v) != expectedPath(%v)", i, gotIndexPath, expIndexPath)
			}
		}

	})
	t.Run("named struct navigation outer -> (embed) -> too -> mu", func(t *testing.T) {
		var expIndexPath = []int{0, 1, 0}
		var exp = reflect.TypeFor[outer]().FieldByIndex(expIndexPath)

		got, _, gotIndexPath, err := FindQualifiedField("too.mu", outer{})
		if err != nil {
			panic(err)
		}

		if !structFieldsEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
		}

		if len(gotIndexPath) != len(expIndexPath) {
			t.Errorf("path len mismatch: gotPath(%v) != expectedPath(%v)", gotIndexPath, expIndexPath)
		}

		for i := range gotIndexPath {
			if gotIndexPath[i] != expIndexPath[i] {
				t.Errorf("path mismatch @ index [%d]: gotPath(%v) != expectedPath(%v)", i, gotIndexPath, expIndexPath)
			}
		}

	})
	t.Run("named struct navigation outer -> (embed) -> too -> mu fail (no equity)", func(t *testing.T) {

		// access one field too far within too

		var exp = reflect.TypeFor[outer]().FieldByIndex([]int{0, 1, 1})

		got, _, _, err := FindQualifiedField("too.mu", outer{})
		if err != nil {
			panic(err)
		}

		if structFieldsEqual(got, exp) {
			t.Errorf("equality mismatch expected but found equity: got(%v) != expected(%v)", got, exp)
			return
		}
	})
	t.Run("named struct navigation ptr", func(t *testing.T) {

		var exp = reflect.TypeFor[lvl1]().FieldByIndex([]int{0, 1})

		got, _, _, err := FindQualifiedField("l2.c", lvl1{})
		if err != nil {
			panic(err)
		}

		if !structFieldsEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
			return
		}
	})

	t.Run("embedded + depth 2", func(t *testing.T) {
		var exp = reflect.TypeFor[lvl1]().FieldByIndex([]int{0, 2, 0})

		got, _, _, err := FindQualifiedField("l3.d", lvl1{})
		if err != nil {
			panic(err)
		}

		if !structFieldsEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
			return
		}
	})

	t.Run("depth 3", func(t *testing.T) {
		var exp = reflect.TypeFor[lvl1]().FieldByIndex([]int{0, 2, 0})

		got, _, _, err := FindQualifiedField("l2.l3.d", lvl1{})
		if err != nil {
			panic(err)
		}

		if !structFieldsEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
		}
	})

	// test accessing fields within first-class struct, e, embedded at depth 0,
	// in struct lvl3
	t.Run("first-class internal struct @ depth 0", func(t *testing.T) {
		var exp = reflect.TypeFor[lvl3]().FieldByIndex([]int{1, 1})

		got, _, _, err := FindQualifiedField("e.b", lvl3{})
		if err != nil {
			panic(err)
		}

		if !structFieldsEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
		}
	})

	t.Run("deeply nested first-class struct", func(t *testing.T) {
		var exp = reflect.TypeFor[lvl1]().FieldByIndex([]int{1, 2, 1, 1})

		got, _, _, err := FindQualifiedField("l2.l3.e.b", lvl1{})
		if err != nil {
			panic(err)
		}

		if !structFieldsEqual(got, exp) {
			t.Errorf("equality mismatch: got(%v) != expected(%v)", got, exp)
		}
	})

	t.Run("empty column name", func(t *testing.T) {
		field, found, index, err := FindQualifiedField("", lvl1{})
		if err != nil {
			t.Error(err)
		}
		if found != false {
			t.Error("found field. expected found == false")
		}
		if index != nil {
			t.Errorf("index should be nil. Got: %v", index)
		}
		if !reflect.DeepEqual(field, reflect.StructField{}) {
			t.Errorf("field mismatch. Expected empty StructField{}, got: %v", field)
		}
	})

	t.Run("nil struct", func(t *testing.T) {
		field, found, index, err := FindQualifiedField("a", nil)
		want := ErrStructIsNil
		if !errors.Is(err, want) {
			t.Errorf("Expected '%v', got '%v'", want, err)
		}
		if found != false {
			t.Error("found field. expected found == false")
		}
		if index != nil {
			t.Errorf("index should be nil. Got: %v", index)
		}
		if !reflect.DeepEqual(field, reflect.StructField{}) {
			t.Errorf("field mismatch. Expected empty StructField{}, got: %v", field)
		}
	})

	t.Run("not a struct", func(t *testing.T) {
		field, found, index, err := FindQualifiedField("a", map[string]string{})
		want := ErrNotAStruct
		if !errors.Is(err, want) {
			t.Errorf("Expected '%v', got '%v'", want, err)
		}
		if found != false {
			t.Error("found field. expected found == false")
		}
		if index != nil {
			t.Errorf("index should be nil. Got: %v", index)
		}
		if !reflect.DeepEqual(field, reflect.StructField{}) {
			t.Errorf("field mismatch. Expected empty StructField{}, got: %v", field)
		}
	})
}

// Fields returned by FindQualifiedField retain their true, nested index while
// fetching via FindByIndex or iterative Field() calls do not.
// Therefore, we cannot use DeepEqual() for comparison, but want to compare as
// much else as possible and makes sense for all primatives.
func structFieldsEqual(x reflect.StructField, y reflect.StructField) bool {
	return (x.Anonymous == y.Anonymous &&
		x.Name == y.Name &&
		x.Offset == y.Offset &&
		x.PkgPath == y.PkgPath &&
		x.Tag == y.Tag &&
		x.Type == y.Type &&
		x.IsExported() == y.IsExported() &&
		x.Type.Align() == y.Type.Align())
}

func TestStructFieldsErrors(t *testing.T) {
	t.Run("struct is nil", func(t *testing.T) {
		c, err := StructFields(nil, true)
		if !errors.Is(err, ErrStructIsNil) || c != nil {
			t.Errorf("Error value mismatch: err: %v c: %v", err, c)
		}
	})
	t.Run("not a struct", func(t *testing.T) {
		m := make(map[string]int)
		c, err := StructFields(m, true)
		if !errors.Is(err, ErrNotAStruct) || c != nil {
			t.Errorf("Error value mismatch: err: %v c: %v", err, c)
		}
	})
}

type dblmbd struct {
	Y string
}
type mbd struct {
	dblmbd
	z string
}
type triple struct {
	mbd
	ins mbd
	dbl dblmbd
	A   int
	b   uint
}

type inner2 struct {
	z    *string
	None string
}

type ptr struct {
	A        *int
	b        *int
	innerptr *inner2
	Inner    inner2
	non      string
}

// opaqueWrapper mimics client/types' Optional[T]/Nullable[T]: a struct with
// only unexported fields that explicitly opts out of struct-field
// recursion via the same IsOpaqueValue marker those types implement.
type opaqueWrapper struct {
	value string
	valid bool
}

func (opaqueWrapper) IsOpaqueValue() bool { return true }

// String mirrors Nullable[T]'s real Stringer contract: invalid/null prints
// "null", otherwise the underlying value. Opting out of struct-field
// recursion (IsOpaqueValue) says nothing about how to print the leaf value
// once recursion stops -- that's this method's job, and without it %v falls
// back to a raw dump of value/valid.
func (o opaqueWrapper) String() string {
	if !o.valid {
		return "null"
	}
	return o.value
}

// plainUnexported has the exact same all-unexported-fields shape as
// opaqueWrapper, but does NOT implement IsOpaqueValue. It must NOT be
// treated as a leaf merely because it happens to have no exported fields --
// that's also the shape of an ordinary struct embedding an unexported-named
// type (see mbd/dblmbd above), which legitimately needs to be recursed
// into to reach fields nested further down.
type plainUnexported struct {
	value string
	valid bool
}

type hasOpaqueField struct {
	Wrapped opaqueWrapper
	Plain   plainUnexported
	Normal  string
}

func TestStructFieldsAll(t *testing.T) {

	// silence "unused" warnings as we only care about types
	a, b, z, non := 1, 2, "Z", "NON"
	var _ ptr = ptr{A: &a, b: &b, innerptr: &inner2{z: &z, None: "NONE"}, Inner: inner2{}, non: non}

	type args struct {
		st any
	}

	tripleWant := []string{"mbd.dblmbd.Y", "mbd.z", "ins.dblmbd.Y", "ins.z", "dbl.Y", "A", "b"}

	tests := []struct {
		name        string
		args        args
		wantColumns []string
	}{
		{"single level", args{st: dblmbd{Y: "y string"}}, []string{"Y"}},
		{"second level", args{st: mbd{z: "z string", dblmbd: dblmbd{Y: "y sting"}}}, []string{"dblmbd.Y", "z"}},
		{"third level", args{
			st: triple{
				A:   -780,
				b:   1,
				dbl: dblmbd{Y: "y string"},
				ins: mbd{z: "z string", dblmbd: dblmbd{Y: "y string 2"}},
				mbd: mbd{dblmbd: dblmbd{Y: "y string 3"},
					z: "z string 2"},
			}}, tripleWant},
		{"third level valueless", args{st: triple{}}, tripleWant},
		{"third level pointer", args{st: &triple{}}, tripleWant},
		{"pointers", args{ptr{}}, []string{"A", "b", "innerptr.z", "innerptr.None", "Inner.z", "Inner.None", "non"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotColumns, err := StructFields(tt.args.st, false)
			if err != nil {
				t.Error(err)
			}
			if !reflect.DeepEqual(gotColumns, tt.wantColumns) {
				t.Errorf("StructFields() = %v, want %v", gotColumns, tt.wantColumns)
			}
		})
	}

	t.Run("time handling", func(t *testing.T) {
		now := time.Now()
		st := struct {
			Exported   time.Time
			unexported time.Time
			Normal     string
		}{
			now,
			now,
			"normal",
		}

		// time requires special handling as it is technically a struct with no exported fields
		cols, err := StructFields(st, true)
		if err != nil {
			t.Error(err)
		}
		if len(cols) != 2 {
			t.Errorf("expected 2 exported columns, got %d", len(cols))
		}
		// ensure time values get printed properly
		out := ToCSV(
			[]struct {
				Exported   time.Time
				unexported time.Time
				Normal     string
			}{st},
			[]string{"Exported", "Normal"},
			CSVOptions{},
		)
		// times are printed via MarshalText (RFC3339), not Go's default String format
		wantOut := "Exported,Normal\n" +
			now.Format(time.RFC3339Nano) + ",normal"
		if out != wantOut {
			t.Fatalf("expected \"%s\", got %s", wantOut, out)
		}
	})

	// "opaque struct field" pins the leaf treatment for types like
	// client/types' Optional[T]/Nullable[T] that explicitly implement
	// IsOpaqueValue, using a plain unrelated struct instead of depending on
	// client/types. It also pins the negative case: a struct with the exact
	// same all-unexported-fields shape that does NOT implement the marker
	// must NOT be treated as a leaf -- that would regress to the unsound
	// "no exported fields => leaf" heuristic that breaks mbd/dblmbd above
	// (an ordinary struct embedding an unexported-named type also has no
	// *directly* exported fields, yet still needs recursing into).
	t.Run("opaque struct field", func(t *testing.T) {
		want := []string{"Wrapped", "Normal"}
		cols, err := StructFields(hasOpaqueField{}, true)
		if err != nil {
			t.Error(err)
		}
		if !reflect.DeepEqual(cols, want) {
			t.Errorf("exportedOnly=true: StructFields() = %v, want %v", cols, want)
		}

		// Without exportedOnly: the IsOpaqueValue-marked field is still a
		// single leaf ("Wrapped"), but the unmarked plainUnexported field's
		// internals DO surface (matching how mbd's unexported "z" field
		// surfaces in this mode) since nothing tells the walker it's opaque.
		want = []string{"Wrapped", "Plain.value", "Plain.valid", "Normal"}
		cols, err = StructFields(hasOpaqueField{}, false)
		if err != nil {
			t.Error(err)
		}
		if !reflect.DeepEqual(cols, want) {
			t.Errorf("exportedOnly=false: StructFields() = %v, want %v", cols, want)
		}
	})
}

// pins the output of expected opaque types
// (ex: a struct with exclusively unexported fields like our Optional[T]/Nullable[T] types).
//
// A type needs BOTH IsOpaqueValue (to stop recursing) and String() (to know how to print the leaf)
// to be usable as a struct field in this package's output. Otherwise, it prints raw.
func TestOpaqueValueRendersViaStringer(t *testing.T) {
	t.Run("FullyImplementOpaqueTypes", func(t *testing.T) {
		type row struct {
			Live    opaqueWrapper
			Deleted opaqueWrapper
		}
		data := []row{
			{Live: opaqueWrapper{valid: false}, Deleted: opaqueWrapper{value: "2026-09-17", valid: true}},
		}

		got := ToCSV(data, []string{"Live", "Deleted"}, CSVOptions{})
		want := "Live,Deleted\n" + "null,2026-09-17"
		if got != want {
			t.Errorf("ToCSV() = %q, want %q", got, want)
		}
	})
}

func TestStructFieldsExported(t *testing.T) {

	tripleWant := []string{"A"}

	tests := []struct {
		name        string
		args        any
		wantColumns []string
	}{
		{"single level", dblmbd{Y: "y string"}, []string{"Y"}},
		{"second level", mbd{z: "z string", Y: "y sting"}, []string{}},
		{"third level",
			triple{
				A:   -780,
				b:   1,
				dbl: dblmbd{Y: "y string"},
				ins: mbd{z: "z string", dblmbd: dblmbd{Y: "y string 2"}},
				Y:   "y string 3",
				z:   "z string 2",
			}, tripleWant},
		{"third level valueless", triple{}, tripleWant},
		{"third level pointer", &triple{}, tripleWant},
		{"pointers", ptr{}, []string{"A", "Inner.None"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotColumns, err := StructFields(tt.args, true)
			if err != nil {
				t.Error(err)
			}
			if !reflect.DeepEqual(gotColumns, tt.wantColumns) {
				t.Errorf("StructFields() = %v, want %v", gotColumns, tt.wantColumns)
			}
		})
	}
	//#endregion exportedOnly
}

func TestGoFormatStruct(t *testing.T) {
	tests := []struct {
		name string
		args struct {
			sts            []any
			exportedOnly   bool
			dotReplacement rune
			pkg            string
		}
		want    string
		wantErr bool
	}{
		{"error: not a struct", struct {
			sts            []any
			exportedOnly   bool
			dotReplacement rune
			pkg            string
		}{[]any{fauxInt(8)}, false, '.', ""}, "", true},
		{"error: duplicate structs", struct {
			sts            []any
			exportedOnly   bool
			dotReplacement rune
			pkg            string
		}{[]any{too{}, too{yu: 1}}, false, '.', "tt"}, "", true},
		{"single, flat struct with no native exports and exportOnly",
			struct {
				sts            []any
				exportedOnly   bool
				dotReplacement rune
				pkg            string
			}{[]any{too{}}, true, '_', "tt"},
			`// Code generated by weave - DO NOT EDIT.
		package tt

        const ()
		`, false},
		{"single, flat struct with no native exports and !exportOnly",
			struct {
				sts            []any
				exportedOnly   bool
				dotReplacement rune
				pkg            string
			}{[]any{too{}}, false, '_', "tt"},
			`// Code generated by weave - DO NOT EDIT.
		package tt

        const (
				Weave_too_mu string = "mu"
				Weave_too_yu string = "yu"
		)
		`, false},
		{"multiple anonymous flat structs, exportedOnly",
			struct {
				sts            []any
				exportedOnly   bool
				dotReplacement rune
				pkg            string
			}{[]any{
				too{},
				struct{ Name string }{},
				struct {
					Name  string
					value int
				}{},
				struct{}{}, // shouldn't print and shouldn't increment anonCount
				struct {
					a struct{} // shouldn't print
					b struct {
						Z string // shouldn't be included as parent is not exported
					}
					Name struct{} // shouldn't print
				}{}}, true, '_', "tt"},
			`// Code generated by weave - DO NOT EDIT.
						package tt

				        const (
		                	Anon0_Name string = "Name"

		                	Anon1_Name string = "Name"
		        		)
						`, false},
		{"multiple anonymous flat structs, !exportedOnly",
			struct {
				sts            []any
				exportedOnly   bool
				dotReplacement rune
				pkg            string
			}{[]any{
				too{},
				struct{ Name string }{},
				struct {
					Name  string
					value int
				}{},
				struct{}{}, // shouldn't print and shouldn't increment anonCount
				struct {
					a struct{} // shouldn't print
					b struct {
						Z string
					}
					Name struct{} // shouldn't print
				}{}}, false, '_', "tt"},
			`// Code generated by weave - DO NOT EDIT.
						package tt

				        const (
		                	Weave_too_mu string = "mu"
		                	Weave_too_yu string = "yu"

		                	Anon0_Name string = "Name"

		                	Anon1_Name string = "Name"
		                	Anon1_value  string = "value"

		                	Anon2_b_Z string = "b.Z"
		        		)
						`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotErr := GoFormatStructs(tt.args.sts, tt.args.exportedOnly, tt.args.dotReplacement, tt.args.pkg)
			if gotErr != nil {
				if !tt.wantErr {
					t.Errorf("GoFormatStruct() failed: %v", gotErr)
				}
				return
			}
			if tt.wantErr {
				t.Fatal("GoFormatStruct() succeeded unexpectedly")
			}
			// don't bother with whitespace errors or formatting differences
			if b, err := format.Source([]byte(tt.want)); err != nil {
				t.Fatalf("failed to format want: %v", err)
			} else {
				tt.want = string(b)
			}
			tt.want = strings.TrimSpace(tt.want)
			if tt.want != strings.TrimSpace(got) {
				t.Errorf("got = %v, want %v", got, tt.want)
			}
		})
	}
}

// ToJSON must keep each value's JSON type (agents parse this output), and ToCSV must print values
// unambiguously.
func TestJSONTyping(t *testing.T) {
	type inner struct{ N int }
	type withDur struct{ D time.Duration }
	type typed struct {
		Admin   bool
		When    time.Time
		Nilptr  *int
		NilSt   *inner
		ID      uuid.UUID
		IP      net.IP
		Raw     json.RawMessage
		Labels  []string
		NoLabel []string
		Meta    map[string]int
		NoMeta  map[string]int
		Dur     time.Duration
		Nested  withDur // a field v2 has no default for must not degrade its whole struct
	}
	when := time.Date(2026, 12, 3, 17, 20, 35, 500000000, time.UTC)
	id := uuid.MustParse("52985695-ae81-4e82-ba1d-bce54f96def7")
	data := []typed{{
		Admin:  false,
		When:   when,
		ID:     id,
		IP:     net.ParseIP("10.0.0.1"),
		Raw:    json.RawMessage(`{"k":[1,2]}`),
		Labels: []string{"a b", "c"},
		Meta:   map[string]int{"x": 1},
		Dur:    1500 * time.Millisecond,
		Nested: withDur{D: time.Second},
	}}
	cols := []string{"Admin", "When", "Nilptr", "NilSt.N", "ID", "IP", "Raw", "Labels", "NoLabel", "Meta",
		"NoMeta", "Dur", "Nested"}

	t.Run("json", func(t *testing.T) {
		out, err := ToJSON(data, cols, JSONOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("invalid JSON %q: %v", out, err)
		}
		if len(got) != 1 {
			t.Fatalf("expected 1 object, got %d: %s", len(got), out)
		}
		g := got[0]
		want := map[string]any{
			"Admin":   false,
			"When":    "2026-12-03T17:20:35.5Z",
			"Nilptr":  nil,
			"NilSt":   map[string]any{"N": nil},
			"ID":      id.String(),
			"IP":      "10.0.0.1",
			"Raw":     map[string]any{"k": []any{float64(1), float64(2)}},
			"Labels":  []any{"a b", "c"},
			"NoLabel": []any{},
			"Meta":    map[string]any{"x": float64(1)},
			"NoMeta":  map[string]any{},
			"Dur":     float64(1500000000), // nanoseconds, per jsoncompat.Opts
			"Nested":  map[string]any{"D": float64(1000000000)},
		}
		if !reflect.DeepEqual(want, g) {
			t.Errorf("wrong typing\n---got---\n%#v\n---want---\n%#v\n---raw---\n%s", g, want, out)
		}
	})
	t.Run("csv", func(t *testing.T) {
		out := ToCSV(data, cols, CSVOptions{})
		recs, err := csv.NewReader(strings.NewReader(out)).ReadAll()
		if err != nil {
			t.Fatalf("invalid CSV %q: %v", out, err)
		}
		if len(recs) != 2 {
			t.Fatalf("expected a header and 1 row, got %d", len(recs))
		}
		want := []string{"false", "2026-12-03T17:20:35.5Z", "", "", id.String(), "10.0.0.1",
			`{"k":[1,2]}`, `["a b","c"]`, "[]", `{"x":1}`, "{}", "1.5s", `{"D":1000000000}`}
		if !reflect.DeepEqual(want, recs[1]) {
			t.Errorf("wrong cells\n---got---\n%q\n---want---\n%q", recs[1], want)
		}
	})
}

// unexported float32s skip encoding/json, so the by-kind fallback must keep 32-bit precision
func TestJSONUnexportedFloat32(t *testing.T) {
	type s struct{ f float32 }
	out, err := ToJSON([]s{{f: 0.1}}, []string{"f"}, JSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"f":0.1}]`; out != want {
		t.Errorf("want %s, got %s", want, out)
	}
}

// slices of pointers must work, and a nil row is a nil at the head of every column's path
func TestPointerRows(t *testing.T) {
	type s struct{ A int }
	rows := []*s{{A: 1}, nil}
	if got, want := ToCSV(rows, []string{"A"}, CSVOptions{}), "A\n1\n\"\""; got != want {
		t.Errorf("csv: want %q, got %q", want, got)
	}
	if got, err := ToJSON(rows, []string{"A"}, JSONOptions{}); err != nil || got != `[{"A":1},{"A":null}]` {
		t.Errorf("json: got %q (err: %v)", got, err)
	}
	if got := ToTable(rows, []string{"A"}, TableOptions{}); !strings.Contains(got, "1") || strings.Contains(got, "nil") {
		t.Errorf("table: got %q", got)
	}
}

// a trailing row of empty (nil) cells must survive, and readers must see every row
func TestCSVTrailingEmptyRows(t *testing.T) {
	type s struct {
		A *int
		B string
	}
	one := 1
	for _, cols := range [][]string{{"A", "B"}, {"A"}} {
		out := ToCSV([]*s{{A: &one, B: "x "}, nil}, cols, CSVOptions{})
		recs, err := csv.NewReader(strings.NewReader(out)).ReadAll()
		if err != nil || len(recs) != 3 {
			t.Fatalf("cols %v: want 3 records, got %q (err: %v) from %q", cols, recs, err, out)
		}
		if len(cols) == 2 && recs[1][1] != "x " {
			t.Errorf("trailing whitespace lost: %q", recs[1][1])
		}
	}
}

// EncodingOptions layer on top of DefaultEncodeOptions rather than replacing them
func TestEncodingOptions(t *testing.T) {
	type s struct {
		L []string
		D []time.Duration
	}
	data := []s{{D: []time.Duration{time.Second}}}
	opt := jsonv2.FormatNilSliceAsNull(true)

	out, err := ToJSON(data, []string{"L", "D"}, JSONOptions{EncodingOptions: opt})
	if want := `[{"D":[1000000000],"L":null}]`; err != nil || out != want {
		t.Errorf("json: want %s, got %s (err: %v)", want, out, err)
	}
	if got, want := ToCSV(data, []string{"L", "D"}, CSVOptions{EncodingOptions: opt}), "L,D\nnull,[1000000000]"; got != want {
		t.Errorf("csv: want %q, got %q", want, got)
	}
}

// a column and its parent: the later one in columns wins, rather than erroring or dropping data
func TestJSONParentChildColumns(t *testing.T) {
	type in struct{ B int }
	type s struct{ A in }
	data := []s{{A: in{B: 1}}}
	for _, tc := range []struct {
		cols []string
		want string
	}{
		{[]string{"A", "A.B"}, `[{"A":{"B":1}}]`},
		{[]string{"A.B", "A"}, `[{"A":{"B":1}}]`},
	} {
		if got, err := ToJSON(data, tc.cols, JSONOptions{}); err != nil || got != tc.want {
			t.Errorf("%v: want %s, got %s (err: %v)", tc.cols, tc.want, got, err)
		}
	}
	// an alias containing dots nests
	got, err := ToJSON(data, []string{"A.B"}, JSONOptions{Aliases: map[string]string{"A.B": "x.y.z"}})
	if want := `[{"x":{"y":{"z":1}}}]`; err != nil || got != want {
		t.Errorf("alias: want %s, got %s (err: %v)", want, got, err)
	}
}

// non-struct data must not panic the caller
func TestNonStructData(t *testing.T) {
	cols := []string{"A"}
	if got := ToTable([]int{1}, cols, TableOptions{}); got != "" {
		t.Errorf("table: want empty, got %q", got)
	}
	if got := ToCSV([]any{nil}, cols, CSVOptions{}); got != "A" {
		t.Errorf("csv: want header only, got %q", got)
	}
	for _, f := range []func() (string, error){
		func() (string, error) { return ToJSON([]int{1}, cols, JSONOptions{}) },
		func() (string, error) { return ToJSON([]any{nil}, cols, JSONOptions{}) },
	} {
		if got, err := f(); err == nil || got != "[]" || (!errors.Is(err, ErrNotAStruct) && !errors.Is(err, ErrStructIsNil)) {
			t.Errorf("json: want [] and an error, got %q (err: %v)", got, err)
		}
	}
}

// tables render cells exactly as CSV does (no pointer addresses, RFC3339 times, JSON lists)
func TestTableCellsMatchCSV(t *testing.T) {
	one := 1
	type s struct {
		P []*int
		T time.Time
		L []string
	}
	data := []s{{P: []*int{&one}, T: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), L: []string{"a b"}}}
	got := ToTable(data, []string{"P", "T", "L"}, TableOptions{})
	for _, want := range []string{"[1]", "2026-01-02T03:04:05Z", `["a b"]`} {
		if !strings.Contains(got, want) {
			t.Errorf("table is missing %q:\n%s", want, got)
		}
	}
}

// struct cells: JSON, unless the struct names its own text or would encode as an empty {}
func TestStructCells(t *testing.T) {
	type hidden struct{ a, b int }
	type row struct {
		Plain  struct{ A, B int }
		Hidden hidden
		Opaque opaqueWrapper
	}
	got := ToCSV([]row{{Hidden: hidden{1, 2}, Opaque: opaqueWrapper{}}}, []string{"Plain", "Hidden", "Opaque"}, CSVOptions{})
	recs, err := csv.NewReader(strings.NewReader(got)).ReadAll()
	if err != nil || len(recs) != 2 {
		t.Fatalf("bad CSV %q: %v", got, err)
	}
	want := []string{`{"A":0,"B":0}`, "{1 2}", opaqueWrapper{}.String()}
	if !reflect.DeepEqual(recs[1], want) {
		t.Errorf("want %q, got %q", want, recs[1])
	}
}
