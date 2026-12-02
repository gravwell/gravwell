/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import "time"

// RangeTimeframe is a timeframe with a start and an end, each a datemath string
// like NOW-1h or an absolute time. Timezone is the IANA zone to show the range in.
// It does not change which instants Start and End mean. Nil means each viewer's own
// zone is used, and it is written as null.
type RangeTimeframe struct {
	Kind     string
	Start    string
	End      string
	Timezone *string
}

// RangeTimeframeKind is the Kind of a RangeTimeframe.
const RangeTimeframeKind = "range"

// ResolveTimeRangeRequest is the body of a request to resolve a timeframe.
type ResolveTimeRangeRequest struct {
	Timeframe *RangeTimeframe
}

// Status values for ResolveTimeRangeResponse.
const (
	ResolveStatusResolved = "resolved"
	ResolveStatusFailed   = "failed"
)

// ResolveTimeRangeResponse is the result of resolving a timeframe. A resolved
// result has Start and End, in UTC. A failed result has Error.
type ResolveTimeRangeResponse struct {
	Status string
	Start  *time.Time `json:",omitempty"`
	End    *time.Time `json:",omitempty"`
	Error  string     `json:",omitempty"`
}
