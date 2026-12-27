// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package dates provides deterministic Chinese and English date/time extraction.
package dates

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	wdCN = map[string]int{
		"一": 0, "二": 1, "三": 2, "四": 3, "五": 4, "六": 5, "日": 6, "天": 6,
	}
	wdEN = map[string]int{
		"mon": 0, "tue": 1, "wed": 2, "thu": 3, "fri": 4, "sat": 5, "sun": 6,
	}
	monEN = map[string]int{
		"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	}

	reRelCN  = regexp.MustCompile(`(大后天|后天|明天|明早|明晚|今天|今晚|今早|今日|明日)`)
	reWeekCN = regexp.MustCompile(`(下下|下|本|这)?\s*(?:周|星期|礼拜)([一二三四五六日天])`)
	reYMD    = regexp.MustCompile(`(20\d{2})[-/.年](\d{1,2})[-/.月](\d{1,2})日?`)
	reMDCN   = regexp.MustCompile(`(\d{1,2})月(\d{1,2})[日号]?`)
	reMDNum  = regexp.MustCompile(`(\d{1,2})[/-](\d{1,2})`)
	reDCN    = regexp.MustCompile(`(\d{1,2})[号日]`)
	reRelEN  = regexp.MustCompile(`(?i)\b(today|tonight|tomorrow)\b`)
	reWeekEN = regexp.MustCompile(`(?i)\b(next\s+)?(mon|tue|wed|thu|fri|sat|sun)[a-z]*\b`)
	reMDEN   = regexp.MustCompile(`(?i)\b(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})\b|\b(\d{1,2})\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\b`)
	reTime   = regexp.MustCompile(`(上午|早上|中午|下午|晚上|今晚|明晚)?\s*(\d{1,2})[:：](\d{2})`)
	reTimeCN = regexp.MustCompile(`(上午|早上|中午|下午|晚上|今晚|明晚)?\s*(\d{1,2})点(半|(\d{1,2})分?)?`)
	reTimeEN = regexp.MustCompile(`(?i)\b(\d{1,2})(?::(\d{2}))?\s*(am|pm)\b`)
)

// FindDatetime extracts the first recognized date (and optional time) from text
// relative to ref. When no time is present it defaults to 23:59 and returns hasTime=false.
func FindDatetime(text string, ref time.Time) (t time.Time, hasTime bool, ok bool) {
	if text == "" {
		return time.Time{}, false, false
	}
	d, found := findDate(text, ref)
	if !found {
		return time.Time{}, false, false
	}
	hour, minute, hasT := findTime(text)
	if hasT {
		return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, ref.Location()), true, true
	}
	return time.Date(d.Year(), d.Month(), d.Day(), 23, 59, 0, 0, ref.Location()), false, true
}

func validDate(year, month, day int, loc *time.Location) (time.Time, bool) {
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, loc)
	if t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return time.Time{}, false
	}
	return t, true
}

func futureDate(ref time.Time, month, day int) (time.Time, bool) {
	d, ok := validDate(ref.Year(), month, day, ref.Location())
	if !ok {
		return time.Time{}, false
	}
	cutoff := time.Date(ref.Year(), ref.Month(), ref.Day(), 0, 0, 0, 0, ref.Location()).AddDate(0, 0, -60)
	if d.Before(cutoff) {
		return validDate(ref.Year()+1, month, day, ref.Location())
	}
	return d, true
}

func pyWeekday(t time.Time) int {
	return (int(t.Weekday()) + 6) % 7 // Monday=0 .. Sunday=6
}

func findDate(text string, ref time.Time) (time.Time, bool) {
	loc := ref.Location()
	base := time.Date(ref.Year(), ref.Month(), ref.Day(), 0, 0, 0, 0, loc)
	if m := reYMD.FindStringSubmatch(text); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		dy, _ := strconv.Atoi(m[3])
		if d, ok := validDate(y, mo, dy, loc); ok {
			return d, true
		}
	}
	if m := reMDCN.FindStringSubmatch(text); m != nil {
		mo, _ := strconv.Atoi(m[1])
		dy, _ := strconv.Atoi(m[2])
		if d, ok := futureDate(ref, mo, dy); ok {
			return d, true
		}
	}
	if m := reRelCN.FindStringSubmatch(text); m != nil {
		off := 0
		switch {
		case m[1] == "大后天":
			off = 3
		case m[1] == "后天":
			off = 2
		case strings.HasPrefix(m[1], "明"):
			off = 1
		}
		return base.AddDate(0, 0, off), true
	}
	if m := reWeekCN.FindStringSubmatch(text); m != nil {
		target := wdCN[m[2]]
		pre := m[1]
		var days int
		if pre == "下" || pre == "下下" {
			days = (7 - pyWeekday(ref)) + target
			if pre == "下下" {
				days += 7
			}
		} else {
			days = (target - pyWeekday(ref) + 7) % 7
		}
		return base.AddDate(0, 0, days), true
	}
	if m := reRelEN.FindStringSubmatch(text); m != nil {
		off := 0
		if strings.EqualFold(m[1], "tomorrow") {
			off = 1
		}
		return base.AddDate(0, 0, off), true
	}
	if m := reMDEN.FindStringSubmatch(text); m != nil {
		monStr, dayStr := m[1], m[2]
		if monStr == "" {
			monStr, dayStr = m[4], m[3]
		}
		mo := monEN[strings.ToLower(monStr[:3])]
		dy, _ := strconv.Atoi(dayStr)
		if d, ok := futureDate(ref, mo, dy); ok {
			return d, true
		}
	}
	if m := reWeekEN.FindStringSubmatch(text); m != nil {
		target := wdEN[strings.ToLower(m[2][:3])]
		days := (target - pyWeekday(ref) + 7) % 7
		if m[1] != "" {
			days += 7
		}
		return base.AddDate(0, 0, days), true
	}
	if mo, dy, ok := findMDNum(text); ok {
		if d, ok := futureDate(ref, mo, dy); ok {
			return d, true
		}
	}
	if dy, ok := findDCN(text); ok {
		if dy >= 1 && dy <= 31 {
			d, valid := validDate(base.Year(), int(base.Month()), dy, loc)
			if !valid {
				return time.Time{}, false
			}
			if d.Before(base) {
				nextMonth := time.Date(base.Year(), base.Month()+1, 1, 0, 0, 0, 0, loc)
				d, valid = validDate(nextMonth.Year(), int(nextMonth.Month()), dy, loc)
				if !valid {
					return time.Time{}, false
				}
			}
			return d, true
		}
	}
	return time.Time{}, false
}

// findMDNum mirrors (?<![\d.:/-])(\d{1,2})[/-](\d{1,2})(?![\d/-]).
func findMDNum(text string) (int, int, bool) {
	for _, idx := range reMDNum.FindAllStringSubmatchIndex(text, -1) {
		start, end := idx[0], idx[1]
		if start > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:start])
			if (prev >= '0' && prev <= '9') || prev == '.' || prev == ':' || prev == '/' || prev == '-' {
				continue
			}
		}
		if end < len(text) {
			next, _ := utf8.DecodeRuneInString(text[end:])
			if (next >= '0' && next <= '9') || next == '/' || next == '-' {
				continue
			}
		}
		mo, _ := strconv.Atoi(text[idx[2]:idx[3]])
		dy, _ := strconv.Atoi(text[idx[4]:idx[5]])
		if mo >= 1 && mo <= 12 && dy >= 1 && dy <= 31 {
			return mo, dy, true
		}
	}
	return 0, 0, false
}

// findDCN mirrors (?<![\d月])(\d{1,2})[号日](?!期).
func findDCN(text string) (int, bool) {
	for _, idx := range reDCN.FindAllStringSubmatchIndex(text, -1) {
		start, end := idx[0], idx[1]
		if start > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:start])
			if (prev >= '0' && prev <= '9') || prev == '月' {
				continue
			}
		}
		if end < len(text) {
			next, _ := utf8.DecodeRuneInString(text[end:])
			if next == '期' {
				continue
			}
		}
		dy, _ := strconv.Atoi(text[idx[2]:idx[3]])
		return dy, true
	}
	return 0, false
}

func findTime(text string) (hour, minute int, ok bool) {
	// Check explicit am/pm before bare HH:MM so "8:30 pm" / "2:00pm" keep PM.
	if m := reTimeEN.FindStringSubmatch(text); m != nil {
		h, _ := strconv.Atoi(m[1])
		h %= 12
		mi := 0
		if m[2] != "" {
			mi, _ = strconv.Atoi(m[2])
		}
		if strings.EqualFold(m[3], "pm") {
			h += 12
		}
		if h >= 0 && h <= 23 && mi >= 0 && mi <= 59 {
			return h, mi, true
		}
	}
	if m := reTime.FindStringSubmatch(text); m != nil {
		h, _ := strconv.Atoi(m[2])
		mi, _ := strconv.Atoi(m[3])
		h = adjustPeriodCN(m[1], h)
		if h >= 0 && h <= 23 && mi >= 0 && mi <= 59 {
			return h, mi, true
		}
	}
	if m := reTimeCN.FindStringSubmatch(text); m != nil {
		h, _ := strconv.Atoi(m[2])
		mi := 0
		if m[3] == "半" {
			mi = 30
		} else if m[4] != "" {
			mi, _ = strconv.Atoi(m[4])
		}
		h = adjustPeriodCN(m[1], h)
		if h >= 0 && h <= 23 && mi >= 0 && mi <= 59 {
			return h, mi, true
		}
	}
	return 0, 0, false
}

func adjustPeriodCN(period string, h int) int {
	switch period {
	case "下午", "晚上", "今晚", "明晚":
		if h < 12 {
			return h + 12
		}
	case "中午":
		if h < 6 {
			return h + 12
		}
	}
	return h
}
