package main

import (
	"context"
	"fmt"
	"os"

	"servd/backend/internal/platform/config"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/scheduledemails"
	"servd/backend/internal/server"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Println("config:", err)
		os.Exit(1)
	}
	log := logging.New(cfg.Env)
	pool, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		fmt.Println("pool:", err)
		os.Exit(1)
	}
	defer pool.Close()
	r := scheduledemails.New(pool, server.TxConfig(cfg.Mail), log)
	n, err := r.Tick(context.Background())
	fmt.Printf("TICK enqueued=%d err=%v\n", n, err)
}
