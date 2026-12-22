// Command ductdash is a start page and uptime monitor for a home server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "time/tzdata" // time zone database inside the binary

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/backup"
	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/domains"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/scheduler"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
	"github.com/HoskeOwl/ductdash/internal/web"
	"github.com/HoskeOwl/ductdash/internal/web/admin"
	"github.com/HoskeOwl/ductdash/internal/yamlio"
)

// healthTimeout is how long healthcheck waits for a response.
const healthTimeout = 5 * time.Second

const usage = `Usage:
  ductdash serve [-dev]                         start the server
  ductdash import [--mode=merge|replace] FILE   load settings from YAML (FILE, or - for stdin)
  ductdash export                               write settings as YAML to stdout
  ductdash backup FILE                          copy without stopping the server: FILE.zip has the database and icons, any other name the database only
  ductdash healthcheck                          check /healthz of a running server, exit code 0 or 1
  ductdash version                              print the version

Environment variables:
  DUCTDASH_ADDR             HTTP server address (default :8080)
  DUCTDASH_DATA             directory for the database and icons (default /data)
  DUCTDASH_IMPORT           YAML to import on the first start with an empty database
  DUCTDASH_ADMIN_PASSWORD   admin password for the first start, changed in the admin panel afterwards
  DUCTDASH_LANG             site and notification language until one is chosen in the admin panel, for example ru (default en)
  DUCTDASH_TG_URL           telegram://TOKEN@telegram?chats=ID for a channel with url: env:DUCTDASH_TG_URL
  GOMEMLIMIT, GOGC          memory: soft limit (default 40MiB) and garbage collection rate (default 50)
`

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(log)
	if err := run(os.Args[1:], log); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "ductdash:", err)
		os.Exit(1)
	}
}

func run(args []string, log *slog.Logger) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return flag.ErrHelp
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch args[0] {
	case "serve":
		return serve(ctx, args[1:], log)
	case "import":
		return importCmd(ctx, args[1:])
	case "export":
		return exportCmd(ctx, args[1:])
	case "backup":
		return backupCmd(ctx, args[1:])
	case "healthcheck":
		return healthcheckCmd(ctx, args[1:])
	case "version", "-version", "--version":
		fmt.Fprintln(os.Stdout, appVersion())
		return nil
	case "-h", "--help", "help":
		fmt.Fprint(os.Stdout, usage)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func listenAddr() string { return env("DUCTDASH_ADDR", ":8080") }

func dataDir() string { return env("DUCTDASH_DATA", "/data") }

func openStore(ctx context.Context) (*store.Store, error) {
	return store.Open(ctx, filepath.Join(dataDir(), store.FileName))
}

func serve(ctx context.Context, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dev := fs.Bool("dev", false, "read templates and static files from disk on every request (run from the repository root)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tuneMemory(log)

	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	if path := os.Getenv("DUCTDASH_IMPORT"); path != "" {
		if err := importOnFirstRun(ctx, st, path, log); err != nil {
			return err
		}
	}

	if pw := os.Getenv("DUCTDASH_ADMIN_PASSWORD"); pw != "" {
		hash, err := admin.HashPassword(pw)
		if err != nil {
			return err
		}
		set, err := st.InitPassword(ctx, hash)
		if err != nil {
			return err
		}
		if set {
			log.Info("admin password set from DUCTDASH_ADMIN_PASSWORD")
		}
	}

	cfg, err := config.NewHolder(ctx, st)
	if err != nil {
		return err
	}
	snap := cfg.Get()

	// Monitoring: state from the database, result writer, scheduler.
	clk := clock.Real()
	saved, err := st.LoadProbeStates(ctx)
	if err != nil {
		return err
	}
	tracker := state.NewTracker(log)
	writer := st.NewResultWriter(clk, log)
	tracker.SetPersister(writer)

	locales := i18n.Load(filepath.Join(dataDir(), i18n.DirName), log)
	if lang := os.Getenv("DUCTDASH_LANG"); lang != "" {
		// A typo in the language must not stop monitoring.
		if err := locales.SetDefault(lang); err != nil {
			log.Warn("DUCTDASH_LANG ignored", "err", err)
		}
	}

	// Alerts: incidents are written together with the probe state, messages go out through the outbox.
	var disp *notify.Dispatcher
	engine := alert.New(alert.Options{Store: st, Config: cfg.Get, Clock: clk, Log: log,
		Locale:  func() *i18n.Locale { return locales.Pick(cfg.Get().Settings.Language) },
		Changed: func() { disp.Wake(); tracker.Touch() }})
	notifier := notify.NewShoutrrr()
	disp = notify.NewDispatcher(notify.DispatcherOptions{Queue: st, Notifier: notifier, Clock: clk, Log: log,
		Silent: engine.Silent, Changed: tracker.Touch})
	writer.SetAlerter(engine)
	tracker.Init(snap.Probes, saved, clk.Now())
	recent, err := st.RecentResults(ctx, state.RecentLimit)
	if err != nil {
		return err
	}
	tracker.SetRecent(recent)

	maintainer := st.NewMaintainer(cfg.Get, clk, log)
	domainChecker := domains.NewChecker(domains.Options{Store: st, Config: cfg.Get, Lookup: domains.NewClient(), Clock: clk, Log: log})

	transports := probe.NewTransports()
	defer transports.CloseIdle()
	newProber := scheduler.NewFactory(transports, clk.Now)
	sched := scheduler.New(scheduler.Options{
		Clock:     clk,
		Log:       log,
		Recorder:  tracker,
		NewProber: newProber,
	})
	// A saved form immediately changes the probe schedule and the open pages.
	cfg.OnChange(func(s *config.Snapshot) {
		sched.Update(s, func() { tracker.Sync(s.Probes, clk.Now()) })
		domainChecker.Wake()
	})
	// The writer stops after the scheduler so that it can write the last results.
	writerCtx, stopWriter := context.WithCancel(context.WithoutCancel(ctx))
	writerDone := make(chan struct{})
	go func() { defer close(writerDone); writer.Run(writerCtx) }()
	schedCtx, stopSched := context.WithCancel(ctx)
	schedDone := make(chan struct{})
	go func() { defer close(schedDone); sched.Run(schedCtx, snap) }()
	var alerts sync.WaitGroup
	alertCtx, stopAlerts := context.WithCancel(ctx)
	alerts.Go(func() { engine.Run(alertCtx) })
	alerts.Go(func() { disp.Run(alertCtx) })
	alerts.Go(func() { maintainer.Run(alertCtx) })
	alerts.Go(func() { domainChecker.Run(alertCtx) })
	defer func() {
		stopSched()
		<-schedDone
		stopWriter()
		<-writerDone
		// Sends in progress are completed, the remaining messages leave the outbox after the next start.
		stopAlerts()
		alerts.Wait()
	}()

	opts := web.Options{DB: st, Config: cfg, Locales: locales, Icons: icons.NewDir(dataDir()), Log: log, Clock: clk, Version: appVersion(),
		Tracker: tracker, Scheduler: sched, Alerts: st, Stats: st,
		Admin: web.AdminOptions{Store: st, NewProber: newProber, Notifier: notifier, Chats: notify.NewChatFinder(clk.Now),
			Getenv: os.Getenv, WakeOutbox: disp.Wake, Cleanup: maintainer.Wake, TempDir: dataDir(),
			Go: func(fn func(context.Context)) { alerts.Go(func() { fn(alertCtx) }) }}}
	if *dev {
		if opts.DevDir, err = os.Getwd(); err != nil {
			return fmt.Errorf("working directory: %w", err)
		}
	}
	h, err := web.NewHandler(opts)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              listenAddr(),
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 1)
	go func() {
		log.Info("server started", "version", appVersion(), "addr", srv.Addr, "data", dataDir(), "dev", *dev)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shCtx); err != nil {
		return fmt.Errorf("http server shutdown: %w", err)
	}
	return nil
}

// importOnFirstRun loads DUCTDASH_IMPORT only if the database is empty.
func importOnFirstRun(ctx context.Context, st *store.Store, path string, log *slog.Logger) error {
	empty, err := st.IsEmpty(ctx)
	if err != nil || !empty {
		return err
	}
	doc, err := readDoc(path)
	if err != nil {
		return err
	}
	changes, err := yamlio.Import(ctx, st, doc, yamlio.ModeReplace)
	if err != nil {
		return err
	}
	log.Info("first-run import", "file", path, "changes", len(changes))
	return nil
}

func readDoc(path string) (*yamlio.Document, error) {
	var r io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("opening %s: %w", path, err)
		}
		defer f.Close()
		r = f
	}
	doc, err := yamlio.Decode(r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return doc, nil
}

func importCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	modeFlag := fs.String("mode", string(yamlio.ModeMerge), "merge: add and update, replace: replace everything")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("import: specify one YAML file or -")
	}
	mode, err := yamlio.ParseMode(*modeFlag)
	if err != nil {
		return err
	}
	doc, err := readDoc(fs.Arg(0))
	if err != nil {
		return err
	}
	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	changes, err := yamlio.Import(ctx, st, doc, mode)
	if err != nil {
		return err
	}
	if len(changes) == 0 {
		fmt.Fprintln(os.Stderr, "No changes")
		return nil
	}
	for _, c := range changes {
		fmt.Fprintln(os.Stderr, c)
	}
	fmt.Fprintf(os.Stderr, "Changes applied: %d (mode %s). A running server will pick them up after a restart.\n", len(changes), mode)
	return nil
}

func exportCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	snap, err := st.LoadSnapshot(ctx)
	if err != nil {
		return err
	}
	return yamlio.Encode(os.Stdout, yamlio.FromSnapshot(snap))
}

func backupCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("backup: specify one new file, for example backup.zip")
	}
	return backup.ToFile(ctx, dataDir(), fs.Arg(0), clock.Real().Now())
}

func healthcheckCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	u, err := healthURL(listenAddr())
	if err != nil {
		return err
	}
	return checkHealth(ctx, u)
}

// healthURL builds the /healthz address from DUCTDASH_ADDR. If the server listens on all addresses, the check goes through localhost.
func healthURL(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("DUCTDASH_ADDR: %w", err)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}

func checkHealth(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	// A separate transport without the proxy from the environment: the server is always on this machine.
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("healthcheck: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
