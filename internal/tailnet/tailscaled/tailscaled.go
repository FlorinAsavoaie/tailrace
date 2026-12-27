// Package tailscaled controls the Tailscale daemon on this machine.
package tailscaled

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"sync/atomic"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/tailcfg"

	"github.com/FlorinAsavoaie/tailrace/internal/tailnet"
)

// Client talks to tailscaled.
type Client struct {
	local *local.Client
	log   *slog.Logger
	// current is whether tailscaled has applied a network map from the control
	// plane since we last saw it disconnected.
	//
	// It says it is online as soon as the first message of a new session
	// arrives, but until it has applied that message it reports the routes from
	// before it was disconnected. That first message always contains this node,
	// and applying it always emits a SelfChange.
	current atomic.Bool
}

// New returns a Client for the tailscaled listening on the given socket, or on
// the platform's default one if it is empty. Status depends on Watch running.
func New(socket string, log *slog.Logger) *Client {
	return &Client{
		local: &local.Client{Socket: socket, UseSocketOnly: socket != ""},
		log:   log,
	}
}

// Status fails if this node isn't connected to the control plane.
func (c *Client) Status(ctx context.Context) (tailnet.Status, error) {
	current := c.current.Load() // before the status, so that it covers it
	st, err := c.status(ctx)
	if err != nil {
		c.current.Store(false)
		return tailnet.Status{}, err
	}
	st.Current = current
	return st, nil
}

func (c *Client) status(ctx context.Context) (tailnet.Status, error) {
	st, err := c.local.StatusWithoutPeers(ctx)
	if err != nil {
		return tailnet.Status{}, err
	}
	if st.BackendState != ipn.Running.String() {
		return tailnet.Status{}, fmt.Errorf("tailscale is in state %s", st.BackendState)
	}
	if st.Self == nil || !st.Self.Online {
		return tailnet.Status{}, errors.New("tailscaled is not connected to the control plane")
	}
	var out tailnet.Status
	if len(st.Self.TailscaleIPs) > 0 {
		out.Addr = st.Self.TailscaleIPs[0].String()
	}
	if st.Self.PrimaryRoutes != nil {
		out.Primary = st.Self.PrimaryRoutes.AsSlice()
	}
	if st.Self.AllowedIPs != nil {
		out.Approved = st.Self.AllowedIPs.AsSlice()
	}
	return out, nil
}

// Doubt makes Status report Current only after hearing from the control plane
// again.
func (c *Client) Doubt() { c.current.Store(false) }

// PeerOffline reports whether the control plane considers the node with the given
// address offline.
func (c *Client) PeerOffline(ctx context.Context, addr string) bool {
	who, err := c.local.WhoIs(ctx, addr)
	// A router may not be allowed to see the others. Then their heartbeats have
	// to do.
	return err == nil && who.Node != nil && who.Node.Online != nil && !*who.Node.Online
}

// Ping fails if the node with the given address doesn't answer.
func (c *Client) Ping(ctx context.Context, addr string) error {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return err
	}
	res, err := c.local.Ping(ctx, ip, tailcfg.PingDisco)
	if err == nil && res.Err != "" {
		err = errors.New(res.Err)
	}
	return err
}

// AdvertisedRoutes returns the routes this node is set to advertise.
func (c *Client) AdvertisedRoutes(ctx context.Context) ([]netip.Prefix, error) {
	prefs, err := c.local.GetPrefs(ctx)
	if err != nil {
		return nil, err
	}
	return prefs.AdvertiseRoutes, nil
}

// Advertise replaces the advertised routes, like
// "tailscale set --advertise-routes".
func (c *Client) Advertise(ctx context.Context, routes []netip.Prefix) error {
	_, err := c.local.EditPrefs(ctx, &ipn.MaskedPrefs{
		AdvertiseRoutes:    routes,
		AdvertiseRoutesSet: true,
	})
	return err
}

// Watch signals changed whenever tailscaled announces a change to this node,
// reconnecting as needed, until ctx is done.
func (c *Client) Watch(ctx context.Context, changed chan<- struct{}) {
	notify := func() {
		select {
		case changed <- struct{}{}:
		default: // one is already pending
		}
	}
	for ctx.Err() == nil {
		err := c.watchOnce(ctx, notify)
		if ctx.Err() != nil {
			return
		}
		c.log.Debug("watching tailscaled interrupted", "err", err)
		notify()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (c *Client) watchOnce(ctx context.Context, notify func()) error {
	w, err := c.local.WatchIPNBus(ctx, 0)
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	notify() // catch up on what we missed while not watching
	for {
		n, err := w.Next()
		if err != nil {
			return err
		}
		if n.SelfChange != nil {
			// tailscaled also emits this when it loads a network map cached on
			// disk, but it isn't online then.
			if _, err := c.status(ctx); err == nil {
				c.current.Store(true)
			}
		}
		if n.SelfChange != nil || n.State != nil || n.Prefs != nil {
			notify()
		}
	}
}
