/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import (
	"encoding/json/v2"
	"fmt"
	"time"
)

// RangeTimeframe is a timeframe with a start and an end, each a datemath string
// like NOW-1h or an absolute time. Timezone is the IANA zone to show the range in.
// It does not change which instants Start and End mean. Nil means each viewer's own
// zone is used, and it is written as null.
type RangeTimeframe struct {
	Kind     TimeframeKind
	Start    string
	End      string
	Timezone *string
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
	Timezone *string
}

// MarshalJSON writes a range with all four fields, Timezone as null when nil, and a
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

// Range returns tf as a RangeTimeframe, and false if tf is not a range.
func (tf Timeframe) Range() (RangeTimeframe, bool) {
	return RangeTimeframe(tf), tf.Kind == TimeframeKindRange
}

// ResolveTimeRangeRequest is the body of a request to resolve a timeframe.
type ResolveTimeRangeRequest struct {
	Timeframe *RangeTimeframe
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
