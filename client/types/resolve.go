/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"
)

// RangeTimeframe is a timeframe with a start and an end, each a datemath string
// like NOW-1h or an absolute time. Timezone is the IANA zone to show the range in.
// It does not change which instants Start and End mean. Null means each viewer's own
// zone is used.
type RangeTimeframe struct {
	Kind     TimeframeKind
	Start    string
	End      string
	Timezone Nullable[string]
}

// TimeframeKind is the discriminator for a timeframe. A RangeTimeframe's Kind is
// always TimeframeKindRange.
type TimeframeKind string

const (
	TimeframeKindRange   TimeframeKind = "range"
	TimeframeKindPreview TimeframeKind = "preview"
)

// Timeframe is a range or a preview, chosen by Kind. It is a flattened
// representation of the API's discriminated union: a range uses Start, End and
// Timezone like RangeTimeframe, and a preview uses only Kind.
type Timeframe struct {
	Kind     TimeframeKind
	Start    string
	End      string
	Timezone Nullable[string]
}

// MarshalJSON writes a range with all four fields, and a
// preview or an empty Kind as only Kind. An unknown Kind is an error.
func (tf Timeframe) MarshalJSON() ([]byte, error) {
	switch tf.Kind {
	case TimeframeKindRange:
		return json.Marshal(RangeTimeframe(tf))
	case TimeframeKindPreview, "":
		return json.Marshal(struct{ Kind TimeframeKind }{tf.Kind})
	default:
		return nil, fmt.Errorf("unknown timeframe kind %q", tf.Kind)
	}
}

// ErrTimezoneRequired is returned when a range has no Timezone member. Timezone is
// required on a range, so a client sends null for no zone.
var ErrTimezoneRequired = errors.New("Timezone: is required, send null for no zone")

// UnmarshalJSONFrom rejects a range with no Timezone member, which a Nullable alone
// cannot tell apart from a null one.
func (tf *Timeframe) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var v struct {
		Kind     TimeframeKind
		Start    string
		End      string
		Timezone jsontext.Value
	}
	if err := json.UnmarshalDecode(dec, &v); err != nil {
		return err
	}

	if v.Kind == TimeframeKindRange && v.Timezone == nil {
		return ErrTimezoneRequired
	}

	var zone Nullable[string]
	if v.Timezone != nil {
		if err := json.Unmarshal(v.Timezone, &zone, dec.Options()); err != nil {
			return fmt.Errorf("Timezone: %w", err)
		}
	}

	*tf = Timeframe{Kind: v.Kind, Start: v.Start, End: v.End, Timezone: zone}

	return nil
}

// Range returns tf as a RangeTimeframe, and false if tf is not a range.
func (tf Timeframe) Range() (RangeTimeframe, bool) {
	return RangeTimeframe(tf), tf.Kind == TimeframeKindRange
}

// ResolveTimeRangeRequest is the body of a request to resolve a timeframe.
type ResolveTimeRangeRequest struct {
	Timeframe RangeTimeframe
}

// ResolveTimeRangeStatus is the discriminator for ResolveTimeRangeResponse.
type ResolveTimeRangeStatus string

const (
	ResolveTimeRangeStatusResolved ResolveTimeRangeStatus = "resolved"
	ResolveTimeRangeStatusFailed   ResolveTimeRangeStatus = "failed"
)

// ResolveTimeRangeResponse is the result of resolving a timeframe. It is a flattened
// representation of the API's discriminated union: Start and End are set, in UTC, when
// Status is "resolved", and Error is set when Status is "failed".
type ResolveTimeRangeResponse struct {
	Status ResolveTimeRangeStatus
	Start  *time.Time `json:",omitempty"`
	End    *time.Time `json:",omitempty"`
	Error  string     `json:",omitempty"`
}
