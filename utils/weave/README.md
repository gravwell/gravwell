# Weave

Weave turns slices of arbitrary structs, of arbitrary depth, into CSV, JSON, or a table.
It supports field selection, aliases, named/unnamed structs, and embeds.

# Usage

Pass a slice of the *same struct* (or pointers to it) to an output function (`ToCSV`, `ToJSON`, `ToTable`) along with the dot-qualified names (see below) of the columns you want.

```go
type Owner struct {
	Name string
	GID  int
}

type Kit struct {
	ID     int
	Owner  *Owner
	Labels []string
}

kits := []Kit{{ID: 1, Owner: &Owner{Name: "ada"}, Labels: []string{"a b", "c"}}, {ID: 2}}

fmt.Println(weave.ToCSV(kits, []string{"ID", "Owner.Name", "Labels"}, weave.CSVOptions{}))
// ID,Owner.Name,Labels
// 1,ada,"[""a b"",""c""]"
// 2,,[]
```

The [examples](example_test.go) are runnable and checked by `go test`; the [test suite](weave_test.go) has many more.

## Dot Qualification

Column names are dot qualified and follow Go's rules for struct nesting and promotion.
Call `StructFields()` on your struct to see the qualified name of every field at every depth.

```go
type deep struct {
	F float64
}

type shallow struct {
	D deep
	z string
}

type embed struct {
	X string
}

type A struct {
	a int
	C int
	i shallow
	embed
}
```

`StructFields(A{}, false)` lists `A`'s columns as "a", "C", "i.D.F", "i.z", and "embed.X".
As in Go, an embedded struct's fields are also promoted, so "X" selects the same field as "embed.X".

Unexported fields can be selected too (`StructFields(<my_type>, false)` lists them), but encoding/json cannot see them, so ToJSON writes them by kind and ignores their `MarshalJSON`/`MarshalText`.

`time.Time` and types implementing `OpaqueValue` are single columns, rather than structs to recur into.

# Guarantees

Weave follow's the gravwell client library's versioning.

As of v4, the following are guaranteed and changing them is considered breaking:

## All outputs

- Columns are output in the order given. Unknown columns are empty cells (CSV, table) or omitted (JSON).
- A nil pointer anywhere on a column's path (including a nil element of the input slice) is `null` in JSON and an empty cell in CSV and tables.
- Non-struct data returns the empty output (header only for CSV, `""` for tables, `[]` and an error for JSON).
- Values are encoded with json/v2 using `DefaultEncodeOptions` (`jsoncompat.Opts`: durations as int64 nanoseconds, invalid UTF-8 tolerated, HTML-safe escaping; plus sorted map keys). `CSVOptions.EncodingOptions` and `JSONOptions.EncodingOptions` are applied on top.

## ToJSON

- Output is one JSON array of objects, with keys sorted alphabetically.
- Columns (or their aliases) nest by their dots: `a.b` and `a.c` share the object `"a"`. If a column and its parent are both given, the later one wins.
- Values keep their JSON types: `MarshalJSON` and `MarshalText` are honoured (`time.Time` is RFC3339, UUIDs and IPs are strings, `json.RawMessage` is embedded as-is), and bools, numbers, maps, and structs are not stringified. Nil slices and maps are `[]` and `{}`.
- Values JSON cannot represent are still written: complex numbers as `{"Real":r,"Imaginary":i}` and NaN/Inf as strings.

## ToCSV and ToTable

Both render cells the same way:

- `OpaqueValue` wrappers are printed as the value they return, by these same, following rules; nil is an empty cell.
- Values implementing `encoding.TextMarshaler` are printed via `MarshalText` (ex: `time.Time` is RFC3339).
- Structs with a `String()` method are printed with it.
- Slices, arrays, maps, and other structs are JSON-encoded so cells are unambiguous (`["a b","c"]`, not `[a b c]`; `{"D":1}`, not `{1}`). A struct whose fields are all unexported (and has no `String()`) falls back to `%v`.
- Everything else is `%v`.

ToCSV also guarantees:

- Fields are quoted (with interior quotes doubled) only when they contain a comma, quote, or line break, or begin with whitespace, as `encoding/csv` does. A row that is a single empty cell is written `""` so readers do not skip it as a blank line.
- Rows are separated by `\n`, with no trailing newline.

# Limitations

- Column names (and qualifications) are case sensitive.
- Only the first element's type is used to resolve columns; every element must be the same type.