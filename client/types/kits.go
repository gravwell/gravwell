/*************************************************************************
 * Copyright 2021 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	kitIdBase    string = `io.gravwell.user.`
	kitIdRandLen int    = 8
)

var (
	ErrInvalidType = errors.New("invalid KitItem Type")
	ErrInvalidName = errors.New("invalid KitItem Name")
	ErrInvalidId   = errors.New("invalid KitItem ID")
)

// KitConfigMacroCreate is used to create new config macros via KitBuildRequest.
type KitConfigMacroCreate struct {
	MacroName    string // The name of the macro which will be created
	Description  string // a verbose description of what this *does*
	DefaultValue string // Should be defined at kit creation time
	Type         string // defaults to "STRING"
}

type KitConfigMacro struct {
	KitConfigMacroCreate

	Value         string // Set by the UI when preparing for installation
	InstalledByID string // if the macro already exists, the ID of the kit that installed it
}

// KitInstallConfig represents rules, labels, and other installation-time configuration options.
type KitInstallConfig struct {
	OverwriteExisting     bool `json:",omitempty"`
	AllowUnsigned         bool `json:",omitempty"`
	InstallationReaders   ACL
	InstallationWriters   ACL
	Labels                []string `json:",omitempty"` // labels applied to each *item*
	KitLabels             []string `json:",omitempty"` // labels applied to the *kit* itself
	ConfigMacros          []KitConfigMacro
	AutomationDeployRules map[string]AutomationDeployConfig // overrides for defaults
}

// KitModifyConfig is the set of options that can be changed on an installed kit.
type KitModifyConfig struct {
	Readers   Optional[ACL]      `json:",omitzero"` // replace the readers of each asset
	Writers   Optional[ACL]      `json:",omitzero"` // replace the writers of each asset
	Labels    Optional[[]string] `json:",omitzero"` // labels applied to each *item*
	KitLabels Optional[[]string] `json:",omitzero"` // labels applied to the *kit* itself
}

// KitInstallRequest asks the webserver to install a staged kit.
// The webserver queues the install and returns an install ID for polling its status.
type KitInstallRequest struct {
	ID     string           // ID of the staged kit (KitState.ID), not its KitID
	Config KitInstallConfig // install-time options
}

// KitItem implements the generic container for each item in a kit (dashboard, query, etc)
type KitItem struct {
	Name        string // User-friendly
	Description string
	Type        KitAssetType
	ID          string // Unique
	Hash        string

	// The fields below may be set depending on the type. Fields which do
	// not apply to an item's type hold their zero value.
	DefaultDeploymentRules AutomationDeployConfig // set by automations (scripts, scheduled searches, flows)
	Tags                   []string               // set by AXes
	LicenseText            string                 // used for the License type

	// The fields below describe the item's contents, so that a staged kit
	// can be previewed without reading its items. The kit builder fills them
	// in from the packed item (see kits.FillItemDetails), and the webserver
	// refuses to install an item that does not match them.
	Module      string      // AX: the extraction module
	Size        uint64      // file, resource: size of the contents in bytes
	ContentType string      // file, resource: MIME type of the contents
	Expansion   string      // macro: the macro's expansion
	Schedule    string      // scheduled search, scheduled script, flow: cron schedule
	Duration    int64       // scheduled search: how many seconds back to search (negative)
	Search      *Searchable // scheduled search: the search to run; nil for every other type
}

func (ki KitItem) Validate() error {
	if ki.Name == "" {
		return ErrInvalidName
	} else if ki.ID == "" {
		return ErrInvalidId
	}
	if !ki.Type.Valid() {
		return ErrInvalidType
	}
	return nil
}

func (ki KitItem) String() (r string) {
	r = fmt.Sprintf("%s %s %s", ki.ID, ki.Type, ki.Name)
	if v := ki.Description; len(v) != 0 {
		r += ` ` + v
	}
	return
}

// Filename returns a suitable filename for the item. Items are keyed by ID
// (which is unique), not by their user-friendly name, so that a kit may
// contain multiple items of the same type sharing a name.
func (ki KitItem) Filename() string {
	return ki.ID + `.` + string(ki.Type)
}

// ModifiedKitItem is wraps a KitItem with additional information regarding the
// kit's version and origin.
type ModifiedKitItem struct {
	KitItem
	KitID      string
	KitVersion int
	KitName    string
	Diff       map[string]KitModifiedContents
}

// KitModifiedContents shows the original (kit-installed) and current
// (presumably user-modified) values of a single field in a kit asset
// which has been detected as modified.
type KitModifiedContents struct {
	Original any
	Modified any
}

// KitState is the data type that is actually stored in the registry
type KitState struct {
	CommonFields

	KitFileHash string // The hash of the kit file itself, which we store for later reference

	KitID                string // e.g. "io.gravwell.foo"
	KitVersion           int
	Readme               string
	Icon                 string //use for icon when in the context of a kit
	Banner               string //use for banner in a kit
	Cover                string //use for cover image on a kit
	Signed               bool
	MinVersion           CanonicalVersion
	MaxVersion           CanonicalVersion
	Items                []KitItem
	RequiredDependencies []KitMetadata   // the missing dependencies at staging time, and what they need in turn, in install order
	Dependencies         []KitDependency // all direct dependencies from the manifest, installed or not; filter on Dependencies.KitID to find a kit's dependents
	ConfigMacros         []KitConfigMacro

	// These fields are only set once the kit is actually installed, not just staged
	Installed           bool             //true means everything was pushed in, false means it is JUST staged
	InstallationTime    time.Time        // the time at which this kit was installed
	InstallationVersion CanonicalVersion // the Gravwell version in use when this kit was installed

	// Items below are set during staging and can be ignored if Installed == true
	ModifiedItems    []ModifiedKitItem // Items which were installed by a previous version of the kit and have been modified by the user
	ConflictingItems []KitItem         // items which will overwrite a user-created object
}

type KitStateListResponse = ListResponse[KitState]

type KitEmbeddedItem struct {
	KitItem
	Content []byte //the actual contents of the item e.g. a license
}

// KitBuildInput is used to request a kit be built.
// The webserver stores it as a KitBuildRequest under the ID of the built kit.
type KitBuildInput struct {
	Name       string // the kit's name
	KitID      string
	Readme     string
	KitVersion int

	Description Optional[string] `json:",omitzero"` // the kit's description

	MinVersion            CanonicalVersion                  `json:",omitzero"` // defaults to 6.0.0
	MaxVersion            Optional[CanonicalVersion]        `json:",omitzero"`
	Dashboards            []string                          `json:",omitempty"`
	Templates             []string                          `json:",omitempty"`
	Actionables           []string                          `json:",omitempty"`
	Resources             []string                          `json:",omitempty"`
	ScheduledSearches     []string                          `json:",omitempty"`
	ScheduledScripts      []string                          `json:",omitempty"`
	Flows                 []string                          `json:",omitempty"`
	Macros                []string                          `json:",omitempty"`
	Extractors            []string                          `json:",omitempty"`
	Files                 []string                          `json:",omitempty"`
	SavedQueries          []string                          `json:",omitempty"`
	Playbooks             []string                          `json:",omitempty"`
	Alerts                []string                          `json:",omitempty"`
	Agents                []string                          `json:",omitempty"`
	AgentSkills           []string                          `json:",omitempty"`
	EmbeddedItems         []KitEmbeddedItem                 `json:",omitempty"`
	Icon                  Optional[string]                  `json:",omitzero"`
	Banner                Optional[string]                  `json:",omitzero"`
	Cover                 Optional[string]                  `json:",omitzero"`
	Dependencies          []KitDependency                   `json:",omitempty"`
	ConfigMacros          []KitConfigMacroCreate            `json:",omitempty"`
	AutomationDeployRules map[string]AutomationDeployConfig `json:",omitempty"`
}

// KitBuildRequest is the stored record of a kit build.
// Its ID is also the ID used to download the built kit.
// It is never shared or labeled (Readers, Writers, and Labels are always empty);
// its owner is the user who built the kit.
type KitBuildRequest struct {
	CommonFields
	KitID                 string
	Readme                string
	KitVersion            int
	MinVersion            CanonicalVersion
	MaxVersion            CanonicalVersion
	Dashboards            []string
	Templates             []string
	Actionables           []string
	Resources             []string
	ScheduledSearches     []string
	ScheduledScripts      []string
	Flows                 []string
	Macros                []string
	Extractors            []string
	Files                 []string
	SavedQueries          []string
	Playbooks             []string
	Alerts                []string
	Agents                []string
	AgentSkills           []string
	EmbeddedItems         []KitEmbeddedItem
	Icon                  string
	Banner                string
	Cover                 string
	Dependencies          []KitDependency
	ConfigMacros          []KitConfigMacroCreate
	AutomationDeployRules map[string]AutomationDeployConfig
}

type KitBuildRequestListResponse = ListResponse[KitBuildRequest]

func (ps *KitState) UpdateItem(name string, tp KitAssetType, id string) error {
	for i := range ps.Items {
		if ps.Items[i].Name == name && ps.Items[i].Type == tp {
			ps.Items[i].ID = id
			return nil
		}
	}
	return errors.New("not found")
}

func (ps *KitState) AddItem(itm KitItem) error {
	for i := range ps.Items {
		if ps.Items[i].Name == itm.Name && ps.Items[i].Type == itm.Type {
			return errors.New("already exists")
		}
	}
	ps.Items = append(ps.Items, itm)
	return nil
}

func (ps *KitState) GetItem(name string, tp KitAssetType) (KitItem, error) {
	for i := range ps.Items {
		if ps.Items[i].Name == name && ps.Items[i].Type == tp {
			return ps.Items[i], nil
		}
	}
	return KitItem{}, errors.New("not found")
}

func (ps *KitState) RemoveItem(name string, tp KitAssetType) error {
	for i := range ps.Items {
		if ps.Items[i].Name == name && ps.Items[i].Type == tp {
			ps.Items = append(ps.Items[:i], ps.Items[i+1:]...)
			return nil
		}
	}
	return errors.New("not found")
}

func (kbi *KitBuildInput) validateReferencedFile(val, name string) error {
	if !slices.Contains(kbi.Files, val) {
		return fmt.Errorf("The %s file ID %s is not included in the kit", name, val)
	}
	return nil
}

// Validate checks the kbi's inputs, erroring on bad user input and defaulting some missing fields.
//
// NOTE: Checks are performed locally; does not check the validity of IDs
func (kbi *KitBuildInput) Validate() error {
	if kbi.KitID = strings.TrimSpace(kbi.KitID); len(kbi.KitID) == 0 {
		return errors.New("empty KitID")
	}
	if !isLetterNumberPeriod(kbi.KitID) {
		return errors.New("invalid KitID")
	}
	if kbi.Name = strings.TrimSpace(kbi.Name); len(kbi.Name) == 0 {
		return errors.New("empty Name")
	}
	// if min version is not set, default it to 6.0
	if !kbi.MinVersion.Enabled() {
		kbi.MinVersion = CanonicalVersion{Major: 6}
	} else if kbi.MinVersion.Major < 6 {
		// if it's set but too old, error
		return errors.New("MinVersion on newly-built kits must now exceed 6.0.0")
	}
	if kbi.MaxVersion.Value().Enabled() && kbi.MinVersion.Compare(kbi.MaxVersion.Value()) < 0 {
		return errors.New("MaxVersion must exceed MinVersion")
	}
	if slices.Contains(kbi.Dashboards, "") {
		return errors.New("empty dashboard ID")
	}
	for i := range kbi.Resources {
		kbi.Resources[i] = strings.TrimSpace(kbi.Resources[i]) //clean it
	}
	if slices.Contains(kbi.ScheduledSearches, "") {
		return fmt.Errorf("empty scheduled search ID")
	}
	if slices.Contains(kbi.ScheduledScripts, "") {
		return fmt.Errorf("empty scheduled script ID")
	}
	if slices.Contains(kbi.Flows, "") {
		return fmt.Errorf("empty flow ID")
	}
	if slices.Contains(kbi.Macros, "") {
		return errors.New("invalid macro ID")
	}
	if slices.Contains(kbi.Templates, "") {
		return errors.New("invalid template ID")
	}
	if slices.Contains(kbi.Actionables, "") {
		return errors.New("invalid actionable ID")
	}
	if slices.Contains(kbi.Files, "") {
		return errors.New("invalid file ID")
	}
	if slices.Contains(kbi.Playbooks, "") {
		return errors.New("empty playbook ID")
	}
	if slices.Contains(kbi.Alerts, "") {
		return errors.New("empty alert ID")
	}
	if slices.Contains(kbi.Agents, "") {
		return errors.New("empty agent ID")
	}
	if slices.Contains(kbi.AgentSkills, "") {
		return errors.New("empty agent skill ID")
	}

	if kbi.Icon.Value() != `` {
		if err := kbi.validateReferencedFile(kbi.Icon.Value(), `Icon`); err != nil {
			return err
		}
	}
	if kbi.Banner.Value() != `` {
		if err := kbi.validateReferencedFile(kbi.Banner.Value(), `Banner`); err != nil {
			return err
		}
	}
	if kbi.Cover.Value() != `` {
		if err := kbi.validateReferencedFile(kbi.Cover.Value(), `Cover`); err != nil {
			return err
		}
	}
	idMp := map[KitDependency]es{}
	for _, dp := range kbi.Dependencies {
		if _, ok := idMp[dp]; ok {
			return fmt.Errorf("dependency %s %d is duplicated", dp.KitID, dp.MinVersion)
		}
		idMp[dp] = empty
	}

	for _, emb := range kbi.EmbeddedItems {
		if len(emb.Name) == 0 {
			return errors.New("missing name on embedded item")
		} else if len(emb.Type) == 0 {
			return errors.New("embedded item must have a type")
		} else if len(emb.Content) == 0 {
			return errors.New("embedded content items must not be empty")
		}
	}

	kitItemCount := len(kbi.Dashboards) + len(kbi.Templates) + len(kbi.Actionables) + len(kbi.Resources) + len(kbi.ScheduledSearches) + len(kbi.ScheduledScripts) + len(kbi.Flows) + len(kbi.Macros) + len(kbi.Extractors) + len(kbi.Files) + len(kbi.SavedQueries) + len(kbi.Playbooks) + len(kbi.Alerts) + len(kbi.Agents) + len(kbi.AgentSkills)
	if kitItemCount == 0 {
		return errors.New("build request does not contain any items")
	}
	return nil
}

func isLetterNumberPeriod(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '.' {
			return false
		}
	}
	return true
}

func randKitId() string {
	var letterRunes = []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ01234567890")
	b := make([]rune, kitIdRandLen)
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	for i := range b {
		b[i] = letterRunes[r.Intn(len(letterRunes))]
	}
	return kitIdBase + string(b)
}

// KitDependency declares a series of kits and minimum version requirements
type KitDependency struct {
	KitID      string
	MinVersion int
}

// KitMetadata is a struct that is primarily served by the
// kit server, we use this to record info about a kit so the GUI
// and hint to users what kits they should install.
type KitMetadata struct {
	KitID       string // e.g. "io.gravwell.foo"
	Name        string
	Description string
	ID          string // Identifies a specific build of the kit, makes it easy to download
	Version     int
	Readme      string
	Signed      bool
	MinVersion  CanonicalVersion
	MaxVersion  CanonicalVersion
	Size        int64
	Created     time.Time
	Ingesters   []string //ingesters associated with the kit
	// What version of this kit is currently installed. Null if the kit is not installed.
	InstalledVersion Nullable[int32]
	Tags             []string //tags associated with the kit
	Assets           []KitMetadataAsset
	Dependencies     []KitDependency
	Items            []KitItem
	ConfigMacros     []KitConfigMacro
}

// KitMetadataAsset stores items that might be associated with kits when hosting them
// we use these to enable pinning additional stuff to a kit.
type KitMetadataAsset struct {
	Type     string
	Source   string //URL
	Legend   string //some description about the asset
	Featured bool   //should be an image, will be used for cover image
	Banner   bool   //should be an image, will be used for upper banner image
}

func (kma KitMetadataAsset) String() (s string) {
	if kma.Featured {
		s = `* `
	}
	s += fmt.Sprintf("%s (%s) %s", kma.Type, kma.Source, kma.Legend)
	return
}

// RemoteKitListResponse is the response to /api/list/remote-kits.
//
// TotalCount is the exact number of kits that matched, before Limit was applied.
// Paging is not supported (Cursor* and Offset are unused);
// if len(Results) < TotalCount, refine the query.
//
// InstalledVersion is set on every installed kit in Results, regardless of Filters.
type RemoteKitListResponse struct {
	BaseListResponse
	Results []KitMetadata
}

// Limits on RemoteKitListQueryOptions.Limit.
const (
	RemoteKitListLimitDefault = 100  // used if Limit is unset
	RemoteKitListLimitMax     = 1000 // Limit may not exceed this
)

// RemoteKitFilterInstalled is the only Filter Key supported by RemoteKitListQueryOptions.
// It accepts "true" and "false".
const RemoteKitFilterInstalled = "Installed"

// RemoteKitListQueryOptions is the subset of QueryOptions supported by /api/list/remote-kits.
//
// Their behavior mirrors QueryOptions as closely as is practical.
type RemoteKitListQueryOptions struct {
	// Filters on fields of remote kits.
	// Only {"Installed" "=" "true"||"false"} is supported.
	Filters []Filter

	// Limit is the max number of kits to return.
	// Defaults to RemoteKitListLimitDefault if unset; may not exceed RemoteKitListLimitMax.
	Limit int32

	// Search filters on Name and Description for a case-insensitive substring match.
	Search string
}

type InstallStatus struct {
	Owner       int32
	Done        bool
	itemCount   int
	itemsDone   int
	Percentage  float64
	CurrentStep string
	Error       string
	Log         string
	InstallID   int32
	Updated     time.Time
}

func NewInstallStatus(itemcount int, installID int32, uid int32) *InstallStatus {
	return &InstallStatus{itemCount: itemcount, Updated: time.Now(), InstallID: installID, Owner: uid}
}

func (i *InstallStatus) SetDone() {
	i.Updated = time.Now()
	i.Done = true
}

func (i *InstallStatus) ItemDone() {
	i.Updated = time.Now()
	if i.itemsDone < i.itemCount {
		i.itemsDone++
	}
	i.Percentage = float64(i.itemsDone) / float64(i.itemCount)
}

func (i *InstallStatus) UpdateCurrentStep(step string) {
	i.Updated = time.Now()
	i.CurrentStep = step
	i.Log = fmt.Sprintf("%v\n%v", i.Log, step)
}

func (i *InstallStatus) SetError(err error) {
	i.Updated = time.Now()
	i.Log = fmt.Sprintf("%v\n%v", i.Log, err)
	i.Error = err.Error()
	i.Done = true
}

type KitItemStatus struct {
	Item  KitItem
	Error string
}

type KitModifyReport struct {
	Statuses []KitItemStatus
	WasError bool
}
