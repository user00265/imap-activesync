// Command imap-activesync is the daemon entrypoint: it bridges Exchange
// ActiveSync devices to an IMAP backend.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"imap-activesync/internal/account"
	"imap-activesync/internal/config"
	"imap-activesync/internal/eas"
	"imap-activesync/internal/logger"
	"imap-activesync/internal/secret"
	"imap-activesync/internal/store"
	"imap-activesync/internal/version"
)

// defaultConfigPath is where the daemon looks for its config when -config is
// not given. A missing file is not fatal — env/.env/defaults still apply.
const defaultConfigPath = "/etc/imap-activesync.yaml"

func main() {
	os.Exit(run())
}

func run() int {
	// `version` / `-version` print the version to stdout and exit. This is CLI
	// contract output (parsed by scripts), not a log line, so it deliberately
	// bypasses the logger — the only such bypass besides the logger's own sinks.
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version.String())
		return 0
	}

	configPath := flag.String("config", defaultConfigPath, "path to the YAML configuration file (may be absent)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.String())
		return 0
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		// The real logger's level/format come from the config we just failed to
		// load, so report this one bootstrap failure through a default logger.
		logger.New(logger.LevelInfo, "text").Crit("failed to load configuration", "path", *configPath, "err", err)
		return 1
	}

	lvl, levelErr := logger.ParseLevel(cfg.LogLevel)
	log := logger.New(lvl, cfg.LogFormat)
	if levelErr != nil {
		log.Warn("invalid log level, defaulting to info", "value", cfg.LogLevel)
	}

	log.Notice(fmt.Sprintf("imap-activesync %s (built %s) — starting", version.Version, version.BuildTime),
		"version", version.Version, "revision", version.Revision, "built", version.BuildTime,
		"go", runtime.Version(), "listen", cfg.Listen, "backend", cfg.Backend.IMAPAddress,
	)

	vault, err := secret.NewVault()
	if err != nil {
		log.Crit("failed to initialize secret vault", "err", err)
		return 1
	}

	st, err := store.Open(cfg.DataDir, log)
	if err != nil {
		log.Crit("failed to open store", "err", err)
		return 1
	}
	defer func() { _ = st.Close() }()

	mgr := account.NewManager(cfg, vault, st, log)
	srv := eas.NewServer(cfg, mgr, st, log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mgr.StartGC(ctx)

	// NOTE: WriteTimeout MUST stay unset. The Ping command is a long-poll that
	// holds the response open for up to its heartbeat (minutes); a WriteTimeout
	// would sever it mid-wait. The Ping handler bounds its own duration via the
	// heartbeat timer and the request context. Keep-alives stay enabled (the
	// default); IdleTimeout reaps idle persistent connections between requests
	// (tunable via http.idle_timeout). ReadHeaderTimeout guards slow header
	// senders without affecting the in-flight long-poll.
	// reqCtx is the base context for every inbound request. Cancelling it on
	// shutdown propagates to each request's context — so an in-flight Ping
	// long-poll returns at once instead of being force-killed at the Shutdown
	// deadline (which would log a spurious "graceful shutdown failed" whenever a
	// device is mid-Ping).
	reqCtx, cancelReqs := context.WithCancel(context.Background())
	defer cancelReqs()
	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: cfg.HTTP.ReadHeaderTimeout.Std(),
		IdleTimeout:       cfg.HTTP.IdleTimeout.Std(),
		BaseContext:       func(net.Listener) context.Context { return reqCtx },
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Notice("listening", "addr", cfg.Listen)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	select {
	case err := <-serveErr:
		log.Crit("http server failed", "err", err)
		return 1
	case <-ctx.Done():
		log.Notice("shutdown signal received, stopping")
	}

	// Cancel in-flight request contexts first so long-poll Ping handlers return
	// promptly, then wait for connections to drain.
	cancelReqs()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Error("graceful shutdown failed", "err", err)
	}
	mgr.Close()
	log.Notice("imap-activesync stopped")
	return 0
}
