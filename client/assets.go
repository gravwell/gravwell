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
	"net/http"

	"github.com/gravwell/gravwell/v4/client/types"
)

// assetFileCollections maps each asset file type to its API collection name.
var assetFileCollections = map[types.AssetFileType]string{
	types.AssetFileTypeActionable:      "actionables",
	types.AssetFileTypeAgent:           "agents",
	types.AssetFileTypeAgentSkill:      "agent-skills",
	types.AssetFileTypeAlert:           "alerts",
	types.AssetFileTypeAutoExtractor:   "auto-extractors",
	types.AssetFileTypeDashboard:       "dashboards",
	types.AssetFileTypeFlow:            "flows",
	types.AssetFileTypeMacro:           "macros",
	types.AssetFileTypePlaybook:        "playbooks",
	types.AssetFileTypeSavedQuery:      "saved-queries",
	types.AssetFileTypeScheduledScript: "scheduled-scripts",
	types.AssetFileTypeScheduledSearch: "scheduled-searches",
	types.AssetFileTypeTemplate:        "templates",
	types.AssetFileTypeToken:           "tokens",
}

// DownloadAsset returns the asset file for the asset of type t with the given ID.
func (c *Client) DownloadAsset(t types.AssetFileType, id string) ([]byte, error) {
	url, err := assetIdDownloadUrl(t, id)
	if err != nil {
		return nil, err
	}

	if c.state != STATE_AUTHED {
		return nil, ErrNoLogin
	}

	resp, err := c.DownloadRequest(url)
	if err != nil {
		return nil, err
	}
	defer drainResponse(resp)

	if err := aliasResponseError(c, resp); err != nil {
		return nil, err
	}

	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read asset file: %w", err)
	}

	return b, nil
}

// UploadAsset uploads the asset file read from r as an asset of type t and returns the server's response body.
func (c *Client) UploadAsset(t types.AssetFileType, r io.Reader) (json.RawMessage, error) {
	url, err := uploadAssetUrl(t)
	if err != nil {
		return nil, err
	}

	if c.state != STATE_AUTHED {
		return nil, ErrNoLogin
	}

	resp, err := c.uploadMultipartFile(url, uploadFormFile, "file", r, nil)
	if err != nil {
		return nil, err
	}
	defer drainResponse(resp)

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, responseError(c, resp)
	}

	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read upload response: %w", err)
	}

	return b, nil
}
