// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package clock provides minimal wall-clock and fixed-timezone helpers.
package clock

import (
	"fmt"
	"time"
)

var fixedZones = func() [27]*time.Location {
	var zones [27]*time.Location
	for h := -12; h <= 14; h++ {
		zones[h+12] = time.FixedZone(formatOffset(h), h*3600)
	}
	return zones
}()

func formatOffset(offsetHours int) string {
	if offsetHours == 0 {
		return "UTC"
	}
	if offsetHours > 0 {
		return fmt.Sprintf("UTC+%d", offsetHours)
	}
	return fmt.Sprintf("UTC%d", offsetHours)
}

// Now returns the current wall-clock time in UTC.
func Now() time.Time {
	return time.Now().UTC()
}

// NowUnix returns the current Unix timestamp in seconds.
func NowUnix() int64 {
	return time.Now().Unix()
}

// FixedLocation returns a fixed-offset time.Location for offsetHours from UTC.
func FixedLocation(offsetHours int) *time.Location {
	if offsetHours >= -12 && offsetHours <= 14 {
		return fixedZones[offsetHours+12]
	}
	return time.FixedZone(formatOffset(offsetHours), offsetHours*3600)
}

// LocalNow returns the current time in the fixed-offset timezone.
func LocalNow(offsetHours int) time.Time {
	return time.Now().In(FixedLocation(offsetHours))
}

// StartOfDay returns 00:00:00 of ref's calendar day in the fixed-offset timezone.
func StartOfDay(ref time.Time, offsetHours int) time.Time {
	loc := FixedLocation(offsetHours)
	local := ref.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
}
