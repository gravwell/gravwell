/*************************************************************************
 * Copyright 2024 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

// SavedQuery is a stored Gravwell query. This replaces SearchLibrary in the old types.
type SavedQuery struct {
	CommonFields

	Query string
	// SuggestedTimeframe is the default timeframe for launching Query.
	SuggestedTimeframe Nullable[Timeframe]
}

// SavedQueryPatch is the type used to request an update to an existing SavedQuery.
type SavedQueryPatch struct {
	CommonFieldsPatch
	Query Optional[string] `json:",omitzero"`
	// SuggestedTimeframe replaces the suggested timeframe.
	SuggestedTimeframe NullablePatchIn[Timeframe] `json:",omitzero"`
}

// ToPatch converts sq into a SavedQueryPatch with every field set.
func (sq SavedQuery) ToPatch() SavedQueryPatch {
	patch := SavedQueryPatch{
		CommonFieldsPatch: sq.CommonFields.ToPatch(),
		Query:             NewOptional(sq.Query),
	}

	if sq.SuggestedTimeframe.IsNull() {
		patch.SuggestedTimeframe.Null()
	} else {
		patch.SuggestedTimeframe.Set(sq.SuggestedTimeframe.Value())
	}

	return patch
}

type SavedQueryListResponse = ListResponse[SavedQuery]
