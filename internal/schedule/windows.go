// Package schedule splits the travel window into requests for the price calendar.
package schedule

import (
	"fmt"
	"time"

	"github.com/atch/tokyo-flight-watch/internal/config"
)

const dateLayout = "2006-01-02"

type Combo struct {
	Outbound time.Time
	Return   time.Time
	StayDays int
}

func (c Combo) Key() string {
	return c.Outbound.Format(dateLayout) + "_" + c.Return.Format(dateLayout)
}

func (c Combo) OutboundDate() string { return c.Outbound.Format(dateLayout) }
func (c Combo) ReturnDate() string   { return c.Return.Format(dateLayout) }

// ParseCombo builds a combo from "YYYY-MM-DD" outbound and return dates.
func ParseCombo(outbound, ret string) (Combo, error) {
	out, err := time.Parse(dateLayout, outbound)
	if err != nil {
		return Combo{}, fmt.Errorf("outbound date: %w", err)
	}
	back, err := time.Parse(dateLayout, ret)
	if err != nil {
		return Combo{}, fmt.Errorf("return date: %w", err)
	}
	return Combo{Outbound: out, Return: back, StayDays: int(back.Sub(out).Hours() / 24)}, nil
}

// Wanted reports whether the combo is inside the departure window of a run on today,
// after today, and within the stay range.
func Wanted(cfg *config.Config, c Combo, today time.Time) bool {
	from, to := cfg.Window(today)
	return !c.Outbound.Before(from) && !c.Outbound.After(to) && c.Outbound.After(today) &&
		c.StayDays >= cfg.MinStayDays && c.StayDays <= cfg.MaxStayDays
}

// All returns every wanted combination whose outbound date is after today.
func All(cfg *config.Config, today time.Time) []Combo {
	var combos []Combo
	_, last := cfg.Window(today)
	for d := firstDeparture(cfg, today); !d.After(last); d = d.AddDate(0, 0, 1) {
		for stay := cfg.MinStayDays; stay <= cfg.MaxStayDays; stay++ {
			combos = append(combos, Combo{Outbound: d, Return: d.AddDate(0, 0, stay), StayDays: stay})
		}
	}
	return combos
}

// MaxRangeDays is the longest outbound date range asked in one calendar request.
const MaxRangeDays = 60

// Request is one price-calendar request. With StayDays > 0 it prices every outbound date from
// Start to End for a stay of StayDays days; with StayDays == 0 it departs on Start and prices
// every return date up to End.
type Request struct {
	Start, End time.Time
	StayDays   int
}

func (r Request) Dates() (start, end string) {
	return r.Start.Format(dateLayout), r.End.Format(dateLayout)
}

// Requests covers every wanted combination with as few calendar requests as possible. The
// calendar prices one stay length over a range of outbound dates, or one outbound date over a
// range of return dates, so it asks either one request per stay length (split into ranges of
// at most MaxRangeDays) or one request per outbound date, whichever is fewer.
func Requests(cfg *config.Config, today time.Time) []Request {
	first := firstDeparture(cfg, today)
	_, last := cfg.Window(today)
	if last.Before(first) {
		return nil
	}
	outbound := days(first, last)
	chunks := (outbound + MaxRangeDays - 1) / MaxRangeDays
	stays := cfg.MaxStayDays - cfg.MinStayDays + 1
	var reqs []Request
	if stays*chunks <= outbound {
		for stay := cfg.MinStayDays; stay <= cfg.MaxStayDays; stay++ {
			for d := first; !d.After(last); d = d.AddDate(0, 0, MaxRangeDays) {
				end := d.AddDate(0, 0, MaxRangeDays-1)
				if end.After(last) {
					end = last
				}
				reqs = append(reqs, Request{Start: d, End: end, StayDays: stay})
			}
		}
		return reqs
	}
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		reqs = append(reqs, Request{Start: d, End: d.AddDate(0, 0, cfg.MaxStayDays)})
	}
	return reqs
}

func firstDeparture(cfg *config.Config, today time.Time) time.Time {
	from, _ := cfg.Window(today)
	if tomorrow := today.AddDate(0, 0, 1); tomorrow.After(from) {
		return tomorrow
	}
	return from
}

func days(from, to time.Time) int {
	return int(to.Sub(from).Hours()/24) + 1
}
