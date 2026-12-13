package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kkang3290/route-mind/internal/migration"
)

func main() {
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	timeout := 2 * time.Minute
	if d, err := time.ParseDuration(os.Getenv("MIGRATION_STATEMENT_TIMEOUT")); err == nil && d > 0 && d <= 24*time.Hour {
		timeout = max(timeout, d+time.Minute)
	}
	ctx, cancel := context.WithTimeout(signals, timeout)
	defer cancel()
	if e := migration.CLI(ctx, os.Args[1:], os.Stdout, os.Getenv); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
