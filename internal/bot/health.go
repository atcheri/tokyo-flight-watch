package bot

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"runtime"
	"sync"
	"time"
)

// Health tracks the bot's activity for the health endpoint and the heartbeat log. A nil
// *Health records nothing, so tests and callers without monitoring can leave it out.
type Health struct {
	Version string
	// A loop is unhealthy when its last success is older than its limit.
	PollLimit     time.Duration
	ScheduleLimit time.Duration

	mu           sync.Mutex
	started      time.Time
	lastPoll     time.Time
	lastPollErr  string
	lastSchedule time.Time
	updates      int
	watchRuns    int
	now          func() time.Time
}

func NewHealth(version string, pollLimit, scheduleLimit time.Duration) *Health {
	return &Health{Version: version, PollLimit: pollLimit, ScheduleLimit: scheduleLimit, started: time.Now(), now: time.Now}
}

func (h *Health) record(f func(h *Health)) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *Health) polled(err error) {
	h.record(func(h *Health) {
		if err != nil {
			h.lastPollErr = err.Error()
			return
		}
		h.lastPoll, h.lastPollErr = h.now(), ""
	})
}

func (h *Health) handled()      { h.record(func(h *Health) { h.updates++ }) }
func (h *Health) ranWatch()     { h.record(func(h *Health) { h.watchRuns++ }) }
func (h *Health) scheduleDone() { h.record(func(h *Health) { h.lastSchedule = h.now() }) }

// Status is the health endpoint's JSON body.
type Status struct {
	Status          string   `json:"status"` // "ok" or "unhealthy"
	Problems        []string `json:"problems,omitempty"`
	Version         string   `json:"version"`
	StartedAt       string   `json:"started_at"`
	UptimeSeconds   int64    `json:"uptime_seconds"`
	LastPollAgo     *int64   `json:"last_telegram_poll_seconds_ago"`
	LastPollError   string   `json:"last_telegram_poll_error,omitempty"`
	LastScheduleAgo *int64   `json:"last_schedule_seconds_ago"`
	UpdatesHandled  int      `json:"updates_handled"`
	WatchChecks     int      `json:"watch_checks"`
	Goroutines      int      `json:"goroutines"`
	HeapAllocMB     float64  `json:"heap_alloc_mb"`
}

// Status reports whether the Telegram polling and the scheduler have succeeded recently.
// Right after start, a loop gets its limit as grace before it counts as stale.
func (h *Health) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	s := Status{
		Status: "ok", Version: h.Version,
		StartedAt:     h.started.UTC().Format(time.RFC3339),
		UptimeSeconds: int64(now.Sub(h.started).Seconds()),
		LastPollError: h.lastPollErr, UpdatesHandled: h.updates, WatchChecks: h.watchRuns,
		Goroutines:  runtime.NumGoroutine(),
		HeapAllocMB: float64(mem.HeapAlloc*10/(1<<20)) / 10,
	}
	check := func(name string, last time.Time, limit time.Duration) *int64 {
		since := h.started
		var ago *int64
		if !last.IsZero() {
			since = last
			secs := int64(now.Sub(last).Seconds())
			ago = &secs
		}
		if now.Sub(since) > limit {
			s.Problems = append(s.Problems, name+" has not succeeded for "+now.Sub(since).Round(time.Second).String())
		}
		return ago
	}
	s.LastPollAgo = check("telegram polling", h.lastPoll, h.PollLimit)
	s.LastScheduleAgo = check("scheduler", h.lastSchedule, h.ScheduleLimit)
	if len(s.Problems) > 0 {
		s.Status = "unhealthy"
	}
	return s
}

// ServeHTTP answers GET /healthz with the status, 200 when healthy and 503 otherwise.
func (h *Health) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/healthz" && r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s := h.Status()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if s.Status != "ok" {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	json.NewEncoder(w).Encode(s)
}

// Heartbeat logs the status every interval until ctx is cancelled, as a warning when unhealthy.
func (h *Health) Heartbeat(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s := h.Status()
		args := []any{"status", s.Status, "uptime", (time.Duration(s.UptimeSeconds) * time.Second).String(),
			"last_poll_s_ago", deref(s.LastPollAgo), "last_schedule_s_ago", deref(s.LastScheduleAgo),
			"updates_handled", s.UpdatesHandled, "watch_checks", s.WatchChecks,
			"goroutines", s.Goroutines, "heap_alloc_mb", s.HeapAllocMB}
		if s.Status != "ok" {
			// Warn, not error: the admin alert would otherwise fire for a short Telegram outage.
			slog.Warn("heartbeat", append(args, "problems", s.Problems, "last_poll_error", s.LastPollError)...)
			continue
		}
		slog.Info("heartbeat", args...)
	}
}

func deref(p *int64) any {
	if p == nil {
		return "never"
	}
	return *p
}
