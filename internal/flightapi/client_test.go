package flightapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestParsePriceRangeFormats(t *testing.T) {
	for name, body := range map[string]string{
		"array":  `{"price_insights":{"typical_price_range":[950,1400]}}`,
		"object": `{"price_insights":{"typical_price_range":{"low_price":950,"high_price":1400}}}`,
	} {
		r, err := Parse([]byte(body), http.StatusOK)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := r.PriceInsights.TypicalPriceRange; got != (PriceRange{950, 1400}) {
			t.Errorf("%s: range = %+v", name, got)
		}
	}
}

func TestParseCalendar(t *testing.T) {
	body := `{"search_metadata":{"status":"Success"},"prices":[
		{"outbound_date":"2027-03-22","return_date":"2027-04-01","price":1213},
		{"outbound_date":"2027-03-22","return_date":"2027-04-02"},
		{"outbound_date":"2027-03-23","return_date":"2027-04-02","price":1189,"low_price":true}
	]}`
	prices, err := ParseCalendar([]byte(body), http.StatusOK)
	if err != nil {
		t.Fatal(err)
	}
	if len(prices) != 2 || prices[1].Price != 1189 || prices[1].Departure != "2027-03-23" {
		t.Fatalf("prices = %+v", prices)
	}
	if _, err := ParseCalendar([]byte(`{"error":"Invalid API key."}`), http.StatusUnauthorized); err == nil {
		t.Fatal("expected an error for an invalid key")
	}
}

func TestParseAccount(t *testing.T) {
	body := `{"plan_name":"Free Plan","searches_per_month":250,"plan_searches_left":48,"extra_credits":0,
		"total_searches_left":48,"this_month_usage":202,"account_rate_limit_per_hour":50,"this_hour_searches":3}`
	acc, err := ParseAccount([]byte(body), http.StatusOK)
	if err != nil || *acc.SearchesLeft != 48 || acc.PlanName != "Free Plan" || acc.SearchesPerMonth != 250 ||
		acc.ThisMonthUsage != 202 || acc.RateLimitPerHour != 50 || acc.ThisHourSearches != 3 {
		t.Fatalf("ParseAccount = %+v, %v", acc, err)
	}
	if _, err := ParseAccount([]byte(`{}`), http.StatusOK); err == nil {
		t.Fatal("missing total_searches_left must be an error")
	}
	if _, err := ParseAccount([]byte(`{"error":"Invalid API key."}`), http.StatusUnauthorized); err == nil {
		t.Fatal("an invalid key must be an error")
	}
}

func TestFiltersParams(t *testing.T) {
	p := Filters{Origins: []string{"FRA", "CGN"}, Destinations: []string{"HND"}, Adults: 1, MaxStops: 0,
		IncludedAirlines: "STAR_ALLIANCE"}.params("google_flights")
	if p.Get("stops") != "1" || p.Get("include_airlines") != "STAR_ALLIANCE" || p.Get("departure_id") != "FRA,CGN" ||
		p.Get("type") != "1" || p.Has("api_key") {
		t.Fatalf("params = %v", p)
	}
	if p := (Filters{MaxStops: 2}).params("google_flights"); p.Get("stops") != "3" {
		t.Fatalf("two stops or fewer = %q, want 3", p.Get("stops"))
	}
}

func TestTransportErrorHidesKey(t *testing.T) {
	c := NewClient("secret-key")
	c.BaseURL = "http://127.0.0.1:1" // nothing listens there
	_, err := c.Credits(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret-key") || !strings.Contains(err.Error(), "flight api request failed") {
		t.Fatalf("err = %v", err)
	}
}
