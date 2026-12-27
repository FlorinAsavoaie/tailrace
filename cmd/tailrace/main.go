// Command tailrace makes a group of Tailscale subnet routers share
// the work of connecting a cloud network's route tables to a tailnet.
package main

import (
	"errors"
	"log/slog"
	"os"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(os.Args[1:], log); err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

func run(args []string, log *slog.Logger) error {
	if len(args) > 0 {
		return errors.New("arguments are not supported")
	}
	log.Info("nothing to do yet")
	return nil
}
