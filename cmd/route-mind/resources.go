package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/kkang3290/route-mind/internal/app"
	"github.com/kkang3290/route-mind/internal/config"
)

type resourceOptions struct {
	Path, Previous string
	Expected       int64
}

func resourceArguments(args []string) (resourceOptions, error) {
	var o resourceOptions
	flags := flag.NewFlagSet("install-resources", flag.ContinueOnError)
	flags.StringVar(&o.Path, "conf", "configs/config.yaml", "next operator-owned resource configuration")
	flags.StringVar(&o.Previous, "expected-epoch", "", "current resource epoch")
	flags.Int64Var(&o.Expected, "expected-state", 0, "current drained state CAS revision")
	ack := flags.Bool("ack-old-stopped", false, "all old replicas stopped and old infrastructure leases expired")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if flags.NArg() != 0 || !*ack || o.Expected <= 0 || o.Previous == "" {
		return o, fmt.Errorf("installation requires -expected-state, -expected-epoch and -ack-old-stopped")
	}
	return o, nil
}
func installResources(args []string, logger *slog.Logger) error {
	o, err := resourceArguments(args)
	if err != nil {
		return err
	}
	cfg, err := config.LoadServing(o.Path, os.Getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state, err := app.InstallResources(ctx, cfg, o.Expected, o.Previous)
	if err != nil {
		return err
	}
	logger.Info("resources_installed", "resource_epoch", state.ResourceEpoch, "state_revision", state.Revision, "draining", state.Draining)
	return nil
}
