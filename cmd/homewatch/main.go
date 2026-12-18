// Команда homewatch: стартовая страница и мониторинг для домашнего сервера.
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

	_ "time/tzdata" // база часовых поясов внутри бинарника

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/backup"
	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/domains"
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

// healthTimeout — сколько healthcheck ждёт ответа.
const healthTimeout = 5 * time.Second

const usage = `Использование:
  homewatch serve [-dev]                      запустить сервер
  homewatch import [--mode=merge|replace] FILE  загрузить настройки из YAML (FILE или - для stdin)
  homewatch export                            выгрузить настройки в YAML на stdout
  homewatch backup FILE                       копия без остановки сервера: FILE.zip — база и иконки, иначе только база
  homewatch healthcheck                       проверить /healthz запущенного сервера, код выхода 0 или 1

Переменные окружения:
  HOMEWATCH_ADDR    адрес HTTP-сервера (по умолчанию :8080)
  HOMEWATCH_DATA    каталог с базой и иконками (по умолчанию /data)
  HOMEWATCH_IMPORT  YAML для импорта при первом запуске с пустой базой
  HOMEWATCH_ADMIN_PASSWORD  пароль админки при первом запуске, дальше меняется в админке
  HOMEWATCH_TG_URL  telegram://TOKEN@telegram?chats=ID для канала с url: env:HOMEWATCH_TG_URL
  GOMEMLIMIT, GOGC  память: мягкий лимит (по умолчанию 40MiB) и частота сборки мусора (по умолчанию 50)
`

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(log)
	if err := run(os.Args[1:], log); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "homewatch:", err)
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
	case "-h", "--help", "help":
		fmt.Fprint(os.Stdout, usage)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("неизвестная команда %q", args[0])
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func listenAddr() string { return env("HOMEWATCH_ADDR", ":8080") }

func dataDir() string { return env("HOMEWATCH_DATA", "/data") }

func openStore(ctx context.Context) (*store.Store, error) {
	return store.Open(ctx, filepath.Join(dataDir(), store.FileName))
}

func serve(ctx context.Context, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dev := fs.Bool("dev", false, "читать шаблоны и статику с диска на каждый запрос (запуск из корня репозитория)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tuneMemory(log)

	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	if path := os.Getenv("HOMEWATCH_IMPORT"); path != "" {
		if err := importOnFirstRun(ctx, st, path, log); err != nil {
			return err
		}
	}

	if pw := os.Getenv("HOMEWATCH_ADMIN_PASSWORD"); pw != "" {
		hash, err := admin.HashPassword(pw)
		if err != nil {
			return err
		}
		set, err := st.InitPassword(ctx, hash)
		if err != nil {
			return err
		}
		if set {
			log.Info("пароль админки задан из HOMEWATCH_ADMIN_PASSWORD")
		}
	}

	cfg, err := config.NewHolder(ctx, st)
	if err != nil {
		return err
	}
	snap := cfg.Get()

	// Мониторинг: состояние из базы, писатель результатов, планировщик.
	clk := clock.Real()
	saved, err := st.LoadProbeStates(ctx)
	if err != nil {
		return err
	}
	tracker := state.NewTracker(log)
	writer := st.NewResultWriter(clk, log)
	tracker.SetPersister(writer)

	// Алерты: инциденты пишутся вместе с состоянием пробы, сообщения уходят через outbox.
	var disp *notify.Dispatcher
	engine := alert.New(alert.Options{Store: st, Config: cfg.Get, Clock: clk, Log: log,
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
	// Сохранённая форма сразу меняет расписание проб и открытые страницы.
	cfg.OnChange(func(s *config.Snapshot) {
		sched.Update(s, func() { tracker.Sync(s.Probes, clk.Now()) })
		domainChecker.Wake()
	})
	// Писатель останавливается после планировщика, чтобы дописать последние результаты.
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
		// Начатые отправки завершаются, остальные сообщения уйдут из outbox после запуска.
		stopAlerts()
		alerts.Wait()
	}()

	opts := web.Options{DB: st, Config: cfg, Icons: icons.NewDir(dataDir()), Log: log, Clock: clk,
		Tracker: tracker, Scheduler: sched, Alerts: st, Stats: st,
		Admin: web.AdminOptions{Store: st, NewProber: newProber, Notifier: notifier, Chats: notify.NewChatFinder(clk.Now),
			Getenv: os.Getenv, WakeOutbox: disp.Wake, Cleanup: maintainer.Wake, TempDir: dataDir(),
			Go: func(fn func(context.Context)) { alerts.Go(func() { fn(alertCtx) }) }}}
	if *dev {
		if opts.DevDir, err = os.Getwd(); err != nil {
			return fmt.Errorf("рабочий каталог: %w", err)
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
		log.Info("сервер запущен", "addr", srv.Addr, "data", dataDir(), "dev", *dev)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return fmt.Errorf("http-сервер: %w", err)
	case <-ctx.Done():
	}
	log.Info("остановка")
	shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shCtx); err != nil {
		return fmt.Errorf("остановка http-сервера: %w", err)
	}
	return nil
}

// importOnFirstRun загружает HOMEWATCH_IMPORT, только если база пуста.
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
	log.Info("импорт при первом запуске", "file", path, "changes", len(changes))
	return nil
}

func readDoc(path string) (*yamlio.Document, error) {
	var r io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("открытие %s: %w", path, err)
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
	modeFlag := fs.String("mode", string(yamlio.ModeMerge), "merge — добавить и обновить, replace — заменить всё")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("import: укажите один файл YAML или -")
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
		fmt.Fprintln(os.Stderr, "Изменений нет")
		return nil
	}
	for _, c := range changes {
		fmt.Fprintln(os.Stderr, c)
	}
	fmt.Fprintf(os.Stderr, "Применено изменений: %d (режим %s). Запущенный сервер увидит их после перезапуска.\n", len(changes), mode)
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
		return errors.New("backup: укажите один новый файл, например backup.zip")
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

// healthURL строит адрес /healthz по HOMEWATCH_ADDR. Если сервер слушает все адреса, проверка идёт через localhost.
func healthURL(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("HOMEWATCH_ADDR: %w", err)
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
	// Свой транспорт без прокси из окружения: сервер всегда на этой же машине.
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("healthcheck: код %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
