/*************************************************************************
 * Copyright 2021 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/gravwell/gravwell/v4/client/types/kits"
)

func readManifest() (kits.Manifest, error) {
	// Get the manifest file
	var mf kits.Manifest
	mb, err := os.ReadFile("MANIFEST")
	if err != nil {
		return mf, fmt.Errorf("Couldn't read MANIFEST: %v", err)
	}
	if err := json.Unmarshal(mb, &mf); err != nil {
		return mf, fmt.Errorf("Couldn't parse MANIFEST: %v", err)
	}
	return mf, nil
}

// writeManifest writes mf to the MANIFEST file in the working directory. It
// leaves out the item details (see kits.ClearItemDetails): pack sets them again
// from the item files, and they would go stale in the working copy as the item
// files are edited.
func writeManifest(mf kits.Manifest) error {
	// mf.Items may share its array with the caller, such as a kit reader.
	mf.Items = slices.Clone(mf.Items)
	for i := range mf.Items {
		kits.ClearItemDetails(&mf.Items[i])
	}
	// And write the MANIFEST back out onto disk
	mb, err := json.MarshalIndent(mf, "", "	")
	if err != nil {
		return fmt.Errorf("Failed to re-marshal MANIFEST: %v", err)
	}
	if err := os.WriteFile("MANIFEST", mb, 0644); err != nil {
		return fmt.Errorf("Failed to write-out MANIFEST file: %v", err)
	}
	return nil
}
