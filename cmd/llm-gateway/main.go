// Command llm-gateway runs the OpenAI-compatible LLM gateway.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/MuhFawad1/llm-gateway/internal/config"
	"github.com/MuhFawad1/llm-gateway/internal/server"
)

var version = "dev" // set at build time: -ldflags "-X main.version=..."

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "llm-gateway:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "configs/demo.yaml", "path to the gateway configuration")
	check := flag.Bool("check", false, "validate the configuration and exit")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "llm-gateway", "version", version)
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *check {
		fmt.Printf("%s: %d providers, %d models, %d teams\n", *configPath, len(cfg.Providers), len(cfg.Models), len(cfg.Teams))
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv, err := server.Build(ctx, cfg, log, nil)
	if err != nil {
		return err
	}

	api := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	admin := &http.Server{Addr: cfg.AdminListen, Handler: srv.AdminHandler(), ReadHeaderTimeout: 10 * time.Second}
	errs := make(chan error, 2)
	for _, s := range []*http.Server{api, admin} {
		go func() {
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}
	log.Info("listening", "api", cfg.Listen, "admin", cfg.AdminListen)

	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return errors.Join(api.Shutdown(shutdownCtx), admin.Shutdown(shutdownCtx))
}
