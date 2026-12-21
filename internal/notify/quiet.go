package notify

import (
	"time"
	// A panel binary outside the image has no zone files, and quiet hours
	// are in the channel's zone.
	_ "time/tzdata"
)

// Quiet tells whether at falls in a channel's quiet hours, from from to to
// ("HH:MM", from inclusive) in the IANA zone tz, and when they end. A window
// may cross midnight. It is reckoned in wall-clock time, by time.Date for
// the day of at and the one before, so a change of daylight saving time
// moves it with the clock: 22:00 to 07:00 is 22:00 to 07:00 on the clock,
// though the night has 8 or 10 hours. Both empty, either malformed, or
// equal, is no quiet hours. An empty zone, or one that does not load, is
// UTC.
func Quiet(from, to, tz string, at time.Time) (held bool, until time.Time) {
	fromHour, fromMinute, ok := clock(from)
	if !ok {
		return false, time.Time{}
	}
	toHour, toMinute, ok := clock(to)
	if !ok || from == to {
		return false, time.Time{}
	}
	location := time.UTC
	if tz != "" {
		if loaded, err := time.LoadLocation(tz); err == nil {
			location = loaded
		}
	}
	local := at.In(location)
	crosses := toHour*60+toMinute < fromHour*60+fromMinute
	for _, back := range []int{0, -1} {
		start := time.Date(local.Year(), local.Month(), local.Day()+back, fromHour, fromMinute, 0, 0, location)
		endDay := local.Day() + back
		if crosses {
			endDay++
		}
		end := time.Date(local.Year(), local.Month(), endDay, toHour, toMinute, 0, 0, location)
		if !at.Before(start) && at.Before(end) {
			return true, end.UTC()
		}
	}
	return false, time.Time{}
}

// clock reads "HH:MM", 00:00 to 23:59.
func clock(text string) (hour, minute int, ok bool) {
	if len(text) != 5 || text[2] != ':' {
		return 0, 0, false
	}
	digit := func(b byte) (int, bool) { return int(b - '0'), b >= '0' && b <= '9' }
	h1, ok1 := digit(text[0])
	h2, ok2 := digit(text[1])
	m1, ok3 := digit(text[3])
	m2, ok4 := digit(text[4])
	hour, minute = h1*10+h2, m1*10+m2
	if !ok1 || !ok2 || !ok3 || !ok4 || hour > 23 || minute > 59 {
		return 0, 0, false
	}
	return hour, minute, true
}
