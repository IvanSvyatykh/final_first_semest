package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"project_sem/internal/application"
	"project_sem/internal/config"
	"project_sem/internal/infrastructure/postgres"
	"project_sem/internal/infrastructure/pricearchive"
	"project_sem/internal/presentation/httpapi"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("invalid configuration", "reason", err.Error())
		os.Exit(1)
	}
	logger := newLogger(cfg.Log)
	if err := run(cfg, logger); err != nil {
		logger.Error("prices service stopped", "reason", err.Error())
		os.Exit(1)
	}
}

func newLogger(cfg config.Log) *slog.Logger {
	options := &slog.HandlerOptions{Level: cfg.Level}
	if cfg.Format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, options))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, options))
}

func run(cfg config.Config, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := sql.Open("postgres", databaseURL(cfg.Postgres))
	if err != nil {
		return errors.New("invalid PostgreSQL connection configuration")
	}
	defer db.Close()
	db.SetMaxOpenConns(cfg.Postgres.MaxOpen)
	db.SetMaxIdleConns(cfg.Postgres.MaxIdle)
	db.SetConnMaxLifetime(cfg.Postgres.MaxLifetime)
	db.SetConnMaxIdleTime(cfg.Postgres.IdleTime)

	repository := postgres.NewPrices(db)
	startup, cancel := context.WithTimeout(ctx, cfg.Postgres.Startup)
	err = repository.Initialize(startup)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return errors.New("could not connect to PostgreSQL and initialize the prices table")
	}

	archive := pricearchive.New(pricearchive.Limits{
		ArchiveBytes:  cfg.Import.ArchiveBytes,
		ExpandedBytes: cfg.Import.ExpandedBytes,
		Entries:       cfg.Import.Entries,
		Records:       cfg.Import.Records,
	})
	importPrices := application.NewImportPrices(archive, repository)
	exportPrices := application.NewExportPrices(repository, archive)
	server := &http.Server{
		Addr: cfg.HTTP.Address(),
		Handler: httpapi.NewHandler(importPrices, exportPrices, logger, httpapi.Options{
			RequestTimeout: cfg.HTTP.Request,
			ArchiveBytes:   cfg.Import.ArchiveBytes,
			BodyBytes:      cfg.Import.BodyBytes,
		}),
		ReadHeaderTimeout: cfg.HTTP.ReadHeader,
		ReadTimeout:       cfg.HTTP.Read,
		WriteTimeout:      cfg.HTTP.Write,
		IdleTimeout:       cfg.HTTP.Idle,
	}

	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return fmt.Errorf("listen on HTTP address: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	logger.Info("prices API ready", "address", server.Addr)
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), cfg.HTTP.Shutdown)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
			return fmt.Errorf("shut down HTTP server: %w", err)
		}
		return nil
	}
}

func databaseURL(cfg config.Postgres) string {
	dsn := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(cfg.User, cfg.Password),
		Host:   net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		Path:   "/" + cfg.Database,
	}
	dsn.RawQuery = url.Values{
		"sslmode":         {cfg.SSLMode},
		"connect_timeout": {strconv.FormatInt(int64(cfg.Connect/time.Second), 10)},
	}.Encode()
	return dsn.String()
}
