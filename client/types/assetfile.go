/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

import "encoding/json"

// AssetFileType names the kind of asset an AssetFile wraps.
type AssetFileType string

const (
	AssetFileTypeActionable      AssetFileType = "actionable"
	AssetFileTypeAgent           AssetFileType = "agent"
	AssetFileTypeAgentSkill      AssetFileType = "agent-skill"
	AssetFileTypeAlert           AssetFileType = "alert"
	AssetFileTypeAutoExtractor   AssetFileType = "auto-extractor"
	AssetFileTypeDashboard       AssetFileType = "dashboard"
	AssetFileTypeFlow            AssetFileType = "flow"
	AssetFileTypeMacro           AssetFileType = "macro"
	AssetFileTypePlaybook        AssetFileType = "playbook"
	AssetFileTypeSavedQuery      AssetFileType = "saved-query"
	AssetFileTypeScheduledScript AssetFileType = "scheduled-script"
	AssetFileTypeScheduledSearch AssetFileType = "scheduled-search"
	AssetFileTypeTemplate        AssetFileType = "template"
	AssetFileTypeToken           AssetFileType = "token"
)

// AssetFile is the portable file format for a single downloaded or uploaded asset.
type AssetFile struct {
	Type    AssetFileType
	Version string
	Asset   json.RawMessage
}
