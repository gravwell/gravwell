package client

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/gravwell/gravwell/v4/client/queryparams"
	"github.com/gravwell/gravwell/v4/client/types"
	"github.com/gravwell/gravwell/v4/utils/jsoncompat"
)

// ExtractionSupportedEngines returns a list of valid engines for use in
// autoextraction definitions.
func (c *Client) ExtractionSupportedEngines() (v []string, err error) {
	return c.get[[]string](infoExtractorEnginesUrl())
}

// ListExtractions returns the list of autoextraction definitions available
// to the current user.
func (c *Client) ListExtractions(opts types.QueryOptions) (ret types.AXListResponse, err error) {
	return c.post[types.QueryOptions, types.AXListResponse](LIST_AUTO_EXTRACTORS_URL, &opts)
}

// ListAllExtractions returns the list of autoextraction definitions available
// to the current user, setting admin mode to true -- admin users will receive ALL definitions.
func (c *Client) ListAllExtractions(opts types.QueryOptions) (ret types.AXListResponse, err error) {
	opts.All = true // we'll reject this if the user isn't actually an admin
	return c.post[types.QueryOptions, types.AXListResponse](LIST_AUTO_EXTRACTORS_URL, &opts)
}

// GetExtraction returns a particular extraction by UUID
func (c *Client) GetExtraction(id string) (d types.AX, err error) {
	return c.get[types.AX](autoExtractorsIdUrl(id))
}

// ResolveExtraction returns the auto-extractor for the given tag (for the current user).
// The server answers with a 404 if no extraction applies.
func (c *Client) ResolveExtraction(tag string) (d types.AX, err error) {
	if tag == "" {
		return types.AX{}, errors.New("tag must not be empty")
	}
	return c.get[types.AX](resolveAutoExtractorUrl(), urlParam{queryparams.Tag, tag})
}

// DeleteExtraction deletes the specified autoextraction.
//
// Extractions are always purged.
func (c *Client) DeleteExtraction(id string) (err error) {
	return c.delete(autoExtractorsIdUrl(id))
}

type AXValidateResponse struct {
	TagExists bool // does this tag already exist?
	Error     string
}

// ValidateExtraction validates an autoextractor definition.
func (c *Client) ValidateExtraction(d types.AX) (tagExists bool, err error) {
	axvr, err := c.post[types.AX, AXValidateResponse](validateAutoExtractorUrl(), &d)
	if err != nil {
		return false, err
	} else if strings.TrimSpace(axvr.Error) != "" {
		// this should never actually happen as it should be caught by c.post, but just in case
		return false, errors.New(axvr.Error)
	}
	return axvr.TagExists, nil
}

// CreateExtraction installs an autoextractor definition, returning the newly-created autoextractor.
func (c *Client) CreateExtraction(d types.AX) (result types.AX, err error) {
	return c.post[types.AX, types.AX](autoExtractorsUrl(), &d)
}

// UpdateExtraction modifies an existing autoextractor and returns the complete, updated struct.
func (c *Client) UpdateExtraction(ID string, p types.AXPatch) (updated types.AX, err error) {
	if ID == "" {
		return types.AX{}, ErrEmptyID
	}
	return c.patch[types.AXPatch, types.AX](autoExtractorsIdUrl(ID), p)
}

// UploadExtractions uploads a TOML-formatted byteslice containing one or more autoextractor
// definitions, or a 6.0 asset file. Gravwell will parse these definitions and install or update
// autoextractors as appropriate, and returns the resulting autoextractors.
//
// If labels is non-empty, they are applied to every uploaded autoextractor.
func (c *Client) UploadExtractions(b []byte, labels []string) ([]types.AX, error) {
	var fields map[string]string
	if len(labels) > 0 {
		lbls, err := json.Marshal(labels, jsoncompat.Opts)
		if err != nil {
			return nil, err
		}

		fields = map[string]string{"labels": string(lbls)}
	}

	resp, err := c.uploadMultipartFile(uploadAutoExtractorsUrl(), uploadFormFile, "extraction", bytes.NewReader(b), fields)
	if err != nil {
		return nil, err
	}
	defer drainResponse(resp)

	if err := aliasResponseError(c, resp); err != nil {
		return nil, err
	}

	var axs []types.AX
	if err := json.UnmarshalRead(resp.Body, &axs, jsoncompat.Opts); err != nil {
		return nil, fmt.Errorf("failed to decode uploaded extractors: %w", err)
	}

	return axs, nil
}
