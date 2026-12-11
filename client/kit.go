/*************************************************************************
 * Copyright 2021 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"

	"github.com/gravwell/gravwell/v4/client/queryparams"
	"github.com/gravwell/gravwell/v4/client/types"
)

const (
	minKitSize int64 = 128
)

var (
	ErrInvalidKitSize = errors.New("Kit is too small to upload")
)

// UploadKit stages a kit file for installation. The parameter 'p' should
// be the path of a kit file on disk. A KitState object containing information
// about the kit is returned on success.
func (c *Client) UploadKit(p string) (pc types.KitState, err error) {
	var fin *os.File
	var fi os.FileInfo
	var mp io.Writer
	var req *http.Request
	//open the file
	if fin, err = os.Open(p); err != nil {
		return
	}
	if fi, err = fin.Stat(); err != nil {
		fin.Close()
		return
	}
	if fi.Size() <= 0 {
		fin.Close()
		err = errors.New("License file is empty")
		return
	}

	bb := bytes.NewBuffer(nil)
	wtr := multipart.NewWriter(bb)
	if mp, err = wtr.CreateFormFile(`file`, `package`); err != nil {
		fin.Close()
		return
	}

	if _, err = io.Copy(mp, fin); err != nil {
		fin.Close()
		return
	}
	if err = wtr.Close(); err != nil {
		fin.Close()
		return
	}
	if err = fin.Close(); err != nil {
		return
	}

	uri := fmt.Sprintf("%s://%s%s", c.httpScheme, c.server, kitsUrl())
	if req, err = http.NewRequest(http.MethodPost, uri, bb); err != nil {
		return
	}
	req.Header.Set(`Content-Type`, wtr.FormDataContentType())

	okResps := []int{http.StatusOK, http.StatusMultiStatus}
	err = c.staticRequest(req, &pc, okResps, nil)
	return
}

// PullKit tells the webserver to stage the kit with the specified GUID for installation,
// pulling the kit from the kit server. A KitState object containing information
// about the kit is returned on success.
func (c *Client) PullKit(id string) (pc types.KitState, err error) {
	var mp io.Writer
	var req *http.Request
	bb := bytes.NewBuffer(nil)
	wtr := multipart.NewWriter(bb)
	if mp, err = wtr.CreateFormField(`remote`); err != nil {
		return
	}
	if _, err = mp.Write([]byte(id)); err != nil {
		return
	}

	if err = wtr.Close(); err != nil {
		return
	}
	uri := fmt.Sprintf("%s://%s%s", c.httpScheme, c.server, kitsUrl())
	if req, err = http.NewRequest(http.MethodPost, uri, bb); err != nil {
		return
	}
	req.Header.Set(`Content-Type`, wtr.FormDataContentType())

	okResps := []int{http.StatusOK, http.StatusMultiStatus}
	err = c.staticRequest(req, &pc, okResps, nil)
	return

}

// ListRemoteKits returns a list of kits available on the kit server.
// If allVersions is set, every version of each kit is returned, not just the latest.
//
// allVersions has direct interactions with the Installed filter:
//
// allVersions+installed=true: returns every version of each installed kit.
//
// allVersions+installed=false returns every version of every *not* installed kit.
//
// !all_version+installed=true returns the latest version of each installed kit
// (irrelevant of the installed version of the kit).
//
// !all_version&&installed=false returns the latest version of every *not* installed kit.
//
// Results are capped by opts.Limit; mds.TotalCount is the number of matches before the cap.
// Paging is not supported, so if len(mds.Results) < mds.TotalCount, refine your filters.
func (c *Client) ListRemoteKits(allVersions bool, opts types.RemoteKitListQueryOptions) (mds types.RemoteKitListResponse, err error) {
	return c.post[types.RemoteKitListQueryOptions, types.RemoteKitListResponse](listRemoteKitsUrl(allVersions), &opts)
}

// ListKits returns a list of all installed and staged kits.
func (c *Client) ListKits(opts types.QueryOptions) (pkgs types.KitStateListResponse, err error) {
	return c.post[types.QueryOptions, types.KitStateListResponse](LIST_KITS_URL, &opts)
}

// ListAllKits returns a list of all installed and staged kits.
func (c *Client) ListAllKits(opts types.QueryOptions) (pkgs types.KitStateListResponse, err error) {
	opts.All = true // we'll reject this if the user isn't actually an admin
	return c.post[types.QueryOptions, types.KitStateListResponse](LIST_KITS_URL, &opts)
}

// GetKit returns information about a particular installed/staged kit, specified
// by the kit's unique ID.
func (c *Client) GetKit(id string) (ki types.KitState, err error) {
	return c.get[types.KitState](kitsIdUrl(id))
}

// InstallKit tells the webserver to install a staged kit. The id parameter
// is the ID of the staged kit. The cfg parameter provides install-time
// options.
func (c *Client) InstallKit(id string, cfg types.KitConfig) (installId int, err error) {
	return c.post[types.KitInstallRequest, int](kitInstallsUrl(), &types.KitInstallRequest{ID: id, Config: cfg})
}

// ModifyKit tells the webserver to change parameters on an installed kit.
// The id parameter is the ID of the installed kit. The cfg parameter provides
// the desired changes, with the following fields being respected: Global, InstallationGroup,
// and Labels.
func (c *Client) ModifyKit(id string, cfg types.KitConfig) (report types.KitModifyReport, err error) {
	return c.patch[types.KitConfig, types.KitModifyReport](kitsIdUrl(id), cfg)
}

// DeleteKit uninstalls a kit (specified by ID). Note that if kit items
// have been modified, DeleteKit will return an error; use ForceDeleteKit to
// remove the kit regardless.
func (c *Client) DeleteKit(id string) (err error) {
	return c.delete(kitsIdUrl(id))
}

// DeleteKitVerbose attempts to uninstall a kit. If kit items have been modified,
// it will return an error and a list of modified items. If nothing has been
// changed, it returns an empty list and a nil error.
func (c *Client) DeleteKitVerbose(id string) ([]types.ModifiedKitItem, error) {
	var resp *http.Response
	var err error
	resp, err = c.methodRequestURL(http.MethodDelete, kitsIdUrl(id), ``, nil)
	if err != nil {
		// this means we weren't able to get a request to the server, return the error
		return []types.ModifiedKitItem{}, err
	}
	defer drainResponse(resp)
	if resp.StatusCode != http.StatusOK {
		// There are basically two kinds of errors:
		// 1. Kit items have been modified; body contains a list of modified items
		// 2. Other errors (kit doesn't exist, malformed ID, etc.)
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return []types.ModifiedKitItem{}, err
		}
		var ks struct {
			ModifiedItems []types.ModifiedKitItem
			Error         string
		}
		if err := json.Unmarshal(body, &ks); err != nil {
			// This was a type 2 error: "something else"
			return []types.ModifiedKitItem{}, fmt.Errorf("Bad status %v: %v", resp.Status, string(body))
		}
		return ks.ModifiedItems, errors.New(ks.Error)
	}
	// Success, the kit should be deleted now.
	return []types.ModifiedKitItem{}, nil
}

// ForceDeleteKit uninstalls a kit (specified by ID) regardless of any
// changes made since installation.
func (c *Client) ForceDeleteKit(id string) (err error) {
	params := []urlParam{
		urlParam{key: "force", value: "true"},
	}
	err = c.methodStaticParamURL(http.MethodDelete, kitsIdUrl(id), params, nil)
	return
}

// BuildKit builds a new kit. The parameter 'pbr' contains information about
// the kit to be built, including lists of objects to include. On success, the
// returned KitBuildRequest is the stored record of the build. Its ID can be used to download
// the kit via the KitDownloadRequest function.
func (c *Client) BuildKit(pbr types.KitBuildInput) (r types.KitBuildRequest, err error) {
	return c.post[types.KitBuildInput, types.KitBuildRequest](kitBuildsUrl(), &pbr)
}

// DeleteBuildKit removes a recently-built kit.
func (c *Client) DeleteBuildKit(id string) (err error) {
	return c.delete(kitBuildsIdUrl(id))
}

// KitDownloadRequest initiates a download for the specified kit and returns
// the associated http.Response structure. The kit is available in the Body
// field of the response.
func (c *Client) KitDownloadRequest(id string) (*http.Response, error) {
	return c.DownloadRequest(kitBuildsIdUrl(id))
}

// KitStatuses returns the statuses of any ongoing or completed kit installations owned by the
// current user.
func (c *Client) KitStatuses() (statuses []types.InstallStatus, err error) {
	return c.get[[]types.InstallStatus](listKitInstallsUrl())
}

// AllKitStatuses (admin-only) returns the statuses of any ongoing or completed kit
// installations, regardless of which user owns them.
func (c *Client) AllKitStatuses() (statuses []types.InstallStatus, err error) {
	if !c.userDetails.Admin {
		return nil, ErrNotAdmin
	}
	return c.get[[]types.InstallStatus](listKitInstallsUrl(), urlParam{queryparams.All, "true"})
}

// KitStatus returns the status of a particular kit installation
func (c *Client) KitStatus(id int) (status types.InstallStatus, err error) {
	return c.get[types.InstallStatus](kitInstallsIdUrl(id))
}

// ListKitBuildHistory returns KitBuildRequests for all kits previously built by the
// user. Note that only the most recent build request is stored for each unique
// kit ID (e.g. "io.gravwell.foo").
func (c *Client) ListKitBuildHistory(opts types.QueryOptions) (hist types.KitBuildRequestListResponse, err error) {
	return c.post[types.QueryOptions, types.KitBuildRequestListResponse](LIST_KIT_BUILD_REQUESTS_URL, &opts)
}

// DeleteKitBuildHistory deletes the build history entry with the given build request ID (not KitID).
func (c *Client) DeleteKitBuildHistory(buildID string) error {
	return c.delete(kitBuildRequestsIdUrl(buildID))
}
