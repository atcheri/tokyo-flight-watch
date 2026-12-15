package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atch/tokyo-flight-watch/internal/config"
	"github.com/atch/tokyo-flight-watch/internal/flightapi"
	"github.com/atch/tokyo-flight-watch/internal/state"
)

var today = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// fakeAPI imitates the flight API: calendar prices grow with the outbound day, direct flights
// cost more, and detailed searches return fixed offers.
type fakeAPI struct {
	mu           sync.Mutex
	credits      int
	failAll      bool
	failDirect   bool
	noResults    bool
	searches     []map[string]string
	unauthorized int
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Query().Get("api_key") != "test-key" || r.Header.Get("Authorization") != "" {
		f.unauthorized++
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"Invalid API key."}`))
		return
	}
	if r.URL.Path == "/account.json" {
		json.NewEncoder(w).Encode(map[string]int{"total_searches_left": f.credits})
		return
	}
	q := map[string]string{}
	for k := range r.URL.Query() {
		q[k] = r.URL.Query().Get(k)
	}
	f.searches = append(f.searches, q)
	f.credits--
	direct := q["stops"] == "1"
	if f.failAll || (direct && f.failDirect) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"boom"}`))
		return
	}

	switch q["engine"] {
	case "google_flights_calendar":
		// Like the real calendar, several airports on a side give no results.
		if f.noResults || strings.Contains(q["departure_id"], ",") || strings.Contains(q["arrival_id"], ",") {
			w.Write([]byte(`{"error":"Google Flights hasn't returned any results for this query."}`))
			return
		}
		var cal []map[string]any
		start, _ := time.Parse("2006-01-02", q["date_range_start"])
		end, _ := time.Parse("2006-01-02", q["date_range_end"])
		add := func(out, ret time.Time) {
			price := 900 + 10*out.Day()
			if direct {
				price = 1250 + 10*out.Day()
			}
			price -= 10 // the first day of December costs 900 (1250 direct)
			cal = append(cal, map[string]any{"outbound_date": out.Format("2006-01-02"), "return_date": ret.Format("2006-01-02"), "price": price})
		}
		if q["fixed_outbound_date"] == "true" {
			for r := start; !r.After(end); r = r.AddDate(0, 0, 1) {
				add(start, r)
			}
		} else {
			stay, _ := strconv.Atoi(q["round_trip_days"])
			for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
				add(d, d.AddDate(0, 0, stay))
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"prices": cal})
	case "google_flights":
		if direct {
			w.Write([]byte(`{"best_flights":[{"price":1240,"flights":[{"departure_airport":{"id":"FRA"},"arrival_airport":{"id":"HND"},"airline":"Lufthansa","flight_number":"LH 716"}]}],
				"price_insights":{"lowest_price":1240,"price_level":"low","typical_price_range":{"low_price":1300,"high_price":1600}}}`))
			return
		}
		w.Write([]byte(`{"best_flights":[
			{"price":880,"flights":[{"departure_airport":{"id":"FRA"},"arrival_airport":{"id":"PEK"},"airline":"Air China"},{"departure_airport":{"id":"PEK"},"arrival_airport":{"id":"NRT"},"airline":"Air China"}]},
			{"price":910,"flights":[{"departure_airport":{"id":"CGN"},"arrival_airport":{"id":"IST"},"airline":"Turkish Airlines"},{"departure_airport":{"id":"IST"},"arrival_airport":{"id":"HND"},"airline":"Turkish Airlines"}]}]}`))
	}
}

func setup(t *testing.T, credits int) (*config.Config, *fakeAPI, *flightapi.Client) {
	t.Helper()
	cfg, err := config.Parse([]byte(`name: Test Tokyo
origins: [FRA, CGN]
destinations: [HND, NRT]
departure_from: 2026-12-01
departure_to: 2026-12-05
min_stay_days: 7
max_stay_days: 8
watch_direct: true
target_price: 950
target_price_direct: 1300
summary_every_days: 7
`))
	if err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{credits: credits}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	client := flightapi.NewClient("test-key")
	client.BaseURL = srv.URL
	return cfg, api, client
}

func TestRunAlertsThenStaysQuiet(t *testing.T) {
	cfg, api, client := setup(t, 100)
	h := &state.History{Alerts: map[string]*state.Alert{}}

	rep, err := Run(context.Background(), cfg, h, client, today, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if api.unauthorized > 0 {
		t.Fatalf("%d request(s) without the api_key parameter", api.unauthorized)
	}
	// 1 calendar request per stay length (2) and pass (2) + 1 detail search per alert.
	if rep.Requests != 6 || rep.CreditsLeft != 94 || len(rep.Deals) != 2 {
		t.Fatalf("requests %d, credits %d, deals %+v", rep.Requests, rep.CreditsLeft, rep.Deals)
	}

	any, direct := rep.Deals[0], rep.Deals[1]
	// Any: NRT 880 is only 30 € cheaper than HND 910 (< 100 €), so Haneda is reported.
	if any.Price != 910 || any.Destination != "HND" || any.Stops != 1 || any.Title != "Meilleur prix (≤ 1 escale)" {
		t.Errorf("any deal = %+v", any)
	}
	if direct.Price != 1240 || direct.Stops != 0 || direct.Airlines != "Lufthansa" ||
		!strings.Contains(direct.Typical, "prix jugé bas") || !strings.Contains(direct.Title, "Star Alliance") {
		t.Errorf("direct deal = %+v", direct)
	}
	// The detail search for the direct alert keeps the calendar filters (both legs).
	var directDetail map[string]string
	for _, s := range api.searches {
		if s["engine"] == "google_flights" && s["stops"] == "1" {
			directDetail = s
		}
	}
	if directDetail["include_airlines"] != "STAR_ALLIANCE" || directDetail["outbound_date"] != "2026-12-01" {
		t.Errorf("direct detail search = %v", directDetail)
	}
	// The calendar scans the main pair; the detail searches compare all the airports.
	for _, s := range api.searches {
		calendar := s["engine"] == "google_flights_calendar"
		if calendar && (s["departure_id"] != "FRA" || s["arrival_id"] != "HND") ||
			!calendar && (s["departure_id"] != "FRA,CGN" || s["arrival_id"] != "HND,NRT") {
			t.Errorf("%s searched %s → %s", s["engine"], s["departure_id"], s["arrival_id"])
		}
	}
	if len(rep.Messages) != 1 || !strings.Contains(rep.Messages[0], "Test Tokyo : 2 offre(s) dès 910 €") {
		t.Errorf("messages = %q", rep.Messages)
	}
	if rep.Summary == "" || !strings.Contains(rep.Summary, "Résumé Test Tokyo") {
		t.Errorf("first run should send a summary, got %q", rep.Summary)
	}
	if h.Alerts["any"].Price != 900 || h.Alerts["direct"].Price != 1250 || len(h.Days) != 1 {
		t.Fatalf("history = %+v / %+v", h.Alerts, h.Days)
	}

	// Same prices the next day: no alert, no summary, only the calendar requests.
	rep, err = Run(context.Background(), cfg, h, client, today.AddDate(0, 0, 1), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Messages) != 0 || rep.Summary != "" || rep.Requests != 4 {
		t.Fatalf("second run: messages %q, summary %q, requests %d", rep.Messages, rep.Summary, rep.Requests)
	}
}

func TestRunPausesWithoutCredits(t *testing.T) {
	cfg, api, client := setup(t, 1)
	h := &state.History{Alerts: map[string]*state.Alert{}}
	rep, err := Run(context.Background(), cfg, h, client, today, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Paused || len(rep.Messages) != 1 || !strings.Contains(rep.Messages[0], "en pause") || len(api.searches) != 0 {
		t.Fatalf("report %+v, searches %d", rep, len(api.searches))
	}
	rep, _ = Run(context.Background(), cfg, h, client, today, Options{})
	if len(rep.Messages) != 0 {
		t.Fatal("the pause notice must be sent once a day")
	}
}

func TestRunReportsFailures(t *testing.T) {
	cfg, api, client := setup(t, 100)
	h := &state.History{Alerts: map[string]*state.Alert{}}

	api.failDirect = true
	rep, err := Run(context.Background(), cfg, h, client, today, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Warnings) != 1 || !strings.Contains(rep.Messages[len(rep.Messages)-1], "2 requête(s) du calendrier sur 4") {
		t.Fatalf("warnings %q, messages %q", rep.Warnings, rep.Messages)
	}

	api.failAll = true
	if _, err := Run(context.Background(), cfg, h, client, today, Options{}); err == nil {
		t.Fatal("a run where every calendar request fails must return an error")
	}
}

func TestRunExpiredAndOverBudget(t *testing.T) {
	cfg, _, client := setup(t, 100)
	h := &state.History{Alerts: map[string]*state.Alert{}}
	rep, err := Run(context.Background(), cfg, h, client, time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC), Options{})
	if err != nil || !rep.Expired {
		t.Fatalf("expected an expired watch, got %+v, %v", rep, err)
	}

	cfg.MaxRequestsPerRun = 1
	if _, err := Run(context.Background(), cfg, h, client, today, Options{}); err == nil {
		t.Fatal("a grid costing more than max_requests_per_run must be refused")
	}
	if got := ScanCost(cfg, today); got != 4 {
		t.Fatalf("ScanCost = %d, want 4", got)
	}
}

func TestRunWarnsWhenNoPrices(t *testing.T) {
	cfg, api, client := setup(t, 100)
	h := &state.History{Alerts: map[string]*state.Alert{"any": {Best: state.Best{Key: "2026-12-01_2026-12-08", Price: 900}, Date: "2026-10-30"}}}
	api.noResults = true
	rep, err := Run(context.Background(), cfg, h, client, today, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Messages) != 1 || !strings.Contains(rep.Messages[0], "aucun prix") || !strings.Contains(rep.Messages[0], "any results") {
		t.Fatalf("messages %q", rep.Messages)
	}
	if rep.Summary != "" || len(h.Days) != 0 || h.Alerts["any"].GoneRuns != 0 {
		t.Fatalf("an empty scan must leave the history alone: %+v, summary %q", h, rep.Summary)
	}
}
