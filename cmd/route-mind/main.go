package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/go-kratos/kratos/v2"
	"github.com/kkang3290/route-mind/internal/app"
	"github.com/kkang3290/route-mind/internal/config"
	"github.com/kkang3290/route-mind/internal/observability"
)

var version = "dev"

func arguments(args []string) (string, string, error) {
	command := "serve"
	if len(args) > 0 && (args[0] == "bootstrap" || args[0] == "serve") {
		command = args[0]
		args = args[1:]
	}
	flags := flag.NewFlagSet("route-mind "+command, flag.ContinueOnError)
	path := flags.String("conf", "configs/config.yaml", "operator-owned YAML configuration")
	if e := flags.Parse(args); e != nil {
		return "", "", e
	}
	if flags.NArg() != 0 {
		return "", "", fmt.Errorf("unknown command or unexpected argument")
	}
	return command, *path, nil
}
func main() {
	os.Exit(run())
}
func run() int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if len(os.Args) > 1 && os.Args[1] == "install-resources" {
		if e := installResources(os.Args[2:], logger); e != nil {
			if errors.Is(e, flag.ErrHelp) {
				return 0
			}
			logger.Error("resource_installation_failed", "error", e.Error())
			return 1
		}
		return 0
	}
	command, path, e := arguments(os.Args[1:])
	if e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return 0
		}
		logger.Error("invalid_arguments", "error", e.Error())
		return 2
	}
	loader := config.LoadServing
	if command == "bootstrap" {
		loader = config.Load
	}
	cfg, e := loader(path, os.Getenv)
	if e != nil {
		logger.Error("configuration_failed", "error", e.Error())
		return 1
	}
	if command == "bootstrap" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if e = app.Bootstrap(ctx, cfg); e != nil {
			logger.Error("bootstrap_failed", "error", e.Error())
			return 1
		}
		logger.Info("bootstrap_complete", "schema", cfg.Config.Database.Schema)
		return 0
	}
	stopTracing, e := observability.Init(context.Background(), cfg.Config.App.Role)
	if e != nil {
		logger.Error("tracing_setup_failed", "error", e.Error())
		return 1
	}
	defer stopTracing()
	runtime, e := app.Open(context.Background(), cfg, logger)
	if e != nil {
		logger.Error("startup_failed", "error", e.Error())
		return 1
	}
	application := kratos.New(kratos.Name("route-mind"), kratos.Version(version), kratos.Server(runtime.HTTP), kratos.StopTimeout(time.Duration(cfg.Config.Server.RequestSeconds+10)*time.Second))
	e = application.Run()
	runtime.Close()
	if e != nil {
		logger.Error("service_stopped", "error", e.Error())
		return 1
	}
	return 0
}
