/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/ingest/entry"
)

// ingestServer records the entries sent to the two entry ingest APIs.
type ingestServer struct {
	requests int
	entries  []types.StringTagEntry
}

func (s *ingestServer) mux(t *testing.T) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+INGEST_LINES_URL, func(w http.ResponseWriter, r *http.Request) {
		s.requests++
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Errorf("bad ingest request: %v", err)
			return
		}
		defer f.Close()
		dec := json.NewDecoder(f)
		for {
			var ent types.StringTagEntry
			if err := dec.Decode(&ent); err == io.EOF {
				return
			} else if err != nil {
				t.Errorf("bad entry: %v", err)
				return
			}
			s.entries = append(s.entries, ent)
		}
	})
	mux.HandleFunc("PUT "+INGEST_INTERNAL_URL, func(w http.ResponseWriter, r *http.Request) {
		s.requests++
		if err := json.NewDecoder(r.Body).Decode(&s.entries); err != nil {
			t.Errorf("bad ingest request: %v", err)
		}
	})
	return mux
}

// ingestCalls are the client calls that send enumerated values.
var ingestCalls = map[string]func(*Client, []types.StringTagEntry) error{
	"IngestEntries":  (*Client).IngestEntries,
	"IngestInternal": (*Client).IngestInternal,
}

func testIngestEntries(evs ...[]types.EnumeratedPair) (ents []types.StringTagEntry) {
	for _, ev := range evs {
		ents = append(ents, types.StringTagEntry{
			TS:         time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC),
			Tag:        "default",
			SRC:        net.ParseIP("192.168.1.1"),
			Data:       []byte("data"),
			Enumerated: ev,
		})
	}
	return
}

// rawValues returns the part of the enumerated values that the server uses.
func rawValues(ent types.StringTagEntry) (raw []string) {
	for _, ep := range ent.Enumerated {
		raw = append(raw, fmt.Sprintf("%s type %d: %s", ep.Name, ep.RawValue.Type, ep.RawValue.Data))
	}
	return
}

func TestIngestEnumeratedValues(t *testing.T) {
	strType := uint16(entry.EnumeratedValue{Value: entry.StringEnumData("")}.TypeID())
	intData := entry.EnumeratedValue{Value: entry.Int64EnumData(7)}
	typedInt := types.RawEnumeratedValue{Type: uint16(intData.TypeID()), Data: intData.ValueBuff()}
	maxValue := strings.Repeat("x", entry.MaxEvDataLength)

	build := func() []types.StringTagEntry {
		return testIngestEntries(
			[]types.EnumeratedPair{
				{Name: "string", Value: "bar"},
				{Name: "typed", Value: "7", RawValue: typedInt},
				{Name: "empty"},
			},
			nil,
			[]types.EnumeratedPair{{Name: "max", Value: maxValue}},
		)
	}
	want := testIngestEntries(
		[]types.EnumeratedPair{
			{Name: "string", Value: "bar", RawValue: types.RawEnumeratedValue{Type: strType, Data: []byte("bar")}},
			{Name: "typed", Value: "7", RawValue: typedInt},
			{Name: "empty", RawValue: types.RawEnumeratedValue{Type: strType, Data: []byte{}}},
		},
		nil,
		[]types.EnumeratedPair{{Name: "max", Value: maxValue, RawValue: types.RawEnumeratedValue{Type: strType, Data: []byte(maxValue)}}},
	)

	for name, call := range ingestCalls {
		t.Run(name, func(t *testing.T) {
			var srv ingestServer
			c := newTestClient(t, srv.mux(t))
			ents := build()
			if err := call(c, ents); err != nil {
				t.Fatal(err)
			}
			if len(srv.entries) != len(want) {
				t.Fatalf("server got %d entries, want %d", len(srv.entries), len(want))
			}
			for i := range want {
				if !srv.entries[i].Equal(want[i]) {
					t.Errorf("entry %d: server got %.200s, want %.200s", i, fmt.Sprint(rawValues(srv.entries[i])), fmt.Sprint(rawValues(want[i])))
				}
			}
			if !reflect.DeepEqual(ents, build()) {
				t.Error("the caller's entries were modified")
			}
		})
	}
}

func TestIngestBadEnumeratedValues(t *testing.T) {
	bad := map[string]types.EnumeratedPair{
		"value too large": {Name: "foo", Value: strings.Repeat("x", entry.MaxEvDataLength+1)},
		"name too large":  {Name: strings.Repeat("x", entry.MaxEvNameLength+1), Value: "bar"},
		"empty name":      {Value: "bar"},
		"data, no type":   {Name: "foo", RawValue: types.RawEnumeratedValue{Data: []byte("bar")}},
	}
	for name, call := range ingestCalls {
		for badName, ep := range bad {
			t.Run(name+" "+badName, func(t *testing.T) {
				var srv ingestServer
				c := newTestClient(t, srv.mux(t))
				ents := testIngestEntries([]types.EnumeratedPair{{Name: "ok", Value: "ok"}}, []types.EnumeratedPair{ep})
				if err := call(c, ents); err == nil {
					t.Error("no error")
				}
				if srv.requests != 0 {
					t.Errorf("%d requests were sent, want none", srv.requests)
				}
			})
		}
	}
}
