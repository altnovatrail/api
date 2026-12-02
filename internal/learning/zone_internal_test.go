package learning

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/altnovatrail/api/internal/rpc"
)

// location is the zone of the name, or the test fails.
func location(t *testing.T, name string) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

// The window begins at midnight of the day of the request less 27 days, by the
// calendar of the zone: one moment begins it on another day east and west of
// the date line, and a change of the clocks in the window moves its midnight
// by no hour.
func TestTheWindowBeginsAtMidnightByTheZone(t *testing.T) {
	t.Parallel()

	east, west, berlin := location(t, "Pacific/Kiritimati"), location(t, "Pacific/Pago_Pago"), location(t, "Europe/Berlin")
	moment := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		now  time.Time
		zone *time.Location
		want time.Time
	}{
		{moment, east, time.Date(2026, 2, 12, 0, 0, 0, 0, east)},
		{moment, west, time.Date(2026, 2, 11, 0, 0, 0, 0, west)},
		{moment, time.UTC, time.Date(2026, 2, 11, 0, 0, 0, 0, time.UTC)},
		// The day of the request is the zone's: 23:30 in UTC is the next day east.
		{time.Date(2026, 3, 10, 23, 30, 0, 0, time.UTC), location(t, "Asia/Tokyo"), time.Date(2026, 2, 12, 0, 0, 0, 0, location(t, "Asia/Tokyo"))},
		// The clocks went forward on 29 March: the window still begins at midnight, in winter time.
		{time.Date(2026, 4, 10, 12, 0, 0, 0, berlin), berlin, time.Date(2026, 3, 14, 0, 0, 0, 0, berlin)},
	} {
		got := windowStart(c.now, c.zone)
		if !got.Equal(c.want) {
			t.Errorf("the window at %v in %s begins %v, want %v", c.now, c.zone, got, c.want)
		}
		if h, m, s := got.In(c.zone).Clock(); h != 0 || m != 0 || s != 0 {
			t.Errorf("the window in %s begins at %v, not at midnight", c.zone, got.In(c.zone))
		}
	}
	if a, b := windowStart(moment, east), windowStart(moment, west); a.Equal(b) {
		t.Errorf("one moment begins the window at %v east and west", a)
	}
}

// A zone is a name of the IANA time zone database; an empty name, "Local" and
// a name it does not know are malformed, and the refusal names the field alone.
func TestATimeZoneIsANameOfTheDatabase(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"Europe/Berlin", "UTC", "America/Argentina/Buenos_Aires", "Etc/GMT+12"} {
		if zone, err := timeZone(name); err != nil || zone.String() != name {
			t.Errorf("the zone %q = %v, %v", name, zone, err)
		}
	}
	for _, name := range []string{"", "Local", "Nowhere/City", "europe/berlin", "Europe/Berlin ", "../UTC", "/etc/localtime", "Europe",
		"localtime", "posixrules", "right/UTC", "posix/Europe/Berlin", "Europe//Berlin", "Europe/Berlin/"} {
		_, err := timeZone(name)
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("the zone %q = %v, want invalid_argument", name, err)
		}
		if name != "" && strings.Contains(err.Error(), name) {
			t.Errorf("the refusal of %q names it: %v", name, err)
		}
	}
}

// Whatever a request names as its zone, the check refuses it or gives a zone,
// never the machine's, and its refusal names the field alone.
func FuzzTimeZone(f *testing.F) {
	for _, seed := range []string{"Europe/Berlin", "", "Local", "UTC", "../../etc/passwd", "Asia/Tokyo\x00", "Etc/GMT-14", "posixrules", "zone1970.tab", "localtime", "right/UTC"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		zone, err := timeZone(name)
		if err != nil {
			if err.Error() != rpc.Malformed("time_zone").Error() {
				t.Fatalf("the zone %q is refused %v", name, err)
			}
			return
		}
		if zone == time.Local || zone.String() != name || !zoneName.MatchString(name) || name == "Local" {
			t.Fatalf("the zone %q gave %v", name, zone)
		}
		windowStart(time.Unix(1_800_000_000, 0), zone)
	})
}

// The window of the indicators is 28 days, and the 28 before it, by the
// calendar of the zone, a change of the clocks moving no midnight; a profile
// created inside it has the days from the one it was created on, by the zone,
// and none before.
func TestTheWindowOfTheIndicatorsIsDaysOfTheZone(t *testing.T) {
	t.Parallel()

	berlin, tokyo := location(t, "Europe/Berlin"), location(t, "Asia/Tokyo")
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, berlin)
	old := windowOf(now, berlin, now.AddDate(0, 0, -100))
	if !old.older || old.days != 28 || !old.start.Equal(time.Date(2026, 3, 14, 0, 0, 0, 0, berlin)) ||
		!old.end.Equal(time.Date(2026, 4, 11, 0, 0, 0, 0, berlin)) || !old.previous.Equal(time.Date(2026, 2, 14, 0, 0, 0, 0, berlin)) {
		t.Errorf("the window of an old profile = %+v", old)
	}
	for _, c := range []struct {
		created time.Time
		zone    *time.Location
		days    int
		older   bool
	}{
		{time.Date(2026, 3, 14, 0, 0, 0, 0, berlin), berlin, 28, false},
		{time.Date(2026, 3, 13, 23, 59, 0, 0, berlin), berlin, 28, true},
		{time.Date(2026, 4, 10, 0, 0, 0, 0, berlin), berlin, 1, false},
		{time.Date(2026, 4, 9, 23, 59, 0, 0, berlin), berlin, 2, false},
		// 23:59 in Berlin on the 9th is the 10th in Tokyo, as the request is.
		{time.Date(2026, 4, 9, 23, 59, 0, 0, berlin), tokyo, 1, false},
		// A clock running behind the creation still gives one day.
		{now.Add(time.Hour), berlin, 1, false},
	} {
		w := windowOf(now, c.zone, c.created)
		if w.days != c.days || w.older != c.older {
			t.Errorf("created %v, in %s: %d days, older %v; want %d and %v", c.created, c.zone, w.days, w.older, c.days, c.older)
		}
	}
}
