// Package config reads the daemon's configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
	"github.com/FlorinAsavoaie/tailrace/internal/tailnet"
)

// Prefix is what the names of all the variables start with.
const Prefix = "TAILRACE_"

// Provider names a cloud provider.
type Provider string

// AWS uses VPC route tables, and DynamoDB to coordinate.
const AWS Provider = "aws"

// Config is the daemon's configuration. Each field names its variable, without
// Prefix.
type Config struct {
	// Provider (PROVIDER) is the cloud the routers run in.
	Provider Provider
	// Cluster (CLUSTER) separates groups of routers that share a store.
	Cluster string
	// IncludeCIDRs (INCLUDE_CIDRS) and ExcludeCIDRs (EXCLUDE_CIDRS) limit what
	// is advertised to the tailnet: only what is in the former, unless it is
	// empty, and nothing that is in the latter.
	IncludeCIDRs, ExcludeCIDRs []netip.Prefix
	// Destinations (DESTINATIONS) are the routes in the network's route tables
	// that lead to the tailnet.
	Destinations []netip.Prefix
	// Node (INSTANCE_ID, ZONE, NEXT_HOP, NETWORK, SUBNET) overrides what the provider
	// says about this machine.
	Node cloud.Node
	// DynamoDBTable (DYNAMODB_TABLE) is where routers on AWS coordinate.
	DynamoDBTable string
	// LaunchHook (LAUNCH_HOOK) is the lifecycle hook to complete once this router
	// is ready, if an Auto Scaling group on AWS waits for that.
	LaunchHook string
	// Socket (SOCKET) is tailscaled's, or empty for the platform's default.
	Socket string
	// SameZoneOnly (SAME_ZONE_ONLY) keeps routers from serving route tables of
	// other zones than their own, even if nobody else can.
	SameZoneOnly bool
	// DryRun (DRY_RUN) logs changes instead of making them, and takes no part
	// in elections.
	DryRun bool
}

// ErrNone means that there is no configuration at all, as opposed to a wrong one.
var ErrNone = errors.New("no " + Prefix + "* variable is set")

// Parse reads the configuration from an environment in the form of os.Environ.
// Its error covers everything that is wrong, not just the first problem, or is
// ErrNone. An empty variable gets its default.
func Parse(environ []string) (*Config, error) {
	vars := variables{}
	for _, kv := range environ {
		name, value, _ := strings.Cut(kv, "=")
		if name, ok := strings.CutPrefix(name, Prefix); ok {
			vars[name] = strings.TrimSpace(value)
		}
	}

	if len(vars) == 0 {
		return nil, ErrNone
	}

	var errs []error
	fail := func(name, format string, args ...any) {
		errs = append(errs, fmt.Errorf(Prefix+name+": "+format, args...))
	}
	cfg := &Config{
		Provider: Provider(vars.take("PROVIDER", string(AWS))),
		Cluster:  vars.take("CLUSTER", "default"),
		Node: cloud.Node{
			ID:      vars.take("INSTANCE_ID", ""),
			Zone:    vars.take("ZONE", ""),
			NextHop: vars.take("NEXT_HOP", ""),
			Network: vars.take("NETWORK", ""),
			Subnet:  vars.take("SUBNET", ""),
		},
		DynamoDBTable: vars.take("DYNAMODB_TABLE", ""),
		LaunchHook:    vars.take("LAUNCH_HOOK", ""),
		Socket:        vars.take("SOCKET", ""),
	}

	switch cfg.Provider {
	case AWS:
		if cfg.DynamoDBTable == "" {
			fail("DYNAMODB_TABLE", "not set")
		}
	default:
		fail("PROVIDER", "unknown provider %q", cfg.Provider)
	}

	prefixes := func(name, def string) (out []netip.Prefix) {
		for _, s := range splitList(vars.take(name, def)) {
			p, err := netip.ParsePrefix(s)
			switch {
			case err != nil:
				fail(name, "%w", err)
			case p != p.Masked():
				fail(name, "%s has host bits set, did you mean %s", p, p.Masked())
			default:
				out = append(out, p)
			}
		}
		return out
	}
	cfg.Destinations = prefixes("DESTINATIONS", tailnet.IPv4Range().String())
	cfg.IncludeCIDRs = prefixes("INCLUDE_CIDRS", "")
	cfg.ExcludeCIDRs = prefixes("EXCLUDE_CIDRS", "")
	if slices.ContainsFunc(cfg.IncludeCIDRs, func(p netip.Prefix) bool { return p.Bits() == 0 }) {
		fail("INCLUDE_CIDRS", "a default route is not supported, leave it empty to include everything")
	}
	if len(cfg.Destinations) == 0 && len(errs) == 0 {
		fail("DESTINATIONS", "contains no CIDR")
	}

	for name, dst := range map[string]*bool{"SAME_ZONE_ONLY": &cfg.SameZoneOnly, "DRY_RUN": &cfg.DryRun} {
		value := vars.take(name, "false")
		var err error
		if *dst, err = strconv.ParseBool(value); err != nil {
			fail(name, "%q is neither true nor false", value)
		}
	}

	// Whoever misspells a variable should hear of it.
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		fail(name, "unknown variable")
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return cfg, nil
}

// variables are those not used yet, by name without Prefix.
type variables map[string]string

// take removes a variable and returns its value, or def if it is empty.
func (v variables) take(name, def string) string {
	value := v[name]
	delete(v, name)
	if value == "" {
		return def
	}
	return value
}

// splitList splits a comma-separated list, ignoring space and empty elements.
func splitList(s string) []string {
	var out []string
	for e := range strings.SplitSeq(s, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}
