package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/atch/tokyo-flight-watch/internal/notify"
	"github.com/atch/tokyo-flight-watch/internal/store"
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

func TestSanteCommand(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	b, msg := newTestBot(t, &now)
	b.Health = NewHealth("abc1234", 3*time.Minute, 10*time.Minute)
	b.Health.polled(nil)
	b.Health.scheduleDone()
	nextID := int64(0)
	say := func(text string) string {
		nextID++
		b.HandleUpdate(ctx, notify.Update{ID: nextID, ChatID: chat, MessageID: nextID, Text: text, Name: "Alice", Private: true})
		return msg.last()
	}
	expectAll := func(reply string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(reply, want) {
				t.Fatalf("reply %q does not contain %q", reply, want)
			}
		}
	}

	say("/start sakura")
	expectAll(say("/sante"), "✅ Tout fonctionne", "<code>abc1234</code>", "Base de données : OK",
		"aucune clé API", "Aucun suivi")

	say("/cle good-key")
	w := store.Watch{ChatID: chat, EveryDays: 3, NextRun: now.Add(time.Hour), CreatedAt: now,
		Config: "name: X\norigins: [FRA]\ndestinations: [HND]\ndeparture_from: 2026-12-01\ndeparture_to: 2026-12-05\nmin_stay_days: 7\nmax_stay_days: 8\n"}
	id, err := b.Store.CreateWatch(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	w.ID, w.LastError = id, "la vérification a échoué"
	if err := b.Store.SaveWatch(ctx, w); err != nil {
		t.Fatal(err)
	}
	// 2 stay lengths × 1 pass = 2 requests every 3 days: 20 a month.
	expectAll(say("/santé"), "✅ Clé valide", "Offre : Free Plan · 250 recherches/mois",
		"Restantes : <b>90</b> · utilisées ce mois-ci : 160", "Cette heure : 2 / 50",
		"1 actif(s), 0 en pause", "≈ 20 requêtes par mois", "Prochaine vérification : #1 le 01.11 à 11h00",
		"⚠️ #1 : la vérification a échoué")
}

func TestFrDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		45 * time.Second: "45 s", 192 * time.Second: "3 min 12 s",
		125 * time.Minute: "2 h 05 min", 76 * time.Hour: "3 j 4 h",
	} {
		if got := frDuration(d); got != want {
			t.Errorf("frDuration(%s) = %q, want %q", d, got, want)
		}
	}
}
