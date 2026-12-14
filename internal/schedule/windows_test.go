package schedule

import (
	"testing"
	"time"

	"github.com/atch/tokyo-flight-watch/internal/config"
)

func loadConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load("../../config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestAll(t *testing.T) {
	cfg := loadConfig(t)
	today := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	// 25 departure days (22 Mar - 15 Apr) x 11 stays (7-17)
	if got := len(All(cfg, today)); got != 25*11 {
		t.Fatalf("len(All) = %d, want %d", got, 25*11)
	}
	// Departures on or before today are dropped.
	if got := len(All(cfg, time.Date(2027, 4, 14, 0, 0, 0, 0, time.UTC))); got != 11 {
		t.Fatalf("len(All) near end = %d, want 11", got)
	}
}

// covered reports whether a calendar request returns the date pair of c.
func covered(r Request, c Combo) bool {
	if r.StayDays > 0 {
		return c.StayDays == r.StayDays && !c.Outbound.Before(r.Start) && !c.Outbound.After(r.End)
	}
	return c.Outbound.Equal(r.Start) && !c.Return.After(r.End)
}

func TestRequestsCoverEveryCombo(t *testing.T) {
	cfg := loadConfig(t)
	for _, today := range []time.Time{
		time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC),
		time.Date(2027, 4, 10, 0, 0, 0, 0, time.UTC),
	} {
		reqs := Requests(cfg, today)
		for _, c := range All(cfg, today) {
			ok := false
			for _, r := range reqs {
				ok = ok || covered(r, c)
			}
			if !ok {
				t.Errorf("%s: combo %s not covered", today.Format(dateLayout), c.Key())
			}
		}
	}
	// 25 departure days and 11 stay lengths: one request per stay length.
	if got := Requests(cfg, time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)); len(got) != 11 || got[0].StayDays != 7 {
		t.Errorf("got %d requests (%+v), want 11 by stay length", len(got), got[0])
	}
	// From 11 April, 5 departure days remain: one request per departure day, up to 17 days later.
	got := Requests(cfg, time.Date(2027, 4, 10, 0, 0, 0, 0, time.UTC))
	if len(got) != 5 || got[0].StayDays != 0 || got[0].End.Format(dateLayout) != "2027-04-28" {
		t.Errorf("got %d requests (%+v), want 5 with fixed outbound dates", len(got), got[0])
	}
}

func TestRequestsSplitLongRanges(t *testing.T) {
	cfg, err := config.Parse([]byte("origins: [FRA]\ndestinations: [HND]\ndeparture_from: 2027-01-01\n" +
		"departure_to: 2027-04-30\nmin_stay_days: 10\nmax_stay_days: 10\n"))
	if err != nil {
		t.Fatal(err)
	}
	// 120 departure days for one stay length: 2 ranges of at most 60 days.
	reqs := Requests(cfg, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if len(reqs) != 2 || reqs[0].End.Format(dateLayout) != "2027-03-01" || reqs[1].Start.Format(dateLayout) != "2027-03-02" {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestParseComboAndWanted(t *testing.T) {
	cfg := loadConfig(t)
	today := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	c, err := ParseCombo("2027-03-26", "2027-04-08")
	if err != nil {
		t.Fatal(err)
	}
	if c.StayDays != 13 || c.Key() != "2027-03-26_2027-04-08" || !Wanted(cfg, c, today) {
		t.Fatalf("unexpected combo %+v (wanted=%v)", c, Wanted(cfg, c, today))
	}
	short, _ := ParseCombo("2027-03-26", "2027-03-30")
	early, _ := ParseCombo("2027-03-20", "2027-04-01")
	if Wanted(cfg, short, today) || Wanted(cfg, early, today) {
		t.Fatal("out-of-range combos must not be wanted")
	}
}

func TestRelativeWindow(t *testing.T) {
	cfg, err := config.Parse([]byte("origins: [FRA]\ndestinations: [HND]\ndeparture_in_days_min: 30\n" +
		"departure_in_days_max: 49\nmin_stay_days: 10\nmax_stay_days: 14\n"))
	if err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	combos := All(cfg, today)
	if len(combos) != 20*5 || combos[0].OutboundDate() != "2026-12-01" || combos[len(combos)-1].OutboundDate() != "2026-12-20" {
		t.Fatalf("got %d combos from %s to %s", len(combos), combos[0].OutboundDate(), combos[len(combos)-1].OutboundDate())
	}
	// 20 departure days and 5 stay lengths: 5 requests.
	if got := len(Requests(cfg, today)); got != 5 {
		t.Fatalf("got %d requests, want 5", got)
	}
	// The window moves with the run date.
	later := today.AddDate(0, 0, 10)
	if got := All(cfg, later)[0].OutboundDate(); got != "2026-12-11" {
		t.Fatalf("first departure on %s = %s, want 2026-12-11", later.Format(dateLayout), got)
	}
}
