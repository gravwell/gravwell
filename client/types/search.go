/*************************************************************************
 * Copyright 2021 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// Universal requests
	REQ_CLOSE          uint32 = 0x1
	REQ_ENTRY_COUNT    uint32 = 0x3
	REQ_SEARCH_DETAILS uint32 = 0x4
	REQ_SEARCH_TAGS    uint32 = 0x5

	// Universal responses
	RESP_ERROR          uint32 = 0xFFFFFFFF
	RESP_CLOSE          uint32 = 0x1
	RESP_ENTRY_COUNT    uint32 = 0x3
	RESP_SEARCH_DETAILS uint32 = 0x4
	RESP_SEARCH_TAGS    uint32 = 0x5

	// Search Launch Methods
	LaunchMethodManual          = `manual`
	LaunchMethodDirectQuery     = `directquery`
	LaunchMethodFlow            = `flow`
	LaunchMethodScript          = `script`
	LaunchMethodScheduledSearch = `scheduledSearch`
	LaunchMethodDashboard       = `dashboard`

	// Search Refresh Statuses
	SearchSessionRefreshResultKindRefreshed SearchSessionRefreshResultKind = "refreshed"
	SearchSessionRefreshResultKindFailed    SearchSessionRefreshResultKind = "failed"
)

var (
	ErrIllegalMacroCharacter error = errors.New("Illegal character in macro name")

	ErrSearchSessionRefreshResultInvalid   = errors.New("SearchSessionRefreshResult has no variant set")
	ErrSearchSessionRefreshResultAmbiguous = errors.New("SearchSessionRefreshResult has both variants set")
)

// An Element is an item which has been extracted from an entry using the
// data exploration system.
type Element struct {
	Module      string
	Args        string `json:",omitempty"`
	Name        string
	Path        string
	Value       any
	SubElements []Element `json:",omitempty"`
	Filters     []string
}

// ExploreRequest is used to request that the webserver perform a complete cracking of
// all entries in the given range, the webserver will return an array of ExploreResult
type ExploreRequest struct {
	Start int64
	End   int64
}

type ExploreResult struct {
	Elements []Element `json:",omitempty"`
	// This represents the module which generated the result, but
	// individual Elements may have a different module set for
	// purposes of filtering.
	Module      string
	Tag         string
	WordOffsets []WordOffset `json:",omitempty"`
}

// A WordOffset contains two byte indexes into a string, denoting
// the location of a "word" within that string. The usual substring
// convention is followed, so the WordOffset of "foo" in "foo bar"
// is WordOffset{0, 3}, or in standard notation [0, 3).
type WordOffset [2]int

type PingReq struct {
	X error `json:",omitempty"`
}

// ModuleHint contain "hints" about modules, populated during the init and
// parse phase. Hints contain information such as what enumerated values are
// used and produced and what resources are needed by a given module.
type ModuleHint struct {
	Name            string
	ProducedEVs     []string
	ConsumedEVs     []string
	ResourcesNeeded []string
	Condensing      bool
}

type SearchHints struct {
	CollapsingIndex  int      // index of the first collapsed module
	RenderModule     string   `json:",omitempty"`
	TimeZoomDisabled bool     //Renderer does not support zooming around data based on time
	Tags             []string //the tags involved in the search
	ModuleHints      []ModuleHint
}

type FilterRequest struct {
	Tag    string
	Module string
	Args   string `json:",omitempty"`
	Path   string // The path to extract
	Name   string // The desired output name
	Op     string
	Value  string
}

type ParseSearchRequest struct {
	SearchString string
	Sequence     uint64
	Filters      []FilterRequest
}

type ParseSearchResponse struct {
	Sequence    uint64
	GoodQuery   bool
	ParseError  string `json:",omitempty"`
	ParsedQuery string `json:",omitempty"`
	RawQuery    string `json:",omitempty"`
	ModuleIndex int
	SearchHints
}

// LaunchRequest is a new named type so that we can abstract away the launch requests from the REST requests
type LaunchRequest struct {
	StartSearchRequest
}

// LaunchResponse is used to respond to both Launch and Attach requests
// the type returns metadata about the search as well as
// this contains all the embedded
type LaunchResponse struct {
	SearchSessionID uuid.UUID `json:",omitempty"`
	// RefreshInterval is used to convey and optionally update the minimum interval
	// required in between touching a search session.  This value defines how often a client
	// must refresh thier search session before a search may be expired due to inactivity
	RefreshInterval uint //refresh interval in seconds

	// unified info that is always needed
	SearchID     string `json:",omitempty"`
	RenderModule string `json:",omitempty"`
	RenderCmd    string `json:",omitempty"`
	Info         SearchInfo

	// Errors, warnings, etc.
	Messages []Message
}

// StartSearchRequest represents a search that is sent to the search controller
// in the webserver.
type StartSearchRequest struct {
	SearchString string
	SearchStart  string
	SearchEnd    string
	Background   bool
	NoHistory    bool `json:",omitempty"`
	//Preview indicates that the renderer should only capture enough to show some usage of data
	//A raw, text, hex renderer will grab a few hundred or thousand entries
	//charts will grab enough to draw something useful
	//everything else will get "enough"
	Preview bool `json:",omitempty"`
	//NonTemporal is used to hint that we do not want this query to be temporal IF POSSIBLE
	//some queries cannot respect this, but things like table and some charts can
	NonTemporal bool           `json:",omitempty"`
	Metadata    jsontext.Value `json:",omitempty"`
	Addendum    jsontext.Value `json:",omitempty"`
	Name        string         `json:",omitempty"`
	Filters     []FilterRequest
	LaunchInfo  SearchLaunchInput // information about how a search was launched
	// Timeframe is the range to search, evaluated when the search starts. It cannot be
	// sent together with SearchStart, SearchEnd or Preview. Use either Timeframe or
	// those fields.
	Timeframe Optional[Timeframe] `json:",omitzero"`
	// Sharing parameters
	GIDs   []int32
	Global bool
}

// StartSearchResponse is the type the webserver responds to a start search request
// it contains a yay/nay plus new subprotocols if the search is valid.
// SearchStartRange and SearchEndRange should be strings in RFC3339Nano format
type StartSearchResponse struct {
	Error string `json:",omitempty"`
	// what the user typed
	RawQuery string `json:",omitempty"`
	//what the actual search being processed is after attaching render module
	SearchString         string `json:",omitempty"`
	RenderModule         string `json:",omitempty"`
	RenderCmd            string `json:",omitempty"`
	OutputSearchSubproto string `json:",omitempty"`
	SearchID             string `json:",omitempty"`
	SearchStartRange     time.Time
	SearchEndRange       time.Time
	Background           bool             `json:",omitempty"`
	NonTemporal          bool             `json:",omitempty"`
	CollapsingIndex      int              // index of the first collapsed module
	Metadata             jsontext.Value   `json:",omitempty"`
	Addendum             jsontext.Value   `json:",omitempty"`
	LaunchInfo           SearchLaunchInfo // information about how a search was launched
	QueryTimeSpecified   bool             `json:",omitempty"` // True if the query itself specifies the time spec
	SearchHints
	// Sharing parameters
	GIDs   []int32
	Global bool
}

// SearchSessionRefresh describes one search session to refresh.
type SearchSessionRefresh struct {
	SearchID  string
	SessionID uuid.UUID

	// Interval is how often, in seconds, the client will refresh this session
	// from now on. Unset leaves the interval unchanged.
	Interval Optional[uint] `json:",omitzero"`

	// Expires is when the search expires. Unset leaves the expiry unchanged.
	Expires Optional[time.Time] `json:",omitzero"`
}

// SearchSessionRefreshRequest lists the search sessions to refresh.
type SearchSessionRefreshRequest struct {
	Sessions []SearchSessionRefresh
}

// SearchSessionRefreshResponse is the outcome of a search session refresh.
// Results[i] is the outcome of Sessions[i] in the request.
type SearchSessionRefreshResponse struct {
	Results []SearchSessionRefreshResult
}

// SearchSessionRefreshResultKind is the discriminator for SearchSessionRefreshResult.
type SearchSessionRefreshResultKind string

// SearchSessionRefreshed is the result of a successful session refresh.
type SearchSessionRefreshed struct {
	Kind      SearchSessionRefreshResultKind
	SearchID  string
	SessionID uuid.UUID
	Interval  uint
	Expires   Nullable[time.Time]
}

// SearchSessionRefreshFailed is the result of a failed session refresh.
type SearchSessionRefreshFailed struct {
	Kind      SearchSessionRefreshResultKind
	SearchID  string
	SessionID uuid.UUID
	Error     string
}

// SearchSessionRefreshResult is the outcome of refreshing one search session.
// Exactly one of Refreshed and Failed is set. It marshals and unmarshals as the
// variant, with Kind carrying the discriminator on the wire.
type SearchSessionRefreshResult struct {
	Refreshed *SearchSessionRefreshed
	Failed    *SearchSessionRefreshFailed
}

// searchSessionRefreshResultWire is the flattened JSON shape of the union.
// Kind selects which fields belong to the variant.
type searchSessionRefreshResultWire struct {
	Kind      SearchSessionRefreshResultKind
	SearchID  string
	SessionID uuid.UUID
	Interval  uint
	Expires   Nullable[time.Time]
	Error     string
}

func (r SearchSessionRefreshResult) MarshalJSONTo(enc *jsontext.Encoder) error {
	switch {
	case r.Refreshed != nil && r.Failed == nil:
		v := *r.Refreshed
		v.Kind = SearchSessionRefreshResultKindRefreshed
		return json.MarshalEncode(enc, v)
	case r.Failed != nil && r.Refreshed == nil:
		v := *r.Failed
		v.Kind = SearchSessionRefreshResultKindFailed
		return json.MarshalEncode(enc, v)
	case r.Refreshed == nil && r.Failed == nil:
		return ErrSearchSessionRefreshResultInvalid
	default:
		return ErrSearchSessionRefreshResultAmbiguous
	}
}

func (r *SearchSessionRefreshResult) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*r = SearchSessionRefreshResult{}
	var w searchSessionRefreshResultWire
	if err := json.UnmarshalDecode(dec, &w); err != nil {
		return err
	}
	switch w.Kind {
	case SearchSessionRefreshResultKindRefreshed:
		r.Refreshed = &SearchSessionRefreshed{
			Kind:      w.Kind,
			SearchID:  w.SearchID,
			SessionID: w.SessionID,
			Interval:  w.Interval,
			Expires:   w.Expires,
		}
	case SearchSessionRefreshResultKindFailed:
		r.Failed = &SearchSessionRefreshFailed{
			Kind:      w.Kind,
			SearchID:  w.SearchID,
			SessionID: w.SessionID,
			Error:     w.Error,
		}
	default:
		return fmt.Errorf("unknown SearchSessionRefreshResult Kind %q", w.Kind)
	}
	return nil
}

// StartSearchAck is sent when a search has begun
type StartSearchAck struct {
	Ok                   bool
	OutputSearchSubproto string `json:",omitempty"`
	OutputStatsSubproto  string `json:",omitempty"`
}

type AttachSearchRequest struct {
	ID string
}

// AttachSearchResponse contains the subproto and SearchInfo object when
// attaching to a search.
type AttachSearchResponse struct {
	Error       string      `json:",omitempty"` //error if not
	Subproto    string      `json:",omitempty"` //the new subprotocol
	RendererMod string      `json:",omitempty"` //the renderer in use
	RendererCmd string      `json:",omitempty"` //the renderer commands
	Info        *SearchInfo `json:",omitempty"` //info if available
}

// SearchSummary is a search as the search list (POST /api/list/searches)
// returns it: its query, state, timing, launch info, item count and storage
// sizes. [SearchInfo] embeds it and has the rest.
type SearchSummary struct {
	CommonFields

	UserQuery       string           //query provided by the user on search
	EffectiveQuery  string           //the effective query that was actually used
	Started         time.Time        //time when the search was kicked off
	LastUpdate      time.Time        //last timestamp we saw (tells us where indexers are working)
	Duration        time.Duration    //Amount of time required to complete the search
	LaunchInfo      SearchLaunchInfo // information about how a search was launched
	Upload          UploadInfo       //information attached if this search is saved and was uploaded from an archive
	State           SearchState      // live in-memory lifecycle state of the search (active/attached/dormant/saving/pending)
	AttachedClients int              // number of clients currently attached to this search
	ItemCount       int64            //How many items have been stored
	StoreSize       int64            //size of the main storage file
	IndexSize       int64            //size of an extra index file
	StoredData      int64            // StoreSize + IndexSize, combined for convenience
}

// SearchInfo contains everything about a search: the [SearchSummary] fields,
// plus its parameters, results kind, renderer settings, stats and metadata.
type SearchInfo struct {
	SearchSummary

	StartRange time.Time      //start time range
	EndRange   time.Time      //end time range
	Metadata   jsontext.Value `json:",omitempty"` //additional metadata associated with a search
	NoHistory  bool           // set to true if this search was launched with the "no history" flag, typically means it is an automated search.
	Background bool           // set to true if this search has been marked as backgrounded.

	// The remaining fields are low-churn/rarely-filtered-on
	// details about the search.
	Descending            bool              //the direction the search is progressing (Descending is the standard)
	TimeZoomDisabled      bool              //Renderer does not support zooming around data based on time
	QueryTimeSpecified    bool              // True if the query contains start/end constraints
	RenderDownloadFormats []string          `json:",omitempty"`
	RendererSettings      *RendererSettings `json:",omitempty"`
	CollapsingIndex       int
	MinZoomWindow         uint // what is the smallest minimum zoom window in seconds
	Tags                  []string
	EVs                   []string // EVs produced by the search
	MultiTag              bool     // MultiTag is true when the search covers more than one tag.
	ModifiesData          bool     // ModifiesData is true when a search module in the pipeline rewrote the entry DATA field.
	AXEligible            bool     // AXEligible is true when the search can serve as a base for AX generation: the renderer is raw, and both MultiTag and ModifiesData are false.
	// ResultsKind indicates the Results API response payload type callers will receive.
	// It's one of [ResultsKindTable] or [ResultsKindGraph].
	ResultsKind ResultsKind
	// Preview indicates that this search is a preview search.
	// This means that the query most likely did not cover the entire time range that was originally requested.
	// A preview search is used when a user is trying to understand what they have or establish AX relationships.
	Preview bool
	// Error is set if the search ended in the ERROR state.
	Error string `json:",omitempty"`
	Stats StatsInfo

	// The webserver which owns the search
	Webserver string
}

// SearchSummaryListResponse is a page of the search list.
type SearchSummaryListResponse = ListResponse[SearchSummary]

// SearchLaunchInput is the launch information a client sends when it starts a
// search. The server fills in a default for each omitted field: an omitted
// Method becomes manual, an omitted Reference stays empty, an omitted Started
// becomes the current time, and an omitted Expires becomes the server's default
// for the search. A launch cannot start a search that never expires.
type SearchLaunchInput struct {
	//what launched the search, manual, directquery, scheduledSearch, etc...
	Method Optional[string] `json:",omitzero"`

	// Reference is the UUID, ID, etc. of the thing that launched the search
	Reference Optional[string] `json:",omitzero"`

	// Started is the timestamp of when the search was started
	Started Optional[time.Time] `json:",omitzero"`

	// Expires marks when the search should expire/be deleted
	Expires Optional[time.Time] `json:",omitzero"`
}

// LaunchInfo returns the input as a SearchLaunchInfo. A field that was left
// out keeps its zero value, and an Expires that was left out is null.
func (in SearchLaunchInput) LaunchInfo() (li SearchLaunchInfo) {
	li.Method = in.Method.Value()
	li.Reference = in.Reference.Value()
	li.Started = in.Started.Value()
	if in.Expires.IsSet() {
		li.Expires = NewNullable(in.Expires.Value())
	}
	return
}

// SearchLaunchInfo describes how and when a search was launched. The server
// sends it in every search response.
type SearchLaunchInfo struct {
	//what launched the search, manual, directquery, scheduledsearch, etc...
	Method string

	// Reference is the UUID, ID, etc. of the thing that launched the search
	// this is blank for manual queries
	Reference string

	// Started is the timestamp of when the search was started.  This is used to inform
	// the GUI and/or clients on when the query was actually started.
	Started time.Time

	// Expires is the time at which the server deletes the search. A search
	// launched with no expiration gets a default from the server. A foreground
	// search that a flow, a script, or a scheduled search launched is the
	// exception: it gets no default.
	// Null means that the search has no expiration. HasNoExpiration lists what
	// the server does with such a search.
	Expires Nullable[time.Time]

	// Timeframe is the Timeframe the search was launched with, as sent. Null if the
	// launch did not send one.
	Timeframe Nullable[Timeframe]
}

// HasNoExpiration reports whether the search has no expiration.
// A 6.0 server sends a null Expires for such a search.
// A 5.x server sends the zero time, so the two values count.
// Use HasNoExpiration and not Expires.IsZero, which is always false for a
// Nullable.
//
// No expiration does not mean that the server keeps the search permanently.
// The server applies these rules to a search with no expiration:
//   - The server keeps a saved search until a user deletes it.
//   - The server deletes a backgrounded search that is not saved 7 days
//     after the search completes.
//   - The server deletes any other search when its last client disconnects.
func (li SearchLaunchInfo) HasNoExpiration() bool {
	return li.Expires.Value().IsZero()
}

// A RendererSettings has the information necessary for client to render searches using legacy renderer modules.
// All variants of RendererSettings use the "Renderer" property as a discriminator.
type RendererSettings struct {
	Chart      *RSChart
	P2P        *RSP2P
	Number     *RSNumber
	Heatmap    *RSHeatmap
	Pointmap   *RSPointmap
	StackGraph *RSStackGraph
	WordCloud  *RSWordCloud
	Tabular    *RSTabular
	Fdg        *RSFdg
}

func (rs RendererSettings) MarshalJSON() ([]byte, error) {
	val := reflect.ValueOf(rs)
	var active any

	// Using reflection to accommodate future renderers and have a catch all for more than one setting defined
	for _, field := range val.Fields() {
		if !field.IsNil() {
			if active != nil {
				return nil, fmt.Errorf("multiple render settings options specified in RendererSettings, only one can be active at a time")
			}
			active = field.Interface()
		}
	}
	if active == nil {
		// Empty RendererSettings
		return []byte(`null`), nil
	}
	// v2 is used here (rather than the v1 import used elsewhere in this file) so that the
	// required-but-possibly-nil array fields on the channel types (e.g. RSP2PChannels.Tooltip)
	// encode as [] instead of null, regardless of which json package the caller marshals with.
	return json.Marshal(active)
}

func (rs *RendererSettings) UnmarshalJSON(data []byte) error {
	if string(data) == `null` {
		return nil
	}
	*rs = RendererSettings{}

	var temp struct {
		Renderer string
	}
	if err := json.Unmarshal(data, &temp); err != nil {
		return err
	}

	switch temp.Renderer {
	case RenderNameChart:
		var chart RSChart
		if err := json.Unmarshal(data, &chart); err != nil {
			return err
		}
		rs.Chart = &chart
	case RenderNameP2P:
		var p2p RSP2P
		if err := json.Unmarshal(data, &p2p); err != nil {
			return err
		}
		rs.P2P = &p2p
	case RenderNameNumbercard, RenderNameGauge:
		var number RSNumber
		if err := json.Unmarshal(data, &number); err != nil {
			return err
		}
		rs.Number = &number
	case RenderNameHeatmap:
		var heatmap RSHeatmap
		if err := json.Unmarshal(data, &heatmap); err != nil {
			return err
		}
		rs.Heatmap = &heatmap
	case RenderNamePointmap:
		var pointmap RSPointmap
		if err := json.Unmarshal(data, &pointmap); err != nil {
			return err
		}
		rs.Pointmap = &pointmap
	case RenderNameStackGraph:
		var stackgraph RSStackGraph
		if err := json.Unmarshal(data, &stackgraph); err != nil {
			return err
		}
		rs.StackGraph = &stackgraph
	case RenderNameWordcloud:
		var wordcloud RSWordCloud
		if err := json.Unmarshal(data, &wordcloud); err != nil {
			return err
		}
		rs.WordCloud = &wordcloud
	case RenderNameTable, RenderNameHex, RenderNamePcap, RenderNameRaw, RenderNameText:
		var tabular RSTabular
		if err := json.Unmarshal(data, &tabular); err != nil {
			return err
		}
		rs.Tabular = &tabular
	case RenderNameFdg:
		var fdg RSFdg
		if err := json.Unmarshal(data, &fdg); err != nil {
			return err
		}
		rs.Fdg = &fdg
	default:
		return fmt.Errorf("unknown renderer %s", temp.Renderer)
	}
	return nil
}

type RSChart struct {
	// Value "chart"
	Renderer string
	Channels RSChartChannels
}

type RSChartChannels struct {
	Category string
	Nominal  string
	Temporal string `json:",omitempty"`
}

type RSP2P struct {
	// Value "point2point"
	Renderer string
	Channels RSP2PChannels
}

type RSP2PChannels struct {
	From      string
	To        string
	Magnitude string
	Tooltip   []string
}

type RSNumber struct {
	// Value "numbercard" or "gauge"
	Renderer string
	Channels RSNumberChannels
}

type RSNumberChannels struct {
	Label string
	Value string
	Min   string `json:",omitempty"`
	Max   string `json:",omitempty"`
}

type RSHeatmap struct {
	// Value "heatmap"
	Renderer string
	Channels RSHeatmapChannels
}

type RSHeatmapChannels struct {
	Location  string
	Magnitude string
}

type RSPointmap struct {
	// Value "pointmap"
	Renderer string
	Channels RSPointmapChannels
}

type RSPointmapChannels struct {
	Location string
	Tooltip  []string
}

type RSStackGraph struct {
	// Value "stackgraph"
	Renderer string
	Channels RSStackGraphChannels
}

type RSStackGraphChannels struct {
	Category string
	Nominal  string
	Color    string `json:",omitempty"`
}

type RSWordCloud struct {
	// Value "wordcloud"
	Renderer string
	Channels RSWordCloudChannels
}

type RSWordCloudChannels struct {
	Name      string
	Magnitude string
}

type RSTabular struct {
	// Value "table", "hex", "pcap", "raw", "text"
	Renderer string
	Channels RSTabularChannels
}

type RSTabularChannels struct {
	Columns []string
}

type RSFdg struct {
	// Value "fdg"
	Renderer string
	Channels RSFdgChannels
}

type RSFdgChannels struct {
	Weight string
}

type UploadInfo struct {
	Uploaded  bool
	Time      time.Time //timestamp of when the results were uploaded
	BatchName string    //potential upload batch name
	BatchInfo string    //potential upload batch notes
}

type StatsUpdate struct {
	Stats    *SearchModuleStatsUpdate
	ClientID string
}

type SearchDownloadRequest struct {
	Format    string
	Rows      []RowSelection           `json:",omitempty"`
	Timeframe *SearchDownloadTimeframe `json:",omitempty"`
}

type RowSelection struct {
	Kind string
	// Start and End must be populated if it is a range, but not Index
	Start uint64 `json:",omitempty"`
	End   uint64 `json:",omitempty"`
	// Index must be selected if it is only a single row, but not Start or End
	Index uint64 `json:",omitempty"`
}

// The aliasRowSelection is a type alias to [RowSelection] just to break the MarshalJSON / UnmarshalJSON
// recursion doom loop.
type aliasRowSelection RowSelection

// MarshalJSONTo causes a Marshal to fail if the RowSelection is invalid.
//
// NOTE(rlandau): implemented as MarshalJSONTo instead of MarshalJSON in order to propagate encoder
// options (likely jsoncompat.Opts).
func (rs RowSelection) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := rs.validate(); err != nil {
		return err
	}
	return json.MarshalEncode(enc, aliasRowSelection(rs))
}

// UnmarshalJSONFrom causes an Unmarshal to fail if the incoming RowSelection fails validation.
//
// NOTE(rlandau): implemented as UnmarshalJSONFrom instead of UnmarshalJSON in order to propagate
// decoder options (likely jsoncompat.Opts).
func (rs *RowSelection) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var v aliasRowSelection
	if err := json.UnmarshalDecode(dec, &v); err != nil {
		return err
	}
	if err := RowSelection(v).validate(); err != nil {
		return err
	}
	*rs = RowSelection(v)
	return nil
}

func (rs RowSelection) validate() (err error) {
	switch rs.Kind {
	case "range":
		if rs.Index != 0 {
			err = fmt.Errorf("row selection kind %q must not have index set", rs.Kind)
		}
	case "single":
		if rs.Start != 0 || rs.End != 0 {
			err = fmt.Errorf("row selection kind %q must not have start or end set", rs.Kind)
		}
	default:
		err = fmt.Errorf("unknown row selection kind: %q", rs.Kind)
	}
	return
}

type RowRange struct {
	Kind  string
	Start uint64
	End   uint64
}

type RowSingle struct {
	Kind  string
	Index uint64
}

// SearchDownloadTimeframe limits a download to the entries between Start and End.
type SearchDownloadTimeframe struct {
	End   time.Time
	Start time.Time
}

func (tf *SearchDownloadTimeframe) IsEmpty() bool {
	if tf == nil {
		return true
	}

	return tf.Start.IsZero() && tf.End.IsZero()
}

type SearchDownloadResponse struct {
	DownloadResourceURL string
	EntryCount          uint64
	Expiration          string
	SearchID            string
}

type SearchState struct {
	Attached     bool
	Backgrounded bool
	Saved        bool
	Streaming    bool
	Status       SearchStatus
	Progress     float64
}

func (ss SearchState) String() (r string) {
	r = string(ss.Status)
	if ss.Streaming {
		r = r + "/streaming"
	}
	if ss.Saved {
		r = r + "/saved"
	}
	if ss.Backgrounded {
		r = r + "/backgrounded"
	}
	if ss.Attached {
		r = r + "/attached"
	}
	return
}

type SearchStatus string

const (
	SearchStatusError     SearchStatus = `error`
	SearchStatusCompleted SearchStatus = `completed`
	SearchStatusRunning   SearchStatus = `running`
	SearchStatusPending   SearchStatus = `pending`
)

func (si SearchInfo) StorageSize() int64 {
	return si.StoreSize + si.IndexSize
}

const AllowedMacroChars = "ABCDCEFGHIJKLMNOPQRSTUVWXYZ1234567890_-"

// MacroPatch is the type used to request an update to an existing Macro.
type MacroPatch struct {
	CommonFieldsPatch
	Expansion Optional[string] `json:",omitzero"`
}

// Macro is the type used to Get and Create Macros.
type Macro struct {
	CommonFields
	Expansion string
}

// ToPatch converts m into a MacroPatch with every field set
func (m Macro) ToPatch() MacroPatch {
	return MacroPatch{
		CommonFieldsPatch: m.CommonFields.ToPatch(),
		Expansion:         NewOptional(m.Expansion),
	}
}

// MacroListResponse is what gets returned when you query a list of
// macros.
type MacroListResponse = ListResponse[Macro]

func CheckMacroName(name string) error {
	for _, char := range name {
		if !strings.Contains(AllowedMacroChars, string(char)) {
			return fmt.Errorf("%w: %c (%U)", ErrIllegalMacroCharacter, char, char)
		}
	}
	return nil
}

type SaveSearchPatch struct {
	// Expires is the expiration to save the search with. A value sets the
	// expiration, null means the search never expires, and a missing Expires
	// leaves the current expiration unchanged.
	Expires NullablePatchIn[time.Time] `json:",omitzero"`
	// these are the supported fields in the free form search metadata; these are used by the GUI.
	// A missing Name or Notes leaves the stored one unchanged, and an empty string clears it.
	Name  Optional[string] `json:",omitzero"`
	Notes Optional[string] `json:",omitzero"`
}

// MergeMetadata returns the search metadata with the patch's Name and Notes
// applied to curr. A set field replaces the stored one, an empty string
// removes it, and an unset field leaves it. Other keys in curr are kept.
func (p SaveSearchPatch) MergeMetadata(curr jsontext.Value) jsontext.Value {
	if !p.Name.IsSet() && !p.Notes.IsSet() {
		return curr
	}
	md := map[string]jsontext.Value{}
	if len(curr) > 0 {
		// metadata that is not a JSON object on null cannot hold a name or notes, so it is replaced
		if err := json.Unmarshal(curr, &md); err != nil || md == nil {
			md = map[string]jsontext.Value{}
		}
	}
	if p.Name.IsSet() {
		delete(md, `Name`)
		if v, err := json.Marshal(p.Name.Value()); err == nil && p.Name.Value() != `` {
			md[`Name`] = v
		}
	}
	if p.Notes.IsSet() {
		delete(md, `Notes`)
		if v, err := json.Marshal(p.Notes.Value()); err == nil && p.Notes.Value() != `` {
			md[`Notes`] = v
		}
	}
	if len(md) == 0 {
		return nil
	}
	v, err := json.Marshal(md, json.Deterministic(true))
	if err != nil {
		return curr
	}
	return jsontext.Value(v)
}

// MergeLaunchInfo applies the patch's Expires to li and reports whether the
// expiration changed. Method, Reference, and Started are set at launch, and a
// save does not change them.
func (p SaveSearchPatch) MergeLaunchInfo(li *SearchLaunchInfo) (changed bool) {
	if li == nil {
		return
	}
	// a value sets the expiration, null clears it, and a missing Expires leaves it alone
	before := li.Expires
	p.Expires.Apply(&li.Expires)
	if before.IsNull() != li.Expires.IsNull() {
		return true
	}
	// Nullable.Equal also compares time zones, so compare the instants
	return !before.Value().Equal(li.Expires.Value())
}

type SearchCtrlSetAccessRequest struct {
	OwnerID int32
	Readers ACL
	Writers ACL
}
