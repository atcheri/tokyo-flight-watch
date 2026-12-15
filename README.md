# tokyo-flight-watch

Deux façons de l'utiliser :
- **Bot Telegram partagé** (`cmd/bot`) : des personnes invitées créent leurs propres suivis depuis Telegram, avec leur propre clé API. Hébergé sur un VPS avec Docker / Coolify. Voir [Bot partagé](#bot-partagé).
- **Tâche GitHub Actions** (`cmd/watch`) : un seul suivi décrit dans `config.yaml`, décrit ci-dessous.

Surveille les prix aller-retour **FRA / CGN / DUS → Tokyo (HND, NRT)** pour un départ entre le 22 mars et le 15 avril 2027 (séjour de 7 à 17 jours), avec les données Google Flights d'une API de recherche de vols (actuellement [SerpApi](https://serpapi.com) ; le fournisseur n'est nommé que dans `internal/flightapi`). Envoie les bonnes affaires sur **Telegram**, avec un résumé périodique. L'e-mail par SMTP reste possible en secours.

## Fonctionnement d'un lancement
1. **Crédits** : vérifie le solde de l'API. S'il est insuffisant, le suivi se met en pause et prévient sur Telegram (une fois par jour).
2. **Scan du calendrier** (`google_flights_calendar`) : toutes les combinaisons de dates sont tarifées, à raison d'une requête par durée de séjour (ou par jour de départ si c'est moins) et par catégorie. Le calendrier n'accepte qu'un aéroport de chaque côté : il est interrogé pour la paire principale (premier aéroport de départ → `preferred_destination`), et la recherche détaillée de chaque alerte compare ensuite tous les aéroports. Une réponse vide est relancée une fois sans le cache de l'API, car Google en renvoie parfois sans raison. Catégories :
   - **toutes compagnies**, au plus `max_stops` escale ;
   - **vols directs** (aller *et* retour) des compagnies `direct_airlines` (Star Alliance), si `watch_direct`.
3. **Signal** : pour chaque catégorie, le prix le plus bas du jour déclenche une alerte s'il est
   - sous la **cible** (`target_price`, `target_price_direct`), **ou**
   - au moins `sensitivity_percent` % sous le **meilleur prix habituel**, c'est-à-dire la médiane des meilleurs prix quotidiens des `typical_window_days` derniers jours (il faut au moins 3 jours d'historique),
   - **et** s'il bat la dernière alerte de la catégorie d'au moins max(`min_improvement_eur`, `min_improvement_percent` %). Une alerte est oubliée quand son tarif a disparu depuis `alert_expiry_runs` lancements.
4. **Vérification** : une recherche détaillée par alerte, avec **les mêmes filtres** que le calendrier, donne la compagnie et l'aéroport. Haneda est retenu, sauf si un autre aéroport est au moins `narita_min_saving` € moins cher. Si elle échoue, l'alerte part quand même avec le prix du calendrier.
5. **Messages** : un message Telegram par lancement (alertes + avertissements). Les échecs de lancement et les scans incomplets sont signalés. Un résumé part tous les `summary_every_days` jours.

## Mise en place
1. Créez un compte sur https://serpapi.com et copiez votre clé (https://serpapi.com/manage-api-key).
2. Telegram : écrivez à **@BotFather**, envoyez `/newbot` et choisissez un nom. Il vous donne un **token**.
3. Envoyez `/start` à votre bot. Lancez ensuite la commande suivante pour obtenir votre `TELEGRAM_CHAT_ID` :
   ```sh
   TELEGRAM_BOT_TOKEN=... go run ./cmd/watch -telegram-chat-id
   ```
4. Dans *Settings → Secrets and variables → Actions* du dépôt GitHub, ajoutez `FLIGHT_API_KEY`, `TELEGRAM_BOT_TOKEN` et `TELEGRAM_CHAT_ID`.
5. Onglet *Actions* → « Tokyo flight watch » → **Run workflow**. Le champ « args » accepte par exemple `-dry-run -summary`.

Le workflow tourne ensuite chaque jour. GitHub décale souvent les tâches planifiées de plusieurs heures. Il commit `state/history.json`, qui contient les statistiques quotidiennes et la mémoire des alertes.

## En local
```sh
export FLIGHT_API_KEY=... TELEGRAM_BOT_TOKEN=... TELEGRAM_CHAT_ID=...
go test ./...
go run ./cmd/watch -dry-run -summary   # scan réel, messages affichés, rien n'est envoyé ni sauvegardé
go run ./cmd/watch -force-notify       # envoie un message même sans offre, pour tester
```

## Quota
Le calendrier des prix de l'API donne une seule durée de séjour par requête : avec 11 durées (7 à 17 jours), un lancement coûte 11 requêtes par catégorie (22 avec les vols directs), plus 1 par alerte, dans la limite de `max_requests_per_run`. L'offre gratuite de SerpApi donne 250 recherches **par mois**, soit une dizaine de lancements : d'où le `cron` de `.github/workflows/watch.yml` réglé sur un lancement tous les 3 jours (`0 6 */3 * *`). Réduire l'écart entre `min_stay_days` et `max_stay_days` réduit le coût. Le résumé indique les crédits restants.

## Bot partagé

Un service Go unique : il reçoit les messages Telegram (long polling, donc ni domaine ni port ouvert), vérifie chaque suivi à sa fréquence et stocke tout dans SQLite (`/data/bot.db`), avec une sauvegarde quotidienne gardée 7 jours dans `/data/backups`. Les clés API des utilisateurs sont chiffrées (AES-256-GCM).

### Déploiement avec Coolify
1. Créez un **nouveau bot** avec @BotFather (`/newbot`) et notez son token.
2. Générez une clé de chiffrement : `openssl rand -base64 32`. **Conservez-la** : sans elle, les clés enregistrées sont illisibles.
3. Dans Coolify : *New Resource* → ce dépôt GitHub (branche `main`) → build pack **Docker Compose** (`docker-compose.yml`).
4. Variables d'environnement :
   - `TELEGRAM_BOT_TOKEN` : le token du nouveau bot
   - `BOT_SECRET_KEY` : la clé de l'étape 2
   - `INVITE_CODE` : un code à partager avec vos proches
   - `MAX_WATCHES` (optionnel) : nombre de suivis par personne, 5 par défaut
   - `LOG_FORMAT` (optionnel) : `text` (par défaut, lignes `clé=valeur`) ou `json` ; `LOG_LEVEL` : `debug`, `info` (par défaut), `warn` ou `error`
   - `ADMIN_CHAT_ID` (optionnel) : votre identifiant de chat Telegram (indiqué par la ligne `new user` des journaux). Les erreurs du bot vous y sont envoyées, au plus une fois par heure. Il faut avoir écrit au moins une fois au bot.
5. Déployez. Les journaux doivent afficher `bot started`. Le volume `bot-data` conserve la base entre les déploiements.

### Utilisation
- Invitez quelqu'un : il ouvre le bot et envoie `/start VOTRE_CODE`.
- `/cle` : il colle sa clé API. Le message est supprimé, la clé vérifiée et stockée chiffrée.
- `/nouveau` : 9 questions (aéroports, dates fixes ou « dans 60-150 jours », durée, escales, prix cibles, vols directs d'une alliance, fréquence). Le coût en requêtes par mois est affiché avant confirmation.
- `/liste`, `/verifier N`, `/bilan N`, `/pause N`, `/reprendre N`, `/supprimer N`, `/credits`, `/oublier`.
- `/sante` (ou `/health`) : état du bot (version, durée de fonctionnement, dernière réception Telegram, dernier passage du planificateur), vérification de la clé API avec l'offre, les recherches restantes et utilisées, et le coût mensuel estimé des suivis. Ne consomme aucune recherche.
- `/modifier N` reprend les questions de `/nouveau` avec les réponses actuelles : `=` garde une réponse, `fin` garde toutes les suivantes. Changer les aéroports, les dates, la durée, les escales ou les vols directs remet l'historique des prix à zéro ; changer le nom, les prix cibles ou la fréquence le conserve.

Chaque vérification coûte, par catégorie, une requête par durée de séjour (ou par jour de départ si c'est moins), plus 1 par alerte. Avec la clé gratuite (250 recherches par mois), choisissez peu de durées de séjour ou une période courte, et une fréquence de quelques jours.

### Liste des aéroports
Les codes saisis sont vérifiés avec une copie des données [OurAirports](https://ourairports.com/data/) (domaine public), intégrée au programme : `internal/airports/airports.csv`, environ 9 000 aéroports. Le bot refuse les codes de ville (PAR, TYO…) et les codes inconnus, propose des aéroports quand on tape un nom de ville, et affiche le nom de chaque aéroport saisi. Pour mettre la liste à jour (quelques fois par an suffit), puis redéployer :
```sh
go generate ./internal/airports
```

### En local
```sh
TELEGRAM_BOT_TOKEN=... BOT_SECRET_KEY=$(openssl rand -base64 32) INVITE_CODE=test DATA_DIR=./data go run ./cmd/bot
```
