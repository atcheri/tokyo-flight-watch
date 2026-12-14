package bot

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHealthStatus(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	h := NewHealth("abc1234", 3*time.Minute, 10*time.Minute)
	h.started = now
	h.now = func() time.Time { return now }

	get := func() (int, Status) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var s Status
		if err := json.NewDecoder(rec.Body).Decode(&s); err != nil {
			t.Fatal(err)
		}
		return rec.Code, s
	}

	// Just started: nothing yet, but within the grace period.
	if code, s := get(); code != 200 || s.Status != "ok" || s.LastPollAgo != nil || s.Version != "abc1234" {
		t.Fatalf("at start: %d %+v", code, s)
	}
	h.polled(nil)
	h.scheduleDone()
	h.handled()
	now = now.Add(2 * time.Minute)
	if code, s := get(); code != 200 || *s.LastPollAgo != 120 || s.UpdatesHandled != 1 {
		t.Fatalf("healthy: %d %+v", code, s)
	}
	// Telegram keeps failing: polling goes stale after 3 minutes.
	h.polled(errors.New("telegram down"))
	now = now.Add(2 * time.Minute)
	if code, s := get(); code != 503 || s.Status != "unhealthy" || len(s.Problems) != 1 || s.LastPollError != "telegram down" {
		t.Fatalf("stale polling: %d %+v", code, s)
	}

	var nilHealth *Health // a bot without monitoring must not panic
	nilHealth.polled(nil)
	nilHealth.ranWatch()
}
