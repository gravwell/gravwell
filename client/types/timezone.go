/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package types

// TimeZoneList is the list of IANA time zone names that the backend accepts:
// every Zone and Link name in its tz database except Factory, sorted. A
// timeframe's Timezone must be one of these names.
type TimeZoneList struct {
	Names []string
}
