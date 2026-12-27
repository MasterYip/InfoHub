// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package dates

import (
	"testing"
	"time"
)

func TestFindDatetime(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	// Wednesday, Oct 28, 2026 10:00 +08:00
	ref := time.Date(2026, 10, 28, 10, 0, 0, 0, loc)

	cases := []struct {
		name    string
		text    string
		wantOK  bool
		hasTime bool
		want    time.Time
	}{
		{"empty", "", false, false, time.Time{}},
		{"no date", "hello world 下午3点", false, false, time.Time{}},
		{"cn today no time", "今天交作业", true, false, time.Date(2026, 10, 28, 23, 59, 0, 0, loc)},
		{"cn tomorrow morning", "明早9点开会", true, true, time.Date(2026, 10, 29, 9, 0, 0, 0, loc)},
		{"cn tomorrow evening", "明晚8点半组会", true, true, time.Date(2026, 10, 29, 20, 30, 0, 0, loc)},
		{"cn after tomorrow", "后天下午3点答辩", true, true, time.Date(2026, 10, 30, 15, 0, 0, 0, loc)},
		{"cn 3 days", "大后天提交", true, false, time.Date(2026, 10, 31, 23, 59, 0, 0, loc)},
		{"cn next monday", "下周一14:30汇报", true, true, time.Date(2026, 11, 2, 14, 30, 0, 0, loc)},
		{"cn next next friday", "下下周五", true, false, time.Date(2026, 11, 13, 23, 59, 0, 0, loc)},
		{"cn md", "10月30日下午2点15分", true, true, time.Date(2026, 10, 30, 14, 15, 0, 0, loc)},
		{"cn day rollover", "15号截止", true, false, time.Date(2026, 11, 15, 23, 59, 0, 0, loc)},
		{"cn ignore riqi", "30日期限", false, false, time.Time{}},
		{"ymd", "2026-11-05 16:00", true, true, time.Date(2026, 11, 5, 16, 0, 0, 0, loc)},
		{"md slash", "11/12 9:05", true, true, time.Date(2026, 11, 12, 9, 5, 0, 0, loc)},
		{"ignore version", "v1.2/3 release", false, false, time.Time{}},
		{"en today pm", "due today 5pm", true, true, time.Date(2026, 10, 28, 17, 0, 0, 0, loc)},
		{"en tonight", "call tonight at 8:30 pm", true, true, time.Date(2026, 10, 28, 20, 30, 0, 0, loc)},
		{"en tomorrow am", "tomorrow 9:15am standup", true, true, time.Date(2026, 10, 29, 9, 15, 0, 0, loc)},
		{"en next friday", "next Friday 3pm", true, true, time.Date(2026, 11, 6, 15, 0, 0, 0, loc)},
		{"en oct 30", "deadline Oct 30", true, false, time.Date(2026, 10, 30, 23, 59, 0, 0, loc)},
		{"en 30 oct", "talk on 30 Oct 2:00pm", true, true, time.Date(2026, 10, 30, 14, 0, 0, 0, loc)},
		{"invalid feb 30", "2026-02-30", false, false, time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, hasTime, ok := FindDatetime(tc.text, ref)
			if ok != tc.wantOK || hasTime != tc.hasTime {
				t.Fatalf("FindDatetime(%q) = (%v, %v, %v), want (%v, %v, %v)",
					tc.text, got, hasTime, ok, tc.want, tc.hasTime, tc.wantOK)
			}
			if ok && !got.Equal(tc.want) {
				t.Fatalf("FindDatetime(%q) time = %v, want %v", tc.text, got, tc.want)
			}
		})
	}

	// Year rollover: "1月5日" said in December means next year.
	decRef := time.Date(2026, 12, 20, 12, 0, 0, 0, loc)
	got, _, ok := FindDatetime("1月5日截止", decRef)
	if !ok || got.Year() != 2027 || got.Month() != time.January || got.Day() != 5 {
		t.Fatalf("year rollover failed: got=%v ok=%v", got, ok)
	}
}
