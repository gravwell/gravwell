/*************************************************************************
 * Copyright 2021 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package kits

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"

	"encoding/hex"
	"github.com/gravwell/gravwell/v4/client/types"
)

var (
	ErrNotActive      = errors.New("Not active")
	ErrInvalidImageID = errors.New("Invalid image ID, must be an existing file GUID")
	ErrEmptyID        = errors.New("Empty bundle ID")
)

// Builder is used to construct a kit. A typical workflow is:
//
// • Instantiate Builder using NewBuilder or NewBuilderFile
//
// • Add kit items by calling Add method on Builder
//
// • Use SetCover, SetBanner, SetIcon methods if desired
//
// • Call WriteManifest method and Close method
type Builder struct {
	tw       *tar.Writer
	fout     io.WriteCloser
	manifest Manifest
}

// BuilderConfig sets basic options for a kit.
type BuilderConfig struct {
	Version      int
	Name         string
	Description  string // A short description of the kit
	Readme       string // A more detailed description of the kit
	ID           string
	MinVersion   types.CanonicalVersion
	MaxVersion   types.CanonicalVersion
	Dependencies []types.KitDependency
	ConfigMacros []types.KitConfigMacro
}

// NewBuilder creates a new Builder object. It takes a kit configuration (BuilderConfig)
// and a WriteCloser as arguments. The completed kit will be written to the WriteCloser.
func NewBuilder(cfg BuilderConfig, fout io.WriteCloser) (pb *Builder, err error) {
	if err = cfg.Validate(); err != nil {
		return
	}
	mf := Manifest{
		ID:           cfg.ID,
		Name:         cfg.Name,
		Desc:         cfg.Description,
		Readme:       cfg.Readme,
		Version:      cfg.Version,
		MinVersion:   cfg.MinVersion,
		MaxVersion:   cfg.MaxVersion,
		Dependencies: cfg.Dependencies,
		ConfigMacros: cfg.ConfigMacros,
	}
	return &Builder{
		fout:     fout,
		tw:       tar.NewWriter(fout),
		manifest: mf,
	}, nil
}

// NewBuilderFile instantiates a new Builder object. It takes a kit configuration and
// a file path where the resulting kit should be saved.
func NewBuilderFile(cfg BuilderConfig, output string) (pb *Builder, err error) {
	if err = cfg.Validate(); err != nil {
		return
	}
	var fout *os.File
	if fout, err = os.Create(output); err != nil {
		return
	}
	if pb, err = NewBuilder(cfg, fout); err != nil {
		fout.Close()
		pb = nil
	}
	return
}

// Manifest returns the manifest for the kit.
func (pb *Builder) Manifest() Manifest {
	return pb.manifest
}

// Name returns the name set for the kit.
func (pb *Builder) Name() string {
	return pb.manifest.Name
}

// Description returns kit's description.
func (pb *Builder) Description() string {
	return pb.manifest.Desc
}

// ID returns the kit ID.
func (pb *Builder) ID() string {
	return pb.manifest.ID
}

// Abort bails and closes the output stream. It does not properly shut down the kit
// archive writer; the resulting kit will likely not be valid.
func (pb *Builder) Abort() error {
	if pb.fout == nil {
		return ErrNotActive
	}
	return pb.fout.Close()
}

// Close attempts to properly terminate the kit archive writer and close the Builder.
func (pb *Builder) Close() (err error) {
	if pb.fout == nil {
		err = ErrNotActive
		return
	}
	if err = pb.tw.Close(); err == nil {
		err = pb.fout.Close()
	}
	return
}

// WriteManifest writes the current state of the kit manifest to the archive. It
// should be the last thing called before completing the kit, after all items
// have been added. The "sig" parameter is an optional manifest signature which will be
// added to the kit if it is not nil. Call Manifest() to get the manifest, generate
// the signature based on that manifest, then call WriteManifest with that signature.
func (pb *Builder) WriteManifest(sig []byte) (err error) {
	//encode the manifest as JSON with tab indention
	var bts []byte
	hdr := tar.Header{
		Typeflag: tar.TypeReg,
		Mode:     0660,
	}

	if bts, err = pb.manifest.Marshal(); err != nil {
		return
	}
	if len(sig) > 0 {
		hdr.Name = ManifestSigName
		hdr.Size = int64(len(sig))
		if err = pb.tw.WriteHeader(&hdr); err != nil {
			return
		}
		if err = writeAll(pb.tw, sig); err != nil {
			return
		}
	}
	hdr.Name = ManifestName
	hdr.Size = int64(len(bts))
	if err = pb.tw.WriteHeader(&hdr); err != nil {
		return
	}
	err = writeAll(pb.tw, bts)
	return
}

// Add includes an item in the kit. It sets the item's Hash and, with
// FillItemDetails, the fields that describe its contents.
func (pb *Builder) Add(item types.KitItem, v []byte) error {
	if err := item.Validate(); err != nil {
		return err
	} else if len(v) == 0 {
		return ErrEmptyContent
	}
	item.Hash = GetHash(v)
	if err := FillItemDetails(&item, bytes.NewReader(v)); err != nil {
		return err
	}

	// Make sure this is not duplicated -- it's the ID we're concerned about
	for i := range pb.manifest.Items {
		if pb.manifest.Items[i].ID == item.ID {
			// silently return if so
			return nil
		}
	}

	hdr := tar.Header{
		Typeflag: tar.TypeReg,
		Name:     item.Filename(),
		Size:     int64(len(v)),
		Mode:     0660,
	}
	if err := pb.tw.WriteHeader(&hdr); err != nil {
		return err
	}
	if err := writeAll(pb.tw, v); err != nil {
		return err
	}
	if err := pb.manifest.Add(item); err != nil {
		return err
	}
	return nil
}

// AddFile includes an item in the kit, reading from an open file descriptor
// rather than from a slice of bytes. Like Add, it sets the item's Hash and
// the fields that describe its contents.
func (pb *Builder) AddFile(item types.KitItem, f *os.File) error {
	var sz int64
	var n int64
	var err error
	if err = item.Validate(); err != nil {
		return err
	}

	if fi, err := f.Stat(); err != nil {
		return err
	} else if sz = fi.Size(); sz == 0 {
		return ErrEmptyContent
	}
	item.Hash, err = getReaderHash(f)
	if err != nil {
		return err
	}
	//grab current position
	if n, err = f.Seek(0, 1); err != nil {
		return err
	}
	//seek to start, read the item's details, and seek to start again
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	if err = FillItemDetails(&item, f); err != nil {
		return err
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}

	hdr := tar.Header{
		Typeflag: tar.TypeReg,
		Name:     item.Filename(),
		Size:     sz,
		Mode:     0660,
	}
	if err := pb.tw.WriteHeader(&hdr); err != nil {
		return err
	}
	if _, err := io.Copy(pb.tw, f); err != nil {
		return err
	}
	//reset position
	if _, err = f.Seek(n, 0); err != nil {
		return err
	}
	if err := pb.manifest.Add(item); err != nil {
		return err
	}
	return nil
}

// AddReader includes an item in the kit, reading from an io.Reader instead
// of a slice of bytes.
func (pb *Builder) AddReader(item types.KitItem, r io.Reader) error {
	bb := bytes.NewBuffer(nil)
	if n, err := io.Copy(bb, r); err != nil {
		return err
	} else if n == 0 {
		return ErrEmptyContent
	}
	return pb.Add(item, bb.Bytes())
}

// SetIcon sets the icon image for the kit. The parameter must be the name
// of an existing item already in the kit with ItemType == File.
func (pb *Builder) SetIcon(id string) error {
	if id == `` {
		return ErrInvalidImageID
	}
	return pb.manifest.SetIcon(id)
}

// SetCover sets the cover image for the kit. The parameter must be the name
// of an existing item already in the kit with ItemType == File.
func (pb *Builder) SetCover(id string) error {
	if id == `` {
		return ErrInvalidImageID
	}
	return pb.manifest.SetCover(id)
}

// SetBanner sets the banner image for the kit. The parameter must be the name
// of an existing item already in the kit with ItemType == File.
func (pb *Builder) SetBanner(id string) error {
	if id == `` {
		return ErrInvalidImageID
	}
	return pb.manifest.SetBanner(id)
}

func getTempFile() (f *os.File, err error) {
	f, err = os.CreateTemp(os.TempDir(), `gravpack`)
	return
}

func GetHash(v []byte) string {
	hsh := sha256.Sum256(v)
	return hex.EncodeToString(hsh[0:sha256.Size])
}

func getReaderHash(rdr io.ReadSeeker) (hsh string, err error) {
	var n int64
	//grab current position
	if n, err = rdr.Seek(0, 1); err != nil {
		return
	}
	//seek to start
	if _, err = rdr.Seek(0, 0); err != nil {
		return
	}
	//generate hash
	h := sha256.New()
	if _, err = io.Copy(h, rdr); err != nil {
		return
	}
	//reset position
	if _, err = rdr.Seek(n, 0); err != nil {
		return
	}
	if bts := h.Sum(nil); len(bts) != sha256.Size {
		err = ErrInvalidHash
	} else {
		hsh = hex.EncodeToString(bts[0:sha256.Size])
	}
	return
}

// Validate ensures that the BuilderConfig is acceptable.
func (c *BuilderConfig) Validate() error {
	if c.Version == 0 {
		c.Version = Version
	}
	if c.Name == `` {
		return ErrEmptyName
	} else if c.ID == `` {
		return ErrEmptyID
	}
	return nil
}
