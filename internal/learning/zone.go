package learning

import (
	"regexp"
	"time"

	"github.com/altnovatrail/api/internal/rpc"
)

// windowDays is the window of the indicators: the days that end with the day
// of the request, that day included.
const windowDays = 28

// zoneName is the form of a name of the IANA time zone database: a capital
// letter first, then letters, digits, _, +, - and /. The machine's own files
// of the zones that are no zone of the database — localtime, posixrules,
// right/… and posix/… — begin with a small letter.
var zoneName = regexp.MustCompile(`^[A-Z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+)*$`)

// timeZone is the time zone a request names by its name in the IANA time zone
// database, by which its days begin at midnight. An empty name, "Local", which
// the standard library reads as the zone of the machine, and a name of another
// form name none, nor does a name the library does not know: each is
// invalid_argument, whose error names the field and never the name. The zone
// is read for the request alone: nothing keeps or logs it.
func timeZone(name string) (*time.Location, error) {
	if name == "Local" || !zoneName.MatchString(name) {
		return nil, rpc.Malformed("time_zone")
	}
	zone, err := time.LoadLocation(name)
	if err != nil {
		return nil, rpc.Malformed("time_zone")
	}
	return zone, nil
}

// windowStart is the start of the window of the indicators at now: midnight of
// its first day by zone, the day of now less 27 days by the calendar of zone,
// so that a change of the clocks in the window moves no day. Where a change of
// the clocks skips that midnight, it is the moment time.Date normalizes it to.
func windowStart(now time.Time, zone *time.Location) time.Time {
	year, month, day := now.In(zone).Date()
	return time.Date(year, month, day-(windowDays-1), 0, 0, 0, 0, zone)
}

// historyWeeks is the weeks of the history of the cognitive map: the current
// one and the eleven before it.
const historyWeeks = 12

// weekBegins is the moments the weeks of the history begin at, the oldest
// first and the current one, of now, last: midnight on Monday by the calendar
// of zone, so that a change of the clocks moves no day, where time.Date
// normalizes a midnight it skips. A week ends where the next begins. Of the
// last twelve, none that ends at or before created, so that the first is the
// week the profile was created in; the current week is always there.
func weekBegins(now time.Time, zone *time.Location, created time.Time) []time.Time {
	local := now.In(zone)
	year, month, day := local.Date()
	monday := day - (int(local.Weekday())+6)%7
	var out []time.Time
	for back := historyWeeks - 1; back >= 0; back-- {
		end := time.Date(year, month, monday-7*(back-1), 0, 0, 0, 0, zone)
		if back == 0 || end.After(created) {
			out = append(out, time.Date(year, month, monday-7*back, 0, 0, 0, 0, zone))
		}
	}
	return out
}

// window is the window of the indicators at a request: from start, midnight
// of its first day, to end, midnight after the day of the request, by the
// calendar of the zone; its days, fewer than 28 while the profile is younger,
// from the day it was created on; and, once the profile is older — created
// before start —, the 28 days before it, from previous to start.
type window struct {
	start, end, previous time.Time
	days                 int
	older                bool
}

// windowOf is the window of the indicators at now by zone, of a profile
// created at created. Its days are counted by the calendar, so that a change
// of the clocks in it moves no day.
func windowOf(now time.Time, zone *time.Location, created time.Time) window {
	year, month, day := now.In(zone).Date()
	w := window{start: windowStart(now, zone), end: time.Date(year, month, day+1, 0, 0, 0, 0, zone),
		previous: time.Date(year, month, day-(2*windowDays-1), 0, 0, 0, 0, zone), days: windowDays}
	w.older = created.Before(w.start)
	if !w.older {
		y, m, d := created.In(zone).Date()
		since := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Sub(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
		w.days = max(int(since/(24*time.Hour))+1, 1)
	}
	return w
}
