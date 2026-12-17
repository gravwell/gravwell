/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import "errors"

// Dashboard defines tiles and searches to show a dashboard in the UI.
type Dashboard struct {
	CommonFields
	Grid        DashboardGrid
	LinkZooming bool
	LiveUpdate  DashboardLiveUpdateSettings
	Searches    map[string]DashboardSearchable
	Tiles       map[string]DashboardTile
	Timeframe   Timeframe
}

// DashboardCreate is the type used to request the creation of a new Dashboard.
type DashboardCreate struct {
	CommonFieldsCreate
	Grid        DashboardGrid
	LinkZooming bool
	LiveUpdate  DashboardLiveUpdateSettings
	Searches    map[string]DashboardSearchable
	Tiles       map[string]DashboardTileCreate
	Timeframe   Timeframe
}

// ToCreate converts d into a DashboardCreate with every creatable field set.
func (d Dashboard) ToCreate() DashboardCreate {
	return DashboardCreate{
		CommonFieldsCreate: d.CommonFields.ToCreate(),
		Grid:               d.Grid,
		LinkZooming:        d.LinkZooming,
		LiveUpdate:         d.LiveUpdate,
		Searches:           d.Searches,
		Tiles:              DashboardTilesToCreate(d.Tiles),
		Timeframe:          d.Timeframe,
	}
}

// DashboardLiveUpdateSettings describes Live Update behavior for a Dashboard.
type DashboardLiveUpdateSettings struct {
	Enabled bool

	// Interval is the number of seconds between Live Update refreshes.
	// Zero means the client's default.
	Interval uint32
}

// DashboardGrid describes top-level grid layout options for a Dashboard.
type DashboardGrid struct {
	Gutter       float64 `json:",omitempty"`
	Margin       float64 `json:",omitempty"`
	BorderWidth  float64 `json:",omitempty"`
	BorderRadius float64 `json:",omitempty"`
}

// DashboardSearchable describes a searchable thing associated with a Dashboard,
// used to drive one or more dashboard tiles.
type DashboardSearchable struct {
	Color             string `json:",omitempty"`
	Name              string `json:",omitempty"`
	Reference         Searchable
	TimeframeOverride *Timeframe `json:",omitempty"`
}

// Kind values for Searchable. Which of these are legal depends on the consumer.
// See Searchable.
const (
	SearchableKindTemplate    = "template"
	SearchableKindSavedQuery  = "saved_query"
	SearchableKindQueryString = "query_string"
)

// Searchable represents a searchable thing that can launch or attach to a search.
// Kind determines the variant: "template", "saved_query", "scheduled_search" use ID;
// "query_string" uses QueryString.
//
// Searchable is shared by multiple consumers, each of which restricts the set of
// legal Kinds. DashboardSearchable.Reference accepts all four, while
// ScheduledSearch.Search accepts only SearchableKindSavedQuery and
// SearchableKindQueryString.
type Searchable struct {
	Kind        string
	ID          string `json:",omitempty"`
	QueryString string `json:",omitempty"`
}

// DashboardTile describes a tile that is part of a Dashboard, as a response sends it.
type DashboardTile struct {
	Name      string
	SearchKey string
	ShowZoom  bool
	// Null if the tile shows its results with no stats.
	Stats             Nullable[DashboardTileStats]
	TileConfig        DashboardTileConfig
	VisualizerOptions DashboardTileVisualizerOptions
}

// DashboardTileStats is the stats operations and bins applied to a tile's results.
type DashboardTileStats struct {
	Operations ResultsRequestStatsOperationList
	// Null if the operations run over the whole time range, with no bins.
	Over Nullable[ResultsRequestStatsOver]
}

// DashboardTileCreate describes a tile as a request sends it.
// A DashboardPatch that sets Tiles replaces every tile, so it sends each tile whole too.
type DashboardTileCreate struct {
	Name      string
	SearchKey string
	ShowZoom  bool
	// Unset means no stats.
	Stats             Optional[ResultsRequestStats] `json:",omitzero"`
	TileConfig        DashboardTileConfig
	VisualizerOptions DashboardTileVisualizerOptions
}

// ToTile converts t into the DashboardTile it is stored and served as.
func (t DashboardTileCreate) ToTile() DashboardTile {
	tile := DashboardTile{
		Name:              t.Name,
		SearchKey:         t.SearchKey,
		ShowZoom:          t.ShowZoom,
		TileConfig:        t.TileConfig,
		VisualizerOptions: t.VisualizerOptions,
	}
	if t.Stats.IsSet() {
		s := t.Stats.Value()
		stats := DashboardTileStats{Operations: s.Operations}
		if s.Over.IsSet() {
			stats.Over.Set(s.Over.Value())
		}
		tile.Stats.Set(stats)
	}
	return tile
}

// ToCreate converts t into a DashboardTileCreate with every creatable field set.
func (t DashboardTile) ToCreate() DashboardTileCreate {
	c := DashboardTileCreate{
		Name:              t.Name,
		SearchKey:         t.SearchKey,
		ShowZoom:          t.ShowZoom,
		TileConfig:        t.TileConfig,
		VisualizerOptions: t.VisualizerOptions,
	}
	if !t.Stats.IsNull() {
		s := t.Stats.Value()
		stats := ResultsRequestStats{Operations: s.Operations}
		if !s.Over.IsNull() {
			stats.Over.Set(s.Over.Value())
		}
		c.Stats.Set(stats)
	}
	return c
}

// DashboardTilesFromCreate converts every tile of a create or patch into its DashboardTile.
func DashboardTilesFromCreate(tiles map[string]DashboardTileCreate) map[string]DashboardTile {
	out := make(map[string]DashboardTile, len(tiles))
	for k, t := range tiles {
		out[k] = t.ToTile()
	}
	return out
}

// DashboardTilesToCreate takes a result tile map and converts each tile to its Create variant.
func DashboardTilesToCreate(tiles map[string]DashboardTile) map[string]DashboardTileCreate {
	out := make(map[string]DashboardTileCreate, len(tiles))
	for k, t := range tiles {
		out[k] = t.ToCreate()
	}
	return out
}

// DashboardTileVisualizerOptions describes the options used to configure the tile's visualizer.
type DashboardTileVisualizerOptions struct {
	Visualizer string
	Channels   map[string]any
	Options    map[string]any
}

// DashboardTileConfig describes the position and size of a tile within the grid.
type DashboardTileConfig struct {
	Height float64
	Width  float64
	X      float64 `json:",omitempty"`
	Y      float64 `json:",omitempty"`
}

// DashboardPatch is the type used to request an update to an existing Dashboard.
type DashboardPatch struct {
	CommonFieldsPatch
	Grid        Optional[DashboardGrid]                  `json:",omitzero"`
	LinkZooming Optional[bool]                           `json:",omitzero"`
	LiveUpdate  Optional[DashboardLiveUpdateSettings]    `json:",omitzero"`
	Searches    Optional[map[string]DashboardSearchable] `json:",omitzero"`
	Tiles       Optional[map[string]DashboardTileCreate] `json:",omitzero"`
	Timeframe   Optional[Timeframe]                      `json:",omitzero"`
}

// ToPatch converts d into a DashboardPatch with every field set.
func (d Dashboard) ToPatch() DashboardPatch {
	return DashboardPatch{
		CommonFieldsPatch: d.CommonFields.ToPatch(),
		Grid:              NewOptional(d.Grid),
		LinkZooming:       NewOptional(d.LinkZooming),
		LiveUpdate:        NewOptional(d.LiveUpdate),
		Searches:          NewOptional(d.Searches),
		Tiles:             NewOptional(DashboardTilesToCreate(d.Tiles)),
		Timeframe:         NewOptional(d.Timeframe),
	}
}

type DashboardListResponse = ListResponse[Dashboard]

// DashboardSearchLaunchRequest describes options for launching the searches of a dashboard.
// Every field is optional.
type DashboardSearchLaunchRequest struct {
	// SearchTimeframes wins over every other timeframe, keyed by Searches key.
	SearchTimeframes map[string]Timeframe `json:",omitempty"`
	// Timeframe applies where there is no entry and no TimeframeOverride.
	Timeframe Optional[Timeframe] `json:",omitzero"`
	// Variables supplies values for template variables, keyed by the full variable name
	// including the %% prefix and postfix (e.g. "%%IP%%"). Values apply dashboard-wide.
	Variables map[string]string `json:",omitempty"`
}

// Validate checks that every variable has a name. The server checks the timeframes.
func (req DashboardSearchLaunchRequest) Validate() error {
	for k := range req.Variables {
		if k == "" {
			return errors.New("Variables may not contain an empty name")
		}
	}
	return nil
}

// DashboardSearchLaunchResponse is the outcome of launching the searches of a dashboard.
// Results maps each key of the dashboard's Searches to the result of launching that Searchable.
type DashboardSearchLaunchResponse struct {
	Results map[string]DashboardSearchLaunchResult
}

// DashboardSearchLaunchStatus is the discriminator for DashboardSearchLaunchResult.
type DashboardSearchLaunchStatus string

const (
	DashboardSearchLaunchStatusLaunched DashboardSearchLaunchStatus = "launched"
	DashboardSearchLaunchStatusFailed   DashboardSearchLaunchStatus = "failed"
)

// DashboardSearchLaunchResult is the result of launching a single Searchable of a dashboard.
// It is a flattened representation of the API's discriminated union: Launch is set when
// Status is "launched", Error is set when Status is "failed".
type DashboardSearchLaunchResult struct {
	Status DashboardSearchLaunchStatus
	Launch *LaunchResponse `json:",omitempty"`
	Error  string          `json:",omitempty"`
}

// Launched reports whether the Searchable was resolved and its search started.
func (r DashboardSearchLaunchResult) Launched() bool {
	return r.Status == DashboardSearchLaunchStatusLaunched && r.Launch != nil
}
