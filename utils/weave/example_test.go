/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package weave_test

import (
	"fmt"
	"time"

	"github.com/gravwell/gravwell/v4/utils/weave"
)

type Owner struct {
	Name string
	GID  int
}

type Kit struct {
	ID      int
	Owner   *Owner
	Labels  []string
	Updated time.Time
}

var kits = []Kit{
	{ID: 1, Owner: &Owner{Name: "ada", GID: 7}, Labels: []string{"a b", "c"},
		Updated: time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)},
	{ID: 2}, // no owner: every Owner.* column is null (JSON) or empty (CSV)
}

func ExampleStructFields() {
	cols, _ := weave.StructFields(Kit{}, true)
	fmt.Println(cols)
	// Output: [ID Owner.Name Owner.GID Labels Updated]
}

func ExampleToCSV() {
	fmt.Println(weave.ToCSV(kits, []string{"ID", "Owner.Name", "Labels", "Updated"},
		weave.CSVOptions{Aliases: map[string]string{"Owner.Name": "owner"}}))
	// Output:
	// ID,owner,Labels,Updated
	// 1,ada,"[""a b"",""c""]",2026-12-07T09:30:00Z
	// 2,,[],0001-01-01T00:00:00Z
}

func ExampleToJSON() {
	out, _ := weave.ToJSON(kits, []string{"ID", "Owner.Name", "Owner.GID", "Labels"}, weave.JSONOptions{})
	fmt.Println(out)
	// Output: [{"ID":1,"Labels":["a b","c"],"Owner":{"GID":7,"Name":"ada"}},{"ID":2,"Labels":[],"Owner":{"GID":null,"Name":null}}]
}
