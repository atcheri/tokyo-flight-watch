package bot

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"time"

	"github.com/atch/tokyo-flight-watch/internal/engine"
	"github.com/atch/tokyo-flight-watch/internal/store"
)

// showHealth answers /sante: the bot's own state, a live check of the user's API key with the
// account's usage (the account API is not billed), and what the user's watches cost.
func (b *Bot) showHealth(ctx context.Context, user store.User) {
	var sb strings.Builder
	sb.WriteString("🩺 <b>État du bot</b>\n")
	if b.Health == nil {
		sb.WriteString("Suivi d'activité désactivé.\n")
	} else {
		s := b.Health.Status()
		if s.Status == "ok" {
			sb.WriteString("✅ Tout fonctionne\n")
		} else {
			sb.WriteString("⚠️ Problème : " + html.EscapeString(strings.Join(s.Problems, " ; ")) + "\n")
		}
		fmt.Fprintf(&sb, "Version : <code>%s</code> · en ligne depuis %s\n",
			html.EscapeString(s.Version), frDuration(time.Duration(s.UptimeSeconds)*time.Second))
		fmt.Fprintf(&sb, "Telegram : dernière réception %s\n", ago(s.LastPollAgo))
		if s.LastPollError != "" {
			fmt.Fprintf(&sb, "Dernière erreur Telegram : <i>%s</i>\n", html.EscapeString(s.LastPollError))
		}
		fmt.Fprintf(&sb, "Planificateur : dernier passage %s\n", ago(s.LastScheduleAgo))
		fmt.Fprintf(&sb, "Depuis le démarrage : %d message(s), %d vérification(s)\n", s.UpdatesHandled, s.WatchChecks)
	}

	ws, err := b.Store.Watches(ctx, user.ChatID)
	if err != nil {
		slog.Error("health: list watches", "chat", user.ChatID, "err", err)
		sb.WriteString("❌ Base de données : erreur de lecture\n")
	} else {
		sb.WriteString("Base de données : OK\n")
	}

	sb.WriteString("\n🔑 <b>API de vols</b>\n")
	perMonth := b.writeAPIHealth(ctx, &sb, user)

	sb.WriteString("\n📋 <b>Vos suivis</b>\n")
	b.writeWatchesHealth(&sb, ws, perMonth)
	b.reply(ctx, user.ChatID, sb.String())
}

// writeAPIHealth checks the key and describes the account. It returns the monthly allowance, 0 if unknown.
func (b *Bot) writeAPIHealth(ctx context.Context, sb *strings.Builder, user store.User) int {
	key, err := b.apiKey(user)
	if err != nil {
		sb.WriteString("❌ " + html.EscapeString(err.Error()) + "\n")
		return 0
	}
	start := time.Now()
	acc, err := b.NewClient(key).Account(ctx)
	elapsed := fmt.Sprintf("%d ms", time.Since(start).Milliseconds())
	if err != nil {
		fmt.Fprintf(sb, "❌ L'API ne répond pas ou refuse la clé (%s) : <i>%s</i>\nChangez de clé avec /cle si besoin.\n",
			elapsed, html.EscapeString(err.Error()))
		return 0
	}
	fmt.Fprintf(sb, "✅ Clé valide · réponse en %s\n", elapsed)
	if acc.PlanName != "" {
		plan := html.EscapeString(acc.PlanName)
		if acc.SearchesPerMonth > 0 {
			plan += fmt.Sprintf(" · %d recherches/mois", acc.SearchesPerMonth)
		}
		sb.WriteString("Offre : " + plan + "\n")
	}
	fmt.Fprintf(sb, "Restantes : <b>%d</b> · utilisées ce mois-ci : %d\n", *acc.SearchesLeft, acc.ThisMonthUsage)
	if acc.RateLimitPerHour > 0 {
		fmt.Fprintf(sb, "Cette heure : %d / %d\n", acc.ThisHourSearches, acc.RateLimitPerHour)
	}
	return acc.SearchesPerMonth
}

func (b *Bot) writeWatchesHealth(sb *strings.Builder, ws []store.Watch, perMonth int) {
	if len(ws) == 0 {
		sb.WriteString("Aucun suivi. /nouveau pour en créer un.\n")
		return
	}
	today := engine.Today(b.now())
	active, paused, monthly := 0, 0, 0
	var next *store.Watch
	var failing []string
	for i, w := range ws {
		if w.Paused {
			paused++
			continue
		}
		active++
		if cfg, err := watchConfig(w.Config); err == nil && w.EveryDays > 0 {
			monthly += (engine.ScanCost(cfg, today)*30 + w.EveryDays - 1) / w.EveryDays
		}
		if next == nil || w.NextRun.Before(next.NextRun) {
			next = &ws[i]
		}
		if w.LastError != "" {
			failing = append(failing, fmt.Sprintf("#%d : %s", w.ID, html.EscapeString(w.LastError)))
		}
	}
	fmt.Fprintf(sb, "%d actif(s), %d en pause\n", active, paused)
	if active > 0 {
		line := fmt.Sprintf("Coût estimé : ≈ %d requêtes par mois (+1 par alerte)", monthly)
		if perMonth > 0 && monthly > perMonth {
			line += fmt.Sprintf(" ⚠️ au-delà des %d de votre offre", perMonth)
		}
		sb.WriteString(line + "\n")
		fmt.Fprintf(sb, "Prochaine vérification : #%d le %s\n", next.ID, next.NextRun.In(paris()).Format("02.01 à 15h04"))
	}
	for _, f := range failing {
		sb.WriteString("⚠️ " + f + "\n")
	}
}

func ago(secs *int64) string {
	if secs == nil {
		return "pas encore"
	}
	return "il y a " + frDuration(time.Duration(*secs)*time.Second)
}

// frDuration writes a duration as "45 s", "3 min 12 s", "2 h 05 min" or "3 j 4 h".
func frDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min %02d s", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h %02d min", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%d j %d h", int(d.Hours())/24, int(d.Hours())%24)
	}
}
