// Command api is the Servd backend's HTTP process (RFC §2c.i, role "api"). It loads config,
// connects to Mongo (the ONLY database in this slice — no Redis, no Postgres yet), builds the
// server, and serves with graceful shutdown. Any boot failure exits non-zero so a bad deploy
// never serves traffic (RFC §11b.ii). The app never starts a database; it only connects.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"servd/backend/internal/platform/config"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/mongo"
	"servd/backend/internal/platform/redis"
	"servd/backend/internal/server"
)

func main() {
	if err := run(); err != nil {
		// Use a plain logger here — config/logging may not be built yet.
		logging.New("development").Error("startup failed", "err", err.Error())
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := logging.New(cfg.Env)
	log.Info("booting", "env", cfg.Env, "role", cfg.ProcessRole, "port", cfg.Port, "db", cfg.MongoDB)

	// Connect to Mongo (verifies with a ping). Fails the boot if unreachable.
	bootCtx, cancel := context.WithTimeout(context.Background(), cfg.MongoTimeout+5*time.Second)
	defer cancel()
	mc, err := mongo.Connect(bootCtx, cfg.MongoURI, cfg.MongoDB, cfg.MongoTimeout)
	if err != nil {
		return err
	}
	defer func() {
		shutCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = mc.Disconnect(shutCtx)
	}()
	log.Info("mongo connected")

	// Connect to Redis (required at boot for rate limiting; connect-only, never flushed).
	rc, err := redis.Connect(bootCtx, cfg.RedisURL, cfg.RedisTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	log.Info("redis connected")

	srv, err := server.New(bootCtx, cfg, mc, rc, log)
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:         "0.0.0.0:" + cfg.Port, // bind 0.0.0.0:$PORT (RFC §11b.i)
		Handler:      srv.Engine,
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	// Serve in the background; shut down cleanly on SIGINT/SIGTERM.
	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", httpSrv.Addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return err
	case sig := <-stop:
		log.Info("shutting down", "signal", sig.String())
		shutCtx, c := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer c()
		return httpSrv.Shutdown(shutCtx)
	}
}
