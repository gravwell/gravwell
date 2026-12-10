/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types_test

import (
	"encoding/csv"
	"strings"
	"testing"
	"time"

	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/utils/weave"
	"github.com/stretchr/testify/require"
)

// pins how the wrapper types print through weave (which gwcli uses for CSV and tables):
// each is one column, printed as the value it wraps.
// Weave should NOT recurse into these types.
func TestWrappersInWeave(t *testing.T) {
	type row struct {
		Null       types.Nullable[int]
		Time       types.Nullable[time.Time]
		Slice      types.Nullable[[]string]
		Ptr        *types.Nullable[int]
		Unset      types.Optional[int]
		Zero       types.Optional[int]
		PatchOmit  types.NullablePatchIn[int]
		PatchNull  types.NullablePatchIn[int]
		PatchValue types.NullablePatchIn[string]
	}
	cols := []string{"Null", "Time", "Slice", "Ptr", "Unset", "Zero",
		"PatchOmit", "PatchNull", "PatchValue"}
	gotCols, err := weave.StructFields(row{}, true)
	require.NoError(t, err)
	require.Equal(t, cols, gotCols)

	r := row{
		Time:       types.NewNullable(time.Date(2026, 9, 17, 1, 2, 3, 0, time.UTC)),
		Slice:      types.NewNullable([]string{"a b", "c"}),
		Ptr:        new(types.NewNullable(5)),
		Zero:       types.NewOptional(0),
		PatchValue: types.NewNullablePatchIn("x"),
	}
	r.PatchNull.Null()

	out := weave.ToCSV([]row{r}, cols, weave.CSVOptions{})
	recs, err := csv.NewReader(strings.NewReader(out)).ReadAll()
	require.NoError(t, err)
	require.Equal(t, [][]string{cols, {
		"null", "2026-09-17T01:02:03Z", `["a b","c"]`, "5", "", "0",
		"", "null", "x",
	}}, recs)
}
