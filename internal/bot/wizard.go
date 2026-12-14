package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/atch/tokyo-flight-watch/internal/config"
	"github.com/atch/tokyo-flight-watch/internal/engine"
	"github.com/atch/tokyo-flight-watch/internal/flightapi"
	"github.com/atch/tokyo-flight-watch/internal/notify"
	"github.com/atch/tokyo-flight-watch/internal/store"
)

// wizard is the state of a multi-message input, stored as JSON with the user.
type wizard struct {
	Step      string        `json:"step"`
	Draft     config.Config `json:"draft"`
	EveryDays int           `json:"every_days"`
	// EditID is the watch being edited, 0 when creating one.
	EditID int64 `json:"edit_id,omitempty"`
	// BackToRecap sends the dates step straight back to the recap, after a too-expensive one.
	BackToRecap bool `json:"back_to_recap,omitempty"`
}

const (
	stepKey          = "key"
	stepName         = "name"
	stepOrigins      = "origins"
	stepDestinations = "destinations"
	stepDates        = "dates"
	stepStay         = "stay"
	stepStops        = "stops"
	stepTarget       = "target"
	stepDirect       = "direct"
	stepTargetDirect = "target_direct"
	stepEvery        = "every"
	stepConfirm      = "confirm"
)

var prompts = map[string]string{
	stepKey: "Collez votre clé API (sur " + flightapi.KeyURL + "). " +
		"Je supprimerai votre message aussitôt et la clé sera stockée chiffrée.",
	stepName:         "1/9 – Quel nom pour ce suivi ? (par exemple <i>Tokyo printemps</i>)",
	stepOrigins:      "2/9 – Aéroports de départ ? Codes à 3 lettres, par exemple <code>FRA, CGN, DUS</code>",
	stepDestinations: "3/9 – Aéroports d'arrivée ? Le premier est votre préféré, par exemple <code>HND, NRT</code>",
	stepDates: "4/9 – Quand voulez-vous partir ?\n" +
		"• des dates fixes : <code>22.03.2027-15.04.2027</code> (première et dernière date de départ possibles)\n" +
		"• ou une période glissante : <code>dans 60-150 jours</code>",
	stepStay:  "5/9 – Durée du séjour en jours ? Par exemple <code>10-14</code> ou <code>12±3</code>",
	stepStops: "6/9 – Nombre d'escales maximum ? <code>0</code> (direct), <code>1</code> ou <code>2</code>",
	stepTarget: "7/9 – Prix cible en € (aller-retour par personne) ? Je préviens dès qu'un prix passe dessous. " +
		"Répondez <code>non</code> pour être prévenu seulement quand un prix est nettement sous le prix habituel.",
	stepDirect: "8/9 – Surveiller aussi les <b>vols directs</b> (aller et retour) d'une alliance ? " +
		"<code>star</code>, <code>oneworld</code>, <code>skyteam</code> ou <code>non</code>",
	stepTargetDirect: "8/9 – Prix cible en € pour ces vols directs ? (ou <code>non</code>)",
	stepEvery:        "9/9 – Vérifier tous les combien de jours ? (1 à 7 ; chaque vérification consomme des crédits API)",
}

func (b *Bot) startWizard(ctx context.Context, user store.User) {
	ws, err := b.Store.Watches(ctx, user.ChatID)
	if err != nil {
		slog.Error("count watches", "chat", user.ChatID, "err", err)
		b.reply(ctx, user.ChatID, "⚠️ Erreur interne, réessayez plus tard.")
		return
	}
	if len(ws) >= b.maxWatches() {
		b.reply(ctx, user.ChatID, fmt.Sprintf("Vous avez déjà %d suivis (maximum). Supprimez-en un avec /supprimer N.", len(ws)))
		return
	}
	intro := "Créons un suivi. /annuler à tout moment.\n\n"
	if len(user.APIKey) == 0 {
		intro = "ℹ️ Pensez à enregistrer votre clé API avec /cle, sans quoi le suivi ne pourra pas tourner.\n\n" + intro
	}
	b.setWizard(ctx, user.ChatID, &wizard{Step: stepName, Draft: config.Default()})
	b.reply(ctx, user.ChatID, intro+prompts[stepName])
}

func (b *Bot) handleWizard(ctx context.Context, user store.User, u notify.Update) {
	var wz wizard
	if err := json.Unmarshal([]byte(user.Wizard), &wz); err != nil {
		b.setWizard(ctx, user.ChatID, nil)
		b.reply(ctx, user.ChatID, "La saisie a été réinitialisée. /nouveau pour recommencer.")
		return
	}
	if wz.Step == stepKey {
		b.setWizard(ctx, user.ChatID, nil)
		b.saveKey(ctx, u, u.Text)
		return
	}

	answered := wz.Step
	next, err := b.advance(&wz, u.Text)
	if err != nil {
		b.reply(ctx, user.ChatID, "❌ "+html.EscapeString(err.Error())+"\n\n"+b.prompt(wz, wz.Step))
		return
	}
	switch next {
	case "":
		b.setWizard(ctx, user.ChatID, nil)
		if wz.EditID != 0 {
			b.reply(ctx, user.ChatID, fmt.Sprintf("Modification annulée : le suivi n°%d reste inchangé.", wz.EditID))
		} else {
			b.reply(ctx, user.ChatID, "Création annulée. /nouveau pour recommencer.")
		}
	case "save":
		b.setWizard(ctx, user.ChatID, nil)
		if wz.EditID != 0 {
			b.updateWatch(ctx, user.ChatID, wz)
		} else {
			b.createWatch(ctx, user.ChatID, wz)
		}
	case stepConfirm:
		wz.Step, wz.BackToRecap = stepConfirm, false
		text, ok := b.recap(wz)
		if !ok {
			wz.Step, wz.BackToRecap = stepDates, true // too many requests per check: narrow the dates
		}
		b.setWizard(ctx, user.ChatID, &wz)
		b.reply(ctx, user.ChatID, text)
	default:
		wz.Step = next
		b.setWizard(ctx, user.ChatID, &wz)
		text := b.prompt(wz, next)
		switch answered { // echo the airport names so a wrong code is noticed at once
		case stepOrigins:
			text = html.EscapeString(airportLines(wz.Draft.Origins)) + "\n\n" + text
		case stepDestinations:
			text = html.EscapeString(airportLines(wz.Draft.Destinations)) + "\n\n" + text
		}
		b.reply(ctx, user.ChatID, text)
	}
}

// Answers that keep the current value while editing a watch.
const (
	keepWord     = "="   // keep this answer
	keepRestWord = "fin" // keep every remaining answer and go to the recap
)

// advance applies an answer to the draft and returns the next step: a step name,
// "save" to save the watch, or "" when the user declined at confirmation.
func (b *Bot) advance(wz *wizard, answer string) (string, error) {
	if _, known := prompts[wz.Step]; !known && wz.Step != stepConfirm {
		return "", fmt.Errorf("étape inconnue, /annuler puis /nouveau")
	}
	if wz.Step == stepConfirm {
		switch {
		case isYes(answer):
			return "save", nil
		case isNo(answer):
			return "", nil
		}
		if wz.EditID != 0 {
			return "", fmt.Errorf("répondez oui pour enregistrer les modifications, ou non pour les abandonner")
		}
		return "", fmt.Errorf("répondez oui pour créer le suivi, ou non pour annuler")
	}
	if wz.EditID != 0 {
		switch normalize(answer) {
		case keepWord:
			return wz.after(), nil
		case keepRestWord:
			return stepConfirm, nil
		}
	}
	if err := b.apply(wz, answer); err != nil {
		return "", err
	}
	return wz.after(), nil
}

// apply reads the answer to the current step into the draft.
func (b *Bot) apply(wz *wizard, answer string) error {
	d := &wz.Draft
	switch wz.Step {
	case stepName:
		name := strings.TrimSpace(answer)
		if name == "" || len([]rune(name)) > 40 {
			return fmt.Errorf("un nom de 1 à 40 caractères")
		}
		d.Name = name
	case stepOrigins:
		codes, err := parseAirports(answer)
		if err != nil {
			return err
		}
		d.Origins = codes
	case stepDestinations:
		codes, err := parseAirports(answer)
		if err != nil {
			return err
		}
		d.Destinations, d.PreferredDestination = codes, codes[0]
	case stepDates:
		w, err := parseWindow(answer, engine.Today(b.now()))
		if err != nil {
			return err
		}
		d.DepartureFrom, d.DepartureTo, d.DepartureInDaysMin, d.DepartureInDaysMax = w.From, w.To, w.InMin, w.InMax
	case stepStay:
		lo, hi, err := parseRange(answer)
		if err != nil {
			return err
		}
		d.MinStayDays, d.MaxStayDays = lo, hi
	case stepStops:
		n, err := parseStops(answer)
		if err != nil {
			return err
		}
		d.MaxStops = n
	case stepTarget:
		p, err := parsePrice(answer)
		if err != nil {
			return err
		}
		d.TargetPrice = p
	case stepDirect:
		a, err := parseAlliance(answer)
		if err != nil {
			return err
		}
		d.WatchDirect, d.DirectAirlines = a != "", a
		if a == "" {
			d.TargetPriceDirect = 0
		}
	case stepTargetDirect:
		p, err := parsePrice(answer)
		if err != nil {
			return err
		}
		d.TargetPriceDirect = p
	case stepEvery:
		n, err := parseEvery(answer)
		if err != nil {
			return err
		}
		wz.EveryDays = n
		d.SummaryEveryDays = max(7, n)
	}
	return nil
}

// after returns the step that follows the current one, given the answers so far.
func (wz *wizard) after() string {
	switch wz.Step {
	case stepName:
		return stepOrigins
	case stepOrigins:
		return stepDestinations
	case stepDestinations:
		return stepDates
	case stepDates:
		if wz.BackToRecap {
			return stepConfirm // dates changed after a too-expensive recap
		}
		return stepStay
	case stepStay:
		return stepStops
	case stepStops:
		return stepTarget
	case stepTarget:
		return stepDirect
	case stepDirect:
		if wz.Draft.WatchDirect {
			return stepTargetDirect
		}
		return stepEvery
	case stepTargetDirect:
		return stepEvery
	}
	return stepConfirm
}

// prompt is the question for step; while editing, it adds the current answer and how to keep it.
func (b *Bot) prompt(wz wizard, step string) string {
	text := prompts[step]
	if wz.EditID == 0 || step == stepKey || step == stepConfirm {
		return text
	}
	if cur := currentAnswer(wz, step); cur != "" {
		text += "\n\nActuellement : <code>" + html.EscapeString(cur) + "</code>"
	}
	return text + "\n<code>" + keepWord + "</code> pour garder, <code>" + keepRestWord + "</code> pour garder tout le reste."
}

var allianceAnswers = map[string]string{"STAR_ALLIANCE": "star", "ONEWORLD": "oneworld", "SKYTEAM": "skyteam"}

// currentAnswer writes the draft's value for step the way the user would type it.
func currentAnswer(wz wizard, step string) string {
	d := wz.Draft
	price := func(p int) string {
		if p <= 0 {
			return "non"
		}
		return strconv.Itoa(p)
	}
	switch step {
	case stepName:
		return d.Name
	case stepOrigins:
		return strings.Join(d.Origins, ", ")
	case stepDestinations:
		return strings.Join(d.Destinations, ", ")
	case stepDates:
		if d.DepartureFrom != "" {
			return frenchDate(d.DepartureFrom) + "-" + frenchDate(d.DepartureTo)
		}
		return fmt.Sprintf("dans %d-%d jours", d.DepartureInDaysMin, d.DepartureInDaysMax)
	case stepStay:
		return fmt.Sprintf("%d-%d", d.MinStayDays, d.MaxStayDays)
	case stepStops:
		return strconv.Itoa(d.MaxStops)
	case stepTarget:
		return price(d.TargetPrice)
	case stepDirect:
		if !d.WatchDirect {
			return "non"
		}
		if a, ok := allianceAnswers[strings.ToUpper(d.DirectAirlines)]; ok {
			return a
		}
		return d.DirectAirlines
	case stepTargetDirect:
		return price(d.TargetPriceDirect)
	case stepEvery:
		return strconv.Itoa(wz.EveryDays)
	}
	return ""
}

func frenchDate(iso string) string {
	if t, err := time.Parse(dateLayout, iso); err == nil {
		return t.Format("02.01.2006")
	}
	return iso
}

// recap describes the draft with its cost. ok is false when a check would need more
// requests than allowed, in which case the text asks for narrower dates.
func (b *Bot) recap(wz wizard) (text string, ok bool) {
	cfg := wz.Draft
	if err := cfg.Validate(); err != nil {
		return "❌ " + html.EscapeString(err.Error()) + "\n\n" + b.prompt(wz, stepDates), false
	}
	cost := engine.ScanCost(&cfg, engine.Today(b.now()))
	if cost > cfg.MaxRequestsPerRun {
		return fmt.Sprintf("❌ Cette période est trop large : il faudrait %d requêtes par vérification (maximum %d). "+
			"Réduisez la période de départ ou l'écart de durée de séjour.\n\n%s", cost, cfg.MaxRequestsPerRun, b.prompt(wz, stepDates)), false
	}

	var rules []string
	if cfg.TargetPrice > 0 {
		rules = append(rules, fmt.Sprintf("prix sous %d €", cfg.TargetPrice))
	}
	if cfg.WatchDirect && cfg.TargetPriceDirect > 0 {
		rules = append(rules, fmt.Sprintf("%s sous %d €", strings.ToLower(cfg.DirectLabel()), cfg.TargetPriceDirect))
	}
	rules = append(rules, fmt.Sprintf("prix au moins %d %% sous le meilleur prix habituel", cfg.SensitivityPercent))
	perMonth := (cost*30 + wz.EveryDays - 1) / wz.EveryDays
	question := "Créer ce suivi ? (oui / non)"
	if wz.EditID != 0 {
		question = fmt.Sprintf("Enregistrer ces modifications du suivi n°%d ? (oui / non)", wz.EditID)
	}

	return fmt.Sprintf("<b>%s</b>\n%s\n\nAlerte si : %s.\nVérification tous les %d jour(s), résumé tous les %d jours.\n\n"+
		"Coût : %d requête(s) API par vérification (+1 par alerte), soit environ <b>%d par mois</b>.\n\n%s",
		html.EscapeString(cfg.Name), html.EscapeString(cfg.Describe()), strings.Join(rules, " ; "),
		wz.EveryDays, cfg.SummaryEveryDays, cost, perMonth, question), true
}

func (b *Bot) createWatch(ctx context.Context, chatID int64, wz wizard) {
	data, err := wz.Draft.Marshal()
	if err != nil {
		slog.Error("marshal watch config", "chat", chatID, "err", err)
		b.reply(ctx, chatID, "⚠️ Erreur interne, réessayez plus tard.")
		return
	}
	now := b.now()
	id, err := b.Store.CreateWatch(ctx, store.Watch{
		ChatID: chatID, Config: string(data), EveryDays: wz.EveryDays, NextRun: now, CreatedAt: now,
	})
	if err != nil {
		slog.Error("create watch", "chat", chatID, "err", err)
		b.reply(ctx, chatID, "⚠️ Erreur interne, réessayez plus tard.")
		return
	}
	described := wz.Draft
	_ = described.Validate() // parses the dates Describe prints; already validated at the recap
	slog.Info("watch created", "watch", id, "chat", chatID, "config", described.Describe(), "every_days", wz.EveryDays)
	b.reply(ctx, chatID, fmt.Sprintf("✅ Suivi n°%d créé. La première vérification a lieu dans quelques minutes ; "+
		"je vous écris dès qu'un prix intéressant apparaît, et un résumé arrive après la première vérification.", id))
}

// startEdit runs the wizard again on an existing watch, with its answers as defaults.
func (b *Bot) startEdit(ctx context.Context, chatID int64, arg string) {
	w, ok := b.watchFromArg(ctx, chatID, arg)
	if !ok {
		return
	}
	cfg, err := watchConfig(w.Config)
	if err != nil {
		b.reply(ctx, chatID, fmt.Sprintf("La configuration du suivi n°%d est illisible : supprimez-le avec /supprimer %d et recréez-le.", w.ID, w.ID))
		return
	}
	wz := wizard{Step: stepName, Draft: *cfg, EveryDays: w.EveryDays, EditID: w.ID}
	b.setWizard(ctx, chatID, &wz)
	b.reply(ctx, chatID, fmt.Sprintf("Modifions le suivi n°%d. /annuler à tout moment.\n\n", w.ID)+b.prompt(wz, stepName))
}

// searchKey identifies what a watch searches. When it changes, the price history no longer applies.
func searchKey(c config.Config) string {
	return fmt.Sprint(c.Origins, c.Destinations, c.DepartureFrom, c.DepartureTo, c.DepartureInDaysMin, c.DepartureInDaysMax,
		c.MinStayDays, c.MaxStayDays, c.MaxStops, c.Adults, c.WatchDirect, strings.ToUpper(c.DirectAirlines))
}

func (b *Bot) updateWatch(ctx context.Context, chatID int64, wz wizard) {
	w, err := b.Store.Watch(ctx, chatID, wz.EditID)
	if errors.Is(err, store.ErrNotFound) {
		b.reply(ctx, chatID, fmt.Sprintf("Le suivi n°%d n'existe plus. Voir /liste.", wz.EditID))
		return
	}
	data, mErr := wz.Draft.Marshal()
	if err != nil || mErr != nil {
		slog.Error("update watch", "watch", wz.EditID, "chat", chatID, "err", errors.Join(err, mErr))
		b.reply(ctx, chatID, "⚠️ Erreur interne, réessayez plus tard.")
		return
	}
	old, oldErr := watchConfig(w.Config)
	searchChanged := oldErr != nil || searchKey(*old) != searchKey(wz.Draft)
	everyChanged := w.EveryDays != wz.EveryDays
	now := b.now()
	w.Config, w.EveryDays = string(data), wz.EveryDays

	text := fmt.Sprintf("✅ Suivi n°%d modifié.", w.ID)
	switch {
	case searchChanged:
		w.History, w.LastError, w.NextRun = "", "", now
		text += " La recherche a changé : l'historique des prix repart de zéro, " +
			"et une vérification a lieu dans quelques minutes, suivie d'un résumé."
	case everyChanged && !w.LastRun.IsZero():
		w.NextRun = w.LastRun.AddDate(0, 0, w.EveryDays)
		if w.NextRun.Before(now) {
			w.NextRun = now
		}
		text += " Prochaine vérification le " + w.NextRun.In(paris()).Format("02.01 à 15h04") + "."
	}
	if w.Paused {
		text += fmt.Sprintf(" Il est en pause : /reprendre %d pour le relancer.", w.ID)
	}
	if err := b.Store.SaveWatch(ctx, w); err != nil {
		slog.Error("save edited watch", "watch", w.ID, "chat", chatID, "err", err)
		b.reply(ctx, chatID, "⚠️ Erreur interne, réessayez plus tard.")
		return
	}
	described := wz.Draft
	_ = described.Validate()
	slog.Info("watch edited", "watch", w.ID, "chat", chatID, "config", described.Describe(),
		"every_days", w.EveryDays, "history_reset", searchChanged)
	b.reply(ctx, chatID, text)
}
