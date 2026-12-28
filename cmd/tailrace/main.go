// Command tailrace makes a group of Tailscale subnet routers share
// the work of connecting a cloud network's route tables to a tailnet.
//
// It is configured by environment variables, which package config describes.
// "tailrace check-config" only checks these.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/FlorinAsavoaie/tailrace/internal/cidr"
	"github.com/FlorinAsavoaie/tailrace/internal/config"
	"github.com/FlorinAsavoaie/tailrace/internal/controller"
	"github.com/FlorinAsavoaie/tailrace/internal/tailnet/tailscaled"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if slices.Equal(os.Args[1:], []string{"check-config"}) {
		os.Exit(checkConfig(os.Environ(), log))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Environ(), log); err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// checkConfig returns an exit code that suits systemd's ExecCondition=: 0 for a
// valid configuration, 1 to skip the start because there is none, and 255 to fail
// because it is wrong.
func checkConfig(environ []string, log *slog.Logger) int {
	_, err := config.Parse(environ)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, config.ErrNone):
		log.Info("not configured", "reason", err)
		return 1
	default:
		log.Error("invalid configuration", "err", err)
		return 255
	}
}

func run(ctx context.Context, args, environ []string, log *slog.Logger) error {
	if len(args) > 0 {
		// Ignoring something like -dry-run would be dangerous.
		return errors.New("the only argument is check-config, for everything else use " + config.Prefix + "* environment variables")
	}
	cfg, err := config.Parse(environ)
	if err != nil {
		return fmt.Errorf("reading the configuration:\n%w", err)
	}
	p, err := connect(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", cfg.Provider, err)
	}
	log.Info("starting", "provider", cfg.Provider, "cluster", cfg.Cluster, "instance", p.node.ID,
		"zone", p.node.Zone, "next_hop", p.node.NextHop, "network", p.node.Network, "same_zone_only", cfg.SameZoneOnly, "dry_run", cfg.DryRun)

	ts := tailscaled.New(cfg.Socket, log)
	changed := make(chan struct{}, 1)
	// Handing over still needs this after ctx is done.
	go ts.Watch(context.WithoutCancel(ctx), changed)

	controller.New(controller.Config{
		Node:         p.node,
		Filter:       cidr.Filter{Include: cfg.IncludeCIDRs, Exclude: cfg.ExcludeCIDRs},
		Destinations: cfg.Destinations,
		SameZoneOnly: cfg.SameZoneOnly,
		DryRun:       cfg.DryRun,
	}, p.network, ts, p.store, p.hooks, log).Run(ctx, changed, func() bool { return !cfg.DryRun && systemStopping() })
	return nil
}

// systemStopping reports whether the machine is shutting down, as opposed to
// just this daemon being restarted.
func systemStopping() bool {
	// It exits with an error in every state but "running".
	out, _ := exec.Command("systemctl", "is-system-running").Output()
	return strings.TrimSpace(string(out)) == "stopping"
}
