/*************************************************************************
 * Copyright 2021 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"slices"

	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/ingest/entry"
)

// TestIngest returns whether or not this client is allowed to ingest data
// if ingest is allowed err will be nil
func (c *Client) TestIngest() (err error) {
	return c.methodStaticURL(http.MethodHead, INGEST_TEST_URL, nil)
}

// IngestEntries takes an array of entries and uploads them to the webserver, which
// will then distribute them out to its indexers.
//
// Enumerated values without a typed RawValue are sent as strings using Value.
// If one of those cannot be sent, such as when Value is too large, an error is returned and nothing is ingested.
func (c *Client) IngestEntries(entries []types.StringTagEntry) error {
	entries, err := fillRawValues(entries)
	if err != nil {
		return err
	}
	// IngestEntries now just wraps ingest, because that's a more advanced API
	// and doesn't have memory restrictions
	cb := func(wtr io.Writer) error {
		for _, e := range entries {
			if b, err := json.Marshal(e); err != nil {
				return err
			} else {
				wtr.Write(b)
			}
		}
		return nil
	}
	_, err = c.ingest(cb, "", "", "reimport", false, false)
	return err
}

// fillRawValues returns a copy of entries where every enumerated value has a typed RawValue,
// because the server drops the ones that do not. The provided entries are not modified.
func fillRawValues(entries []types.StringTagEntry) ([]types.StringTagEntry, error) {
	entries = slices.Clone(entries)
	for i := range entries {
		evs := slices.Clone(entries[i].Enumerated)
		for j := range evs {
			if evs[j].RawValue.Type != 0 {
				continue // already typed, leave it alone
			} else if evs[j].Value == "" && len(evs[j].RawValue.Data) > 0 {
				return nil, fmt.Errorf("entry %d enumerated value %q has raw data but no type", i, evs[j].Name)
			}
			ev, err := entry.NewEnumeratedValue(evs[j].Name, evs[j].Value)
			if err != nil {
				return nil, fmt.Errorf("entry %d has a bad enumerated value %q: %w", i, evs[j].Name, err)
			}
			evs[j].RawValue = types.RawEnumeratedValue{
				Type: uint16(ev.TypeID()),
				Data: ev.ValueBuff(),
			}
		}
		entries[i].Enumerated = evs
	}
	return entries, nil
}

// IngestInternal is used to perform ingest on internal logs for external components.
// Things like the searchagent and other drone controllers can use this to get their
// internal logs into the the gravwell tag without an ingest connection.
// This API requires admin status.
// Enumerated values are handled the same way as in IngestEntries.
func (c *Client) IngestInternal(entries []types.StringTagEntry) error {
	entries, err := fillRawValues(entries)
	if err != nil {
		return err
	}
	return c.putStaticURL(INGEST_INTERNAL_URL, entries)
}

// IngestFile uploads the contents of a file on disk and ingests them.
//
// The 'file' argument should point at a valid file on disk containing line-delimited log entries,
// a pcap packet capture, or JSON as downloaded from Gravwell search results.
//
// 'tag' is the tag to use, and 'src' should be a string containing a valid IP address.
//
// If 'ignoreTimestamp' is set, all entries will be tagged with the current time.
//
// If 'assumeLocalTimezone' is set, any timezone information in the data will be ignored and
// timestamps will be assumed to be in the Gravwell server's local timezone.
func (c *Client) IngestFile(file, tag, src string, ignoreTimestamp, assumeLocalTimezone bool) (resp types.IngestResponse, err error) {
	fin, err := os.Open(file)
	if err != nil {
		return
	}
	defer fin.Close()
	fi, err := fin.Stat()
	if err != nil {
		return
	}
	if fi.Size() <= 0 {
		err = errors.New("file is empty")
		return
	}
	resp, err = c.Ingest(fin, tag, src, ignoreTimestamp, assumeLocalTimezone)
	return
}

func (c *Client) Ingest(rdr io.Reader, tag, src string, ignoreTimestamp, assumeLocalTimezone bool) (resp types.IngestResponse, err error) {
	cb := func(mp io.Writer) error {
		if _, err := io.Copy(mp, rdr); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to copy data into multipart file: %v\n", err)
			return err
		}
		return nil
	}
	return c.ingest(cb, tag, src, "", ignoreTimestamp, assumeLocalTimezone)
}

type ingestCallback func(io.Writer) error

func (c *Client) ingest(cb ingestCallback, tag, src, tp string, ignoreTimestamp, assumeLocalTimezone bool) (resp types.IngestResponse, err error) {
	r, w := io.Pipe()

	wtr := multipart.NewWriter(w)

	errChan := make(chan error, 1)
	go func() {
		defer w.Close()
		// set the tag
		wtr.WriteField("tag", tag)
		wtr.WriteField("source", src)
		wtr.WriteField("type", tp)
		// set options if given
		if ignoreTimestamp {
			wtr.WriteField("noparsetimestamp", "true")
		}
		if assumeLocalTimezone {
			wtr.WriteField("assumelocaltimezone", "true")
		}
		// copy in the file
		mp, err := wtr.CreateFormFile(`file`, `line-delimited-file`)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to create multipart form file: %v\n", err)
			errChan <- err
			return
		}
		if err = cb(mp); err != nil {
			errChan <- err
			return
		}
		// now finalize
		if err := wtr.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to finalize multipart request: %v\n", err)
			errChan <- err
			return
		}
		errChan <- nil
	}()

	// and ship
	uri := fmt.Sprintf("%s://%s%s", c.httpScheme, c.server, INGEST_LINES_URL)
	var req *http.Request
	req, err = http.NewRequest(http.MethodPost, uri, r)
	if err != nil {
		return
	}
	req.Header.Set(`Content-Type`, wtr.FormDataContentType())
	okResps := []int{http.StatusOK, http.StatusMultiStatus}
	if err = c.staticRequest(req, &resp, okResps, nil); err != nil {
		if err != io.EOF {
			return
		}
		//if the error is EOF, it means that there was no response
		//which means total success!
	}
	// Wait to make sure the goroutine was ok too
	err = <-errChan
	return
}
