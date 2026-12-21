package notify

import (
	"testing"
	"time"
)

// quietCase is a moment and what the quiet hours make of it.
type quietCase struct {
	at    time.Time
	held  bool
	until time.Time
}

func checkQuiet(t *testing.T, from, to, tz string, cases []quietCase) {
	t.Helper()
	for _, tc := range cases {
		held, until := Quiet(from, to, tz, tc.at)
		if held != tc.held || !until.Equal(tc.until) {
			t.Errorf("%s-%s %s at %s: held %v until %s, want %v until %s", from, to, tz, tc.at.UTC().Format(time.RFC3339),
				held, until.UTC().Format(time.RFC3339), tc.held, tc.until.UTC().Format(time.RFC3339))
		}
	}
}

func utc(text string) time.Time {
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		panic(err)
	}
	return at
}

// TestQuietHoursCrossMidnight: 22:00 to 07:00 holds the evening until the
// next morning and the small hours until the same morning; from is in the
// window, to is not.
func TestQuietHoursCrossMidnight(t *testing.T) {
	checkQuiet(t, "22:00", "07:00", "UTC", []quietCase{
		{utc("2026-12-21T21:59:59Z"), false, time.Time{}},
		{utc("2026-12-21T22:00:00Z"), true, utc("2026-12-22T07:00:00Z")},
		{utc("2026-12-21T23:30:00Z"), true, utc("2026-12-22T07:00:00Z")},
		{utc("2026-12-22T00:00:00Z"), true, utc("2026-12-22T07:00:00Z")},
		{utc("2026-12-22T06:59:00Z"), true, utc("2026-12-22T07:00:00Z")},
		{utc("2026-12-22T07:00:00Z"), false, time.Time{}},
		{utc("2026-12-22T12:00:00Z"), false, time.Time{}},
		// the last night of a year
		{utc("2026-12-31T23:00:00Z"), true, utc("2027-01-01T07:00:00Z")},
	})
	// a window within one day
	checkQuiet(t, "12:30", "13:15", "", []quietCase{
		{utc("2026-12-21T12:29:00Z"), false, time.Time{}},
		{utc("2026-12-21T12:30:00Z"), true, utc("2026-12-21T13:15:00Z")},
		{utc("2026-12-21T13:15:00Z"), false, time.Time{}},
	})
}

// TestQuietHoursFollowTheClockAcrossDaylightSavingTime: in Europe/Prague
// the night of 2026-03-29 has 8 hours from 22:00 to 07:00, that of
// 2026-10-25 10 hours; the window ends at 07:00 on the clock both times.
func TestQuietHoursFollowTheClockAcrossDaylightSavingTime(t *testing.T) {
	checkQuiet(t, "22:00", "07:00", "Europe/Prague", []quietCase{
		// spring: 22:00 CET is 21:00 UTC, 07:00 CEST 05:00 UTC
		{utc("2026-03-28T20:59:00Z"), false, time.Time{}},
		{utc("2026-03-28T21:00:00Z"), true, utc("2026-03-29T05:00:00Z")},
		{utc("2026-03-29T00:59:00Z"), true, utc("2026-03-29T05:00:00Z")},
		{utc("2026-03-29T01:00:00Z"), true, utc("2026-03-29T05:00:00Z")},
		{utc("2026-03-29T04:59:00Z"), true, utc("2026-03-29T05:00:00Z")},
		{utc("2026-03-29T05:00:00Z"), false, time.Time{}},
		{utc("2026-03-29T05:30:00Z"), false, time.Time{}},
		// that evening, 22:00 CEST is 20:00 UTC
		{utc("2026-03-29T19:59:00Z"), false, time.Time{}},
		{utc("2026-03-29T20:00:00Z"), true, utc("2026-03-30T05:00:00Z")},
		// autumn: 22:00 CEST is 20:00 UTC, 07:00 CET 06:00 UTC
		{utc("2026-10-24T19:59:00Z"), false, time.Time{}},
		{utc("2026-10-24T20:00:00Z"), true, utc("2026-10-25T06:00:00Z")},
		{utc("2026-10-25T00:30:00Z"), true, utc("2026-10-25T06:00:00Z")},
		{utc("2026-10-25T01:30:00Z"), true, utc("2026-10-25T06:00:00Z")},
		{utc("2026-10-25T05:30:00Z"), true, utc("2026-10-25T06:00:00Z")},
		{utc("2026-10-25T06:00:00Z"), false, time.Time{}},
		// that evening, 22:00 CET is 21:00 UTC
		{utc("2026-10-25T20:30:00Z"), false, time.Time{}},
		{utc("2026-10-25T21:00:00Z"), true, utc("2026-10-26T06:00:00Z")},
	})
	// a window that ends in the hour that spring skips keeps its length:
	// 01:00 CET to the 02:30 that does not exist is 00:00 to 01:30 UTC
	checkQuiet(t, "01:00", "02:30", "Europe/Prague", []quietCase{
		{utc("2026-03-28T23:59:00Z"), false, time.Time{}},
		{utc("2026-03-29T00:00:00Z"), true, utc("2026-03-29T01:30:00Z")},
		{utc("2026-03-29T00:59:00Z"), true, utc("2026-03-29T01:30:00Z")},
		{utc("2026-03-29T01:30:00Z"), false, time.Time{}},
	})
}

// TestNoQuietHours: empty, equal or malformed bounds are none; a zone
// that does not load is UTC.
func TestNoQuietHours(t *testing.T) {
	at := utc("2026-12-21T23:00:00Z")
	for _, bounds := range [][2]string{{"", ""}, {"22:00", ""}, {"", "07:00"}, {"22:00", "22:00"}, {"24:00", "07:00"}, {"22:60", "07:00"}, {"2200", "0700"}, {"22:0a", "07:00"}} {
		if held, until := Quiet(bounds[0], bounds[1], "Europe/Prague", at); held || !until.IsZero() {
			t.Errorf("%q: held until %v", bounds, until)
		}
	}
	if held, until := Quiet("22:00", "07:00", "Mars/Olympus", at); !held || !until.Equal(utc("2026-12-22T07:00:00Z")) {
		t.Errorf("an unknown zone: %v %v", held, until)
	}
}
