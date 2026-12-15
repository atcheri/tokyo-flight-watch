// Package flightapi queries Google Flights data through SerpApi (serpapi.com).
package flightapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// KeyEnv is the environment variable holding the API key.
const KeyEnv = "FLIGHT_API_KEY"

// Where users create an account and find their key. The rest of the program names no provider.
const (
	SignupURL = "https://serpapi.com"
	KeyURL    = "https://serpapi.com/manage-api-key"
	FreePlan  = "250 recherches gratuites par mois"
)

const baseURL = "https://serpapi.com"

type Client struct {
	BaseURL  string // SerpApi base URL, overridable in tests
	APIKey   string
	HTTP     *http.Client
	Requests int // billable search requests sent, for quota tracking
}

func NewClient(apiKey string) *Client {
	return &Client{BaseURL: baseURL, APIKey: apiKey, HTTP: &http.Client{Timeout: 90 * time.Second}}
}

// Filters narrows the flights of both legs.
type Filters struct {
	Origins          []string
	Destinations     []string
	Adults           int
	MaxStops         int    // 0 nonstop, 1 one stop or fewer, 2 two stops or fewer
	IncludedAirlines string // e.g. "STAR_ALLIANCE"; empty for all airlines
}

type Query struct {
	Filters
	OutboundDate string
	ReturnDate   string
}

// Response holds the parts of the Google Flights result we use.
type Response struct {
	BestFlights   []Itinerary    `json:"best_flights"`
	OtherFlights  []Itinerary    `json:"other_flights"`
	PriceInsights *PriceInsights `json:"price_insights"`
	Error         string         `json:"error"`
}

// Itinerary is a round-trip offer. For round trips Google Flights lists only the outbound
// segments; Price is the full round-trip price.
type Itinerary struct {
	Flights []Segment `json:"flights"`
	Price   int       `json:"price"`
}

type Segment struct {
	DepartureAirport Airport `json:"departure_airport"`
	ArrivalAirport   Airport `json:"arrival_airport"`
	Airline          string  `json:"airline"`
	FlightNumber     string  `json:"flight_number"`
}

type Airport struct {
	ID   string `json:"id"`
	Time string `json:"time"`
}

type PriceInsights struct {
	LowestPrice       int        `json:"lowest_price"`
	PriceLevel        string     `json:"price_level"`
	TypicalPriceRange PriceRange `json:"typical_price_range"`
}

// PriceRange decodes both [low, high] and {"low_price", "high_price"}.
type PriceRange struct {
	Low, High int
}

func (p *PriceRange) UnmarshalJSON(data []byte) error {
	var arr []int
	if err := json.Unmarshal(data, &arr); err == nil {
		if len(arr) == 2 {
			p.Low, p.High = arr[0], arr[1]
		}
		return nil
	}
	var obj struct {
		Low  int `json:"low_price"`
		High int `json:"high_price"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	p.Low, p.High = obj.Low, obj.High
	return nil
}

func (r *Response) Itineraries() []Itinerary {
	return append(append([]Itinerary{}, r.BestFlights...), r.OtherFlights...)
}

// Search returns the offers for one outbound/return date pair.
func (c *Client) Search(ctx context.Context, q Query) (*Response, error) {
	params := q.Filters.params("google_flights")
	params.Set("outbound_date", q.OutboundDate)
	params.Set("return_date", q.ReturnDate)
	body, status, err := c.get(ctx, "/search", params, true)
	if err != nil {
		return nil, err
	}
	return Parse(body, status)
}

// CalendarQuery asks for round-trip prices over a range of dates. With StayDays > 0 it prices
// every outbound date from Start to End for a stay of StayDays days; with StayDays == 0 it
// departs on Start and prices every return date up to End.
type CalendarQuery struct {
	Filters
	Start    string
	End      string
	StayDays int
}

type CalendarPrice struct {
	Departure string `json:"outbound_date"`
	Return    string `json:"return_date"`
	Price     int    `json:"price"`
}

// Calendar returns the cheapest price for each date pair of the range. The calendar takes a
// single departure and arrival airport: with several, Google returns no results. Google also
// returns no results now and then for a query that works on the next try, so an empty answer
// is retried once, bypassing the API's one-hour cache of the empty answer.
func (c *Client) Calendar(ctx context.Context, q CalendarQuery) ([]CalendarPrice, error) {
	if len(q.Origins) != 1 || len(q.Destinations) != 1 {
		return nil, fmt.Errorf("the price calendar takes one departure and one arrival airport, got %v → %v", q.Origins, q.Destinations)
	}
	prices, err := c.calendar(ctx, q, false)
	if errors.Is(err, ErrNoResults) {
		prices, err = c.calendar(ctx, q, true)
	}
	return prices, err
}

func (c *Client) calendar(ctx context.Context, q CalendarQuery, fresh bool) ([]CalendarPrice, error) {
	params := q.Filters.params("google_flights_calendar")
	if fresh {
		params.Set("no_cache", "true")
	}
	params.Set("date_range_start", q.Start)
	params.Set("date_range_end", q.End)
	if q.StayDays > 0 {
		params.Set("round_trip_days", strconv.Itoa(q.StayDays))
	} else {
		params.Set("fixed_outbound_date", "true")
	}
	body, status, err := c.get(ctx, "/search", params, true)
	if err != nil {
		return nil, err
	}
	return ParseCalendar(body, status)
}

// Account describes the API account. Counts the API does not report are 0.
type Account struct {
	PlanName         string `json:"plan_name"`
	SearchesPerMonth int    `json:"searches_per_month"`
	ThisMonthUsage   int    `json:"this_month_usage"`
	SearchesLeft     *int   `json:"total_searches_left"`
	RateLimitPerHour int    `json:"account_rate_limit_per_hour"`
	ThisHourSearches int    `json:"this_hour_searches"`
}

// Account returns the account's plan and usage. The account API is not billed.
func (c *Client) Account(ctx context.Context) (*Account, error) {
	body, status, err := c.get(ctx, "/account.json", url.Values{}, false)
	if err != nil {
		return nil, err
	}
	return ParseAccount(body, status)
}

// Credits returns the account's remaining searches.
func (c *Client) Credits(ctx context.Context) (int, error) {
	acc, err := c.Account(ctx)
	if err != nil {
		return 0, err
	}
	return *acc.SearchesLeft, nil
}

func (f Filters) params(engine string) url.Values {
	params := url.Values{
		"engine":       {engine},
		"type":         {"1"}, // round trip
		"travel_class": {"1"}, // economy
		"departure_id": {strings.Join(f.Origins, ",")},
		"arrival_id":   {strings.Join(f.Destinations, ",")},
		"adults":       {strconv.Itoa(f.Adults)},
		"currency":     {"EUR"},
		"gl":           {"de"},
		"hl":           {"fr"},
	}
	// SerpApi: 1 nonstop, 2 one stop or fewer, 3 two stops or fewer (0 is any number).
	if f.MaxStops >= 0 && f.MaxStops <= 2 {
		params.Set("stops", strconv.Itoa(f.MaxStops+1))
	}
	if f.IncludedAirlines != "" {
		params.Set("include_airlines", f.IncludedAirlines)
	}
	return params
}

func (c *Client) get(ctx context.Context, path string, params url.Values, billable bool) ([]byte, int, error) {
	query := url.Values{}
	for k, v := range params {
		query[k] = v
	}
	query.Set("api_key", c.APIKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path+"?"+query.Encode(), nil)
	if err != nil {
		return nil, 0, errors.New("flight api: invalid request") // the URL contains the key
	}
	if billable {
		c.Requests++
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// A *url.Error quotes the URL, which contains the key: keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, fmt.Errorf("flight api request failed: %s", strings.ReplaceAll(err.Error(), c.APIKey, "<key>"))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("read flight api response: %w", err)
	}
	return body, resp.StatusCode, nil
}

func Parse(body []byte, status int) (*Response, error) {
	var r Response
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("decode response (status %d): %w", status, err)
	}
	if err := checkError(r.Error, status); err != nil {
		return nil, err
	}
	return &r, nil
}

func ParseCalendar(body []byte, status int) ([]CalendarPrice, error) {
	var r struct {
		Prices []CalendarPrice `json:"prices"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("decode calendar (status %d): %w", status, err)
	}
	if isNoResults(r.Error) {
		return nil, fmt.Errorf("%w: %s", ErrNoResults, r.Error)
	}
	if err := checkError(r.Error, status); err != nil {
		return nil, err
	}
	prices := r.Prices[:0]
	for _, p := range r.Prices {
		if p.Price > 0 {
			prices = append(prices, p)
		}
	}
	return prices, nil
}

func ParseAccount(body []byte, status int) (*Account, error) {
	var r struct {
		Account
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("decode account (status %d): %w", status, err)
	}
	if err := checkError(r.Error, status); err != nil {
		return nil, err
	}
	if r.SearchesLeft == nil {
		return nil, fmt.Errorf("account response has no total_searches_left")
	}
	return &r.Account, nil
}

// ErrNoResults means Google Flights had no price for the query: not a failure, but worth reporting.
var ErrNoResults = errors.New("no results")

func isNoResults(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "any results") || strings.Contains(m, "no results")
}

func checkError(msg string, status int) error {
	if msg != "" {
		// "no results" is a normal outcome for a detailed search, not a failure.
		if isNoResults(msg) {
			return nil
		}
		return fmt.Errorf("api error (status %d): %s", status, msg)
	}
	if status != http.StatusOK {
		return fmt.Errorf("api status %d", status)
	}
	return nil
}
