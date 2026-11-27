package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/atch/tokyo-flight-watch/internal/notify"
	"github.com/atch/tokyo-flight-watch/internal/store"
)

func TestEditWatch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	b, msg := newTestBot(t, &now)
	nextID := int64(0)
	say := func(text string) string {
		t.Helper()
		nextID++
		b.HandleUpdate(ctx, notify.Update{ID: nextID, ChatID: chat, MessageID: nextID, Text: text, Name: "Alice", Private: true})
		return msg.last()
	}
	expect := func(reply string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(reply, w) {
				t.Fatalf("reply %q does not contain %q", reply, w)
			}
		}
	}

	say("/start sakura")
	say("/cle good-key")
	id, _ := b.Store.CreateWatch(ctx, store.Watch{ChatID: chat, EveryDays: 3, NextRun: now, CreatedAt: now,
		Config: "name: Tokyo\norigins: [FRA, CGN]\ndestinations: [HND, NRT]\ndeparture_from: 2026-12-01\n" +
			"departure_to: 2026-12-05\nmin_stay_days: 7\nmax_stay_days: 8\ntarget_price: 950\n" +
			"watch_direct: true\ndirect_airlines: STAR_ALLIANCE\ntarget_price_direct: 1300\n"})
	b.RunDue(ctx)
	before, _ := b.Store.Watch(ctx, chat, id)
	if before.History == "" {
		t.Fatal("no history after the first run")
	}

	// Change only the target price: the other answers are kept, so is the history.
	expect(say("/modifier 1"), "Modifions le suivi n°1", "1/9", "Actuellement : <code>Tokyo</code>")
	expect(say("="), "2/9", "<code>FRA, CGN</code>")
	expect(say("="), "✓ CGN", "3/9", "<code>HND, NRT</code>")
	expect(say("="), "4/9", "<code>01.12.2026-05.12.2026</code>")
	expect(say("="), "5/9", "<code>7-8</code>")
	expect(say("="), "6/9", "<code>1</code>")
	expect(say("="), "7/9", "<code>950</code>")
	expect(say("800"), "8/9", "<code>star</code>")
	expect(say("fin"), "prix sous 800 €", "vol direct star alliance sous 1300 €", "Enregistrer ces modifications du suivi n°1")
	reply := say("oui")
	expect(reply, "Suivi n°1 modifié")
	if strings.Contains(reply, "zéro") {
		t.Fatalf("history reset for a price change: %q", reply)
	}
	w, _ := b.Store.Watch(ctx, chat, id)
	if w.History != before.History || !w.NextRun.Equal(before.NextRun) || !strings.Contains(w.Config, "target_price: 800") {
		t.Fatalf("after price edit: %+v", w)
	}

	// Checking more often moves the next check closer, from the last one.
	say("/modifier 1")
	for i := 0; i < 9; i++ { // name … direct target
		say("=")
	}
	expect(say("1"), "Vérification tous les 1 jour(s)")
	expect(say("oui"), "Prochaine vérification le 02.11")
	w, _ = b.Store.Watch(ctx, chat, id)
	if !w.NextRun.Equal(now.AddDate(0, 0, 1)) || w.EveryDays != 1 {
		t.Fatalf("after frequency edit: %+v", w)
	}

	// New dates and no direct flights: the history starts over and a check is due now.
	say("/modifier 1")
	say("=")
	say("=")
	say("=")
	expect(say("02.12.2026-04.12.2026"), "5/9")
	say("=")
	say("=")
	say("=")
	expect(say("non"), "9/9")
	expect(say("fin"), "départ 02.12.2026–04.12.2026")
	expect(say("oui"), "repart de zéro")
	w, _ = b.Store.Watch(ctx, chat, id)
	if w.History != "" || !w.NextRun.Equal(now) || strings.Contains(w.Config, "watch_direct: true") {
		t.Fatalf("after search edit: %+v", w)
	}

	// Declining at the recap, or another command, leaves the watch unchanged.
	say("/modifier 1")
	expect(say("Osaka"), "2/9")
	say("fin")
	expect(say("non"), "le suivi n°1 reste inchangé")
	say("/modifier 1")
	say("Osaka")
	say("/liste")
	expect(msg.last(), "#1 Tokyo")
	expect(say("/modifier 9"), "Aucun suivi n°9")
}
