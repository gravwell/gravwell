/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package kits

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"

	"github.com/gravwell/gravwell/v4/client/types"
)

// ErrItemDetailsMismatch is returned by CheckItemDetails when a manifest
// describes an item's contents differently than the item itself does.
var ErrItemDetailsMismatch = errors.New("kit item does not match its manifest entry")

// FillItemDetails reads the packed item from rdr and sets the fields of itm
// that describe its contents (Module, Size, ContentType, Expansion, Schedule,
// Duration and Search). The Builder calls it for every item it adds, so the
// manifest lets a staged kit be previewed without reading its items.
//
// Fields that do not apply to the item's type are reset to their zero value,
// and a nil Tags is set to an empty slice. Item types with no such fields are
// not read.
func FillItemDetails(itm *types.KitItem, rdr io.Reader) error {
	var p any
	switch itm.Type {
	case types.KitAssetAX:
		p = &PackedAX{}
	case types.KitAssetFile:
		p = &PackedFile{}
	case types.KitAssetResource:
		p = &PackedResource{}
	case types.KitAssetMacro:
		p = &PackedMacro{}
	case types.KitAssetScheduledSearch:
		p = &PackedScheduledSearch{}
	case types.KitAssetScheduledScript:
		p = &PackedScheduledScript{}
	case types.KitAssetFlow:
		p = &PackedFlow{}
	}
	if p != nil {
		if err := json.NewDecoder(rdr).Decode(p); err != nil {
			return fmt.Errorf("failed to decode kit item %s (%s): %w", itm.ID, itm.Type, err)
		}
	}
	setItemDetails(itm, p)
	return nil
}

// CheckItemDetails returns ErrItemDetailsMismatch if the detail fields of itm,
// as a manifest carries them, do not describe packed, the decoded item. A
// webserver checks each item when it installs a kit, because those fields are
// what a staged kit shows and the signature check does not cover them for an
// unsigned kit. packed must be a pointer to the Packed type for itm.Type; it is
// ignored for item types with no detail fields.
func CheckItemDetails(itm types.KitItem, packed any) error {
	want := itm
	setItemDetails(&want, packed)
	if itm.Module != want.Module || itm.Size != want.Size || itm.ContentType != want.ContentType ||
		itm.Expansion != want.Expansion || itm.Schedule != want.Schedule || itm.Duration != want.Duration ||
		!reflect.DeepEqual(itm.Search, want.Search) {
		return fmt.Errorf("%w: %s %s (%s)", ErrItemDetailsMismatch, itm.Type, itm.Name, itm.ID)
	}
	return nil
}

// ClearItemDetails resets the fields of itm that describe its contents to
// their zero value. A tool that keeps a kit's manifest in a working directory
// can call it, because the Builder sets those fields again from the items.
func ClearItemDetails(itm *types.KitItem) {
	itm.Module, itm.Size, itm.ContentType, itm.Expansion = ``, 0, ``, ``
	itm.Schedule, itm.Duration, itm.Search = ``, 0, nil
}

// setItemDetails sets the detail fields of itm from packed, a pointer to a
// decoded Packed type, and clears the rest. packed is nil for item types with
// no detail fields.
func setItemDetails(itm *types.KitItem, packed any) {
	ClearItemDetails(itm)
	if itm.Tags == nil {
		itm.Tags = []string{}
	}
	switch p := packed.(type) {
	case *PackedAX:
		itm.Module = p.Module
	case *PackedFile:
		itm.Size = uint64(len(p.Data))
		// A packed file carries no content type. This is the guess the
		// webserver makes when a file is uploaded or installed from a kit.
		itm.ContentType = http.DetectContentType(p.Data)
	case *PackedResource:
		itm.Size = uint64(len(p.Data))
		itm.ContentType = p.ContentType
	case *PackedMacro:
		itm.Expansion = p.Expansion
	case *PackedScheduledSearch:
		itm.Schedule = p.Schedule
		itm.Duration = p.Duration
		search := p.Search
		itm.Search = &search
	case *PackedScheduledScript:
		itm.Schedule = p.Schedule
	case *PackedFlow:
		itm.Schedule = p.Schedule
	}
}
