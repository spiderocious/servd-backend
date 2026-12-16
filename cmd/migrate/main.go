// Command migrate runs database migrations. It is the Brimble PRE-START command (RFC §11b.ii):
// `migrate up` applies all pending migrations; a non-zero exit fails the deploy so a bad
// migration never serves. Also used in dev/ops.
//
// Usage:
//
//	migrate up            # apply all pending (the pre-start command)
//	migrate down [n]      # roll back n steps (default 1)
//	migrate version       # print current version + dirty flag
//	migrate drop          # TEST/DEV ONLY: wipe everything (guarded by APP_ENV != production)
//
// Reads DATABASE_URL from the environment (same source the app uses). Nothing is created except
// what the migration files declare.
package main

import (
	"fmt"
	"os"
	"strconv"

	"servd/backend/internal/platform/migrate"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	cmd := "up"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "up":
		if err := migrate.Up(dbURL); err != nil {
			return err
		}
		v, dirty, _ := migrate.Version(dbURL)
		fmt.Printf("migrate: up to date (version=%d dirty=%v)\n", v, dirty)
		return nil
	case "down":
		steps := 1
		if len(args) > 1 {
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 1 {
				return fmt.Errorf("down: steps must be a positive integer")
			}
			steps = n
		}
		return migrate.Down(dbURL, steps)
	case "version":
		v, dirty, err := migrate.Version(dbURL)
		if err != nil {
			return err
		}
		fmt.Printf("version=%d dirty=%v\n", v, dirty)
		return nil
	case "drop":
		if os.Getenv("APP_ENV") == "production" {
			return fmt.Errorf("drop is refused in production")
		}
		return migrate.Drop(dbURL)
	default:
		return fmt.Errorf("unknown command %q (use: up | down [n] | version | drop)", cmd)
	}
}
