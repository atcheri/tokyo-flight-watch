// Command bot runs the shared Telegram flight-watch bot: invited users register their own
// flight API key and create watches, which are checked on their schedule.
//
// Environment:
//
//	TELEGRAM_BOT_TOKEN  token from @BotFather (required)
//	BOT_SECRET_KEY      base64 32-byte key encrypting users' API keys, e.g. `openssl rand -base64 32` (required)
//	INVITE_CODE         code new users send with /start (required)
//	DATA_DIR            directory for the database and its daily backups (default /data)
//	MAX_WATCHES         watches per user (default 5)
//	LOG_FORMAT          text (default) or json; LOG_LEVEL: debug, info (default), warn or error
//	ADMIN_CHAT_ID       Telegram chat that receives error alerts, at most one per hour (optional)
//	HEALTH_ADDR         address of the health endpoint GET /healthz (default :8080, "off" to disable)
//	HEARTBEAT_INTERVAL  how often to log a heartbeat line, e.g. 5m (default 5m, 0 to disable)
//
// `bot -healthcheck` queries the local health endpoint and exits 0 when healthy, for the
// Docker health check (the image has no shell, curl or wget).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // Europe/Paris in minimal containers

	"github.com/atch/tokyo-flight-watch/internal/bot"
	"github.com/atch/tokyo-flight-watch/internal/flightapi"
	"github.com/atch/tokyo-flight-watch/internal/logging"
	"github.com/atch/tokyo-flight-watch/internal/notify"
	"github.com/atch/tokyo-flight-watch/internal/secret"
	"github.com/atch/tokyo-flight-watch/internal/store"
)

const (
	scheduleInterval = 2 * time.Minute
	alertEvery       = time.Hour
	backupsKept      = 7
)

// version is set at build time with -ldflags "-X main.version=<commit>".
var version = ""

func main() {
	healthcheck := flag.Bool("healthcheck", false, "query the local health endpoint and exit 0 when healthy")
	flag.Parse()
	healthAddr := envOr("HEALTH_ADDR", ":8080")
	if *healthcheck {
		os.Exit(probe(healthAddr))
	}

	logging.Setup()
	started := time.Now()
	slog.Info("bot starting", "version", buildVersion(), "go", runtime.Version(), "pid", os.Getpid())
	token := mustEnv("TELEGRAM_BOT_TOKEN")
	invite := mustEnv("INVITE_CODE")
	box, err := secret.New(mustEnv("BOT_SECRET_KEY"))
	if err != nil {
		logging.Fatal("invalid BOT_SECRET_KEY", "err", err)
	}
	dataDir := envOr("DATA_DIR", "/data")
	maxWatches, _ := strconv.Atoi(os.Getenv("MAX_WATCHES"))

	if err := os.MkdirAll(filepath.Join(dataDir, "backups"), 0o700); err != nil {
		logging.Fatal("create data directory", "dir", dataDir, "err", err)
	}
	st, err := store.Open(filepath.Join(dataDir, "bot.db"))
	if err != nil {
		logging.Fatal("open database", "err", err)
	}
	defer st.Close()
	slog.Info("database opened", "path", filepath.Join(dataDir, "bot.db"))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tg := notify.NewTelegram(token, "")
	adminChat := os.Getenv("ADMIN_CHAT_ID")
	if adminChat != "" {
		alerts := logging.NewAlertHandler(slog.Default().Handler(), alertEvery, func(text string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return tg.SendTo(ctx, adminChat, text)
		})
		slog.SetDefault(slog.New(alerts))
	}
	if err := tg.SetCommands(ctx, bot.Commands); err != nil {
		slog.Warn("set command menu", "err", err)
	}
	// Long polling waits up to 50 s per call, then retries 5 s after an error.
	health := bot.NewHealth(buildVersion(), 3*time.Minute, 3*scheduleInterval+5*time.Minute)
	b := &bot.Bot{
		Msg: tg, Store: st, Box: box, InviteCode: invite, MaxWatches: maxWatches,
		NewClient: flightapi.NewClient, Health: health,
	}

	heartbeat, err := time.ParseDuration(envOr("HEARTBEAT_INTERVAL", "5m"))
	if err != nil {
		logging.Fatal("invalid HEARTBEAT_INTERVAL", "value", os.Getenv("HEARTBEAT_INTERVAL"), "err", err)
	}
	if heartbeat > 0 {
		go health.Heartbeat(ctx, heartbeat)
	}
	if healthAddr != "off" {
		go serveHealth(ctx, healthAddr, health)
	}
	go b.Schedule(ctx, scheduleInterval)
	go backups(ctx, st, filepath.Join(dataDir, "backups"))
	slog.Info("bot started", "version", buildVersion(), "data_dir", dataDir, "schedule_every", scheduleInterval,
		"max_watches", maxWatches, "error_alerts", adminChat != "", "health_addr", healthAddr, "heartbeat_every", heartbeat,
		"startup", time.Since(started).Round(time.Millisecond))
	b.Serve(ctx, tg)
	slog.Info("bot stopped", "uptime", time.Since(started).Round(time.Second))
}

// serveHealth runs the health endpoint until ctx is cancelled.
func serveHealth(ctx context.Context, addr string, h http.Handler) {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	slog.Info("health endpoint listening", "addr", addr, "path", "/healthz")
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("health endpoint", "addr", addr, "err", err)
	}
}

// probe queries the health endpoint on this host and returns the exit status.
func probe(addr string) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || addr == "off" {
		fmt.Fprintln(os.Stderr, "health endpoint disabled or invalid HEALTH_ADDR:", addr)
		return 1
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, "health check failed:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "health check: status", resp.Status)
		return 1
	}
	return 0
}

// buildVersion is the commit the binary was built from, or "unknown".
func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				return s.Value[:7]
			}
		}
	}
	return "unknown"
}

// backups writes a copy of the database every day and keeps the last few.
func backups(ctx context.Context, st *store.Store, dir string) {
	for {
		path := filepath.Join(dir, "bot-"+time.Now().UTC().Format("2006-01-02")+".db")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if err := st.Backup(ctx, path); err != nil {
				slog.Error("backup", "path", path, "err", err)
			}
		}
		old, _ := filepath.Glob(filepath.Join(dir, "bot-*.db"))
		sort.Strings(old)
		for len(old) > backupsKept {
			os.Remove(old[0])
			old = old[1:]
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(6 * time.Hour):
		}
	}
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		logging.Fatal("missing environment variable", "name", key)
	}
	return v
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
