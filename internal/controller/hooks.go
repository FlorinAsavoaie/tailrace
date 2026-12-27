package controller

import (
	"context"
	"log/slog"
	"time"
)

const hookTimeout = 15 * time.Second

// Hooks lets a cloud provider act at certain points of a router's life. Each is
// called in the background, and again after a while if it fails, until it has
// succeeded once. As that is once per start of the daemon, not of the machine,
// they must tolerate having been called before.
type Hooks interface {
	// Prepare makes the network let this machine route. The router doesn't
	// take the lead of anything before.
	Prepare(context.Context) error
	// Ready is called when the other routers have been told that this one can
	// take over from them.
	Ready(context.Context) error
}

// hookRunner calls the Hooks, one at a time. Like with routeSyncer, only the
// result of a call touches the controller's state.
type hookRunner struct {
	hooks   Hooks
	dryRun  bool
	log     *slog.Logger
	changes *changeLog
	// background runs a function without waiting for it.
	background func(func())

	done     chan hookResult // to be passed to finish
	busy     bool
	next     time.Time
	failures int

	prepared  bool // whether Prepare has succeeded
	announced bool // whether Ready has
}

type hookResult struct {
	hook string
	ok   *bool // what to set on success
	err  error
}

func newHookRunner(cfg Config, hooks Hooks, log *slog.Logger, changes *changeLog) *hookRunner {
	return &hookRunner{
		hooks:      hooks,
		dryRun:     cfg.DryRun,
		log:        log,
		changes:    changes,
		background: func(f func()) { go f() },
		done:       make(chan hookResult, 1),
	}
}

// start calls the next hook if it is time for that. ready is whether the other
// routers know that this one is.
func (h *hookRunner) start(ctx context.Context, now time.Time, ready bool) {
	if h.busy || now.Before(h.next) || ctx.Err() != nil {
		return
	}
	var call func(context.Context) error
	var res hookResult
	switch {
	case !h.prepared:
		call, res = h.hooks.Prepare, hookResult{hook: "prepare", ok: &h.prepared}
	case ready && !h.announced:
		call, res = h.hooks.Ready, hookResult{hook: "ready", ok: &h.announced}
	default:
		return
	}
	if h.dryRun {
		h.log.Info("dry run: would call hook", "hook", res.hook)
		*res.ok = true
		return
	}
	h.busy = true
	h.background(func() {
		ctx, cancel := context.WithTimeout(ctx, hookTimeout)
		defer cancel()
		res.err = call(ctx)
		h.done <- res
	})
}

// finish takes note of the result of a call.
func (h *hookRunner) finish(res hookResult, now time.Time) {
	h.busy = false
	h.changes.log("hook "+res.hook, res.err, "the "+res.hook+" hook failed, trying again", "the "+res.hook+" hook works")
	if res.err != nil {
		h.next = now.Add(retryDelay(h.failures))
		h.failures++
		return
	}
	h.failures = 0
	*res.ok = true
}
