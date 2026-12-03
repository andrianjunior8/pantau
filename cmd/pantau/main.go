// Command pantau is a self-hosted uptime monitor with a public status page.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/andrianjunior8/pantau/internal/api"
	"github.com/andrianjunior8/pantau/internal/checker"
	"github.com/andrianjunior8/pantau/internal/config"
	"github.com/andrianjunior8/pantau/internal/events"
	"github.com/andrianjunior8/pantau/internal/maintenance"
	"github.com/andrianjunior8/pantau/internal/monitor"
	"github.com/andrianjunior8/pantau/internal/scheduler"
	"github.com/andrianjunior8/pantau/internal/store"
	"github.com/andrianjunior8/pantau/web"
)

// Set by GoReleaser through -ldflags.
var (
	version = "dev"
	commit  = "none"
)

const usage = `pantau - self-hosted uptime monitor and status page

Usage:
  pantau serve   [-config pantau.yaml] [-log-level info] [-log-format text]
  pantau check   [-config pantau.yaml]   run every monitor once; exit 1 if any is down (outside maintenance)
  pantau import  kuma [-out pantau.yaml] <kuma.db>   convert an Uptime Kuma database
  pantau version
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = runServe(os.Args[2:])
	case "check":
		err = runCheck(os.Args[2:], os.Stdout)
	case "import":
		err = runImport(os.Args[2:], os.Stderr)
	case "version", "-v", "--version":
		fmt.Printf("pantau %s (%s)\n", version, commit)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", envOr("PANTAU_CONFIG", "pantau.yaml"), "path to config file")
	level := fs.String("log-level", "info", "debug, info, warn or error")
	format := fs.String("log-format", "text", "text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log, err := newLogger(*level, *format)
	if err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.Storage.Path)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	hub := events.NewHub()
	svc, err := monitor.NewService(ctx, cfg, st, hub, log)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           api.New(cfg, svc, st, hub, web.Static(), log, version).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		scheduler.New(svc.Jobs(), 0, svc.Handle).Run(ctx)
	}()
	go func() {
		defer wg.Done()
		svc.WatchMaintenance(ctx)
	}()
	go func() {
		defer wg.Done()
		pruneLoop(ctx, st, cfg.Storage.Retention, log)
	}()

	serveErr := make(chan error, 1)
	go func() {
		log.Info("pantau started", "version", version, "addr", cfg.Server.Addr, "monitors", len(cfg.Monitors))
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()

	select {
	case err := <-serveErr:
		stop()
		wg.Wait()
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// SSE streams never end on their own; Shutdown waits for them, so close
	// them after the grace period instead of hanging.
	if err := srv.Shutdown(shutdownCtx); err != nil {
		srv.Close()
	}
	wg.Wait()
	svc.Close()
	log.Info("bye")
	return nil
}

func pruneLoop(ctx context.Context, st *store.Store, retention time.Duration, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		n, err := st.Prune(ctx, time.Now().Add(-retention))
		if err != nil && ctx.Err() == nil {
			log.Error("prune old checks", "err", err)
		} else if n > 0 {
			log.Info("pruned old checks", "rows", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func runCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	cfgPath := fs.String("config", envOr("PANTAU_CONFIG", "pantau.yaml"), "path to config file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	// Validate maintenance windows too, so `check` catches every config error.
	sched, err := maintenance.New(cfg)
	if err != nil {
		return err
	}
	results := make([]checker.Result, len(cfg.Monitors))
	var wg sync.WaitGroup
	for i, m := range cfg.Monitors {
		c, err := checker.New(m)
		if err != nil {
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), m.Timeout)
			defer cancel()
			results[i] = c.Check(ctx)
		}()
	}
	wg.Wait()

	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MONITOR\tSTATUS\tLATENCY\tDETAIL")
	down := 0
	now := time.Now()
	for i, m := range cfg.Monitors {
		r := results[i]
		status := string(r.Status)
		window, inMaint := sched.Active(m.ID, now)
		switch {
		case inMaint:
			status += " (maintenance: " + window + ")" // expected; not a failure
		case r.Status == checker.StatusDown:
			down++ // degraded still works, so it does not fail the command
		}
		detail := r.Message
		if r.Detail != "" {
			detail = r.Detail // the CLI runs locally, so show the full error
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", m.Name, status, r.Latency.Round(time.Millisecond), detail)
	}
	tw.Flush()
	if down > 0 {
		return fmt.Errorf("%d of %d monitors down", down, len(cfg.Monitors))
	}
	return nil
}

func newLogger(level, format string) (*slog.Logger, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("invalid -log-level %q", level)
	}
	opts := &slog.HandlerOptions{Level: l}
	switch format {
	case "text":
		return slog.New(slog.NewTextHandler(os.Stderr, opts)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(os.Stderr, opts)), nil
	default:
		return nil, fmt.Errorf("invalid -log-format %q", format)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
