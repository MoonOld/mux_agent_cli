package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mux-agent/internal/config"
	"mux-agent/internal/httpapp"
	"mux-agent/internal/mux"
	"mux-agent/internal/webui"
)

func run() error {
	if err := config.LoadEnvFileIfExists(".env"); err != nil {
		return err
	}
	settings, err := config.Load()
	if err != nil {
		return err
	}
	service, err := mux.NewService(mux.Options{
		AllowedRoots: settings.AllowedRoots, PromptLimitBytes: settings.PromptLimitBytes,
		HistoryLimit: settings.HistoryLimit, SessionCacheTTL: settings.SessionCacheTTL,
		MaxCommands: settings.MaxCommands, MaxTargetQueue: settings.MaxTargetQueue,
	})
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	handler := httpapp.New(httpapp.Options{
		Service: service, AllowedHosts: settings.AllowedHosts, AllowedOrigins: settings.AllowedOrigins,
		OriginsExplicit: settings.OriginsExplicit, BodyLimitBytes: settings.BodyLimitBytes,
		Static: webui.Handler(), Logger: logger,
	})
	address := net.JoinHostPort(settings.Host, fmt.Sprint(settings.Port))
	server := &http.Server{
		Addr: address, Handler: handler,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 20 * time.Second, IdleTimeout: 30 * time.Second,
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errChannel := make(chan error, 1)
	go func() {
		logger.Info("mux-agent listening", "url", "http://"+address)
		errChannel <- server.Serve(listener)
	}()
	select {
	case err = <-errChannel:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdownContext)
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "Failed to start mux-agent:", err)
		os.Exit(1)
	}
}
