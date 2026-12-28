package config

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
)

func TestParseDefaults(t *testing.T) {
	got, err := Parse([]string{
		"PATH=/bin",
		"TAILRACE_DYNAMODB_TABLE=x",
		"TAILRACE_EXCLUDE_CIDRS=10.0.0.0/24, fd00::/64,",
		"TAILRACE_CLUSTER=",
		"TAILRACE_SAME_ZONE_ONLY=",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		Provider: AWS, Cluster: "default", DynamoDBTable: "x",
		ExcludeCIDRs: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24"), netip.MustParsePrefix("fd00::/64")},
		Destinations: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestParseEverything(t *testing.T) {
	got, err := Parse([]string{
		"TAILRACE_PROVIDER=aws",
		"TAILRACE_CLUSTER=blue",
		"TAILRACE_DYNAMODB_TABLE=x",
		"TAILRACE_LAUNCH_HOOK=ready",
		"TAILRACE_INCLUDE_CIDRS=10.0.0.0/8",
		"TAILRACE_NETWORK=vpc-1",
		"TAILRACE_SUBNET=subnet-1",
		"TAILRACE_DESTINATIONS=100.64.0.0/10,fd7a:115c:a1e0::/48",
		"TAILRACE_INSTANCE_ID=i-1",
		"TAILRACE_ZONE=eu-central-1a",
		"TAILRACE_NEXT_HOP=eni-1",
		"TAILRACE_SOCKET=/run/ts.sock",
		"TAILRACE_SAME_ZONE_ONLY=true",
		"TAILRACE_DRY_RUN=true",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		Provider: AWS, Cluster: "blue", DynamoDBTable: "x", LaunchHook: "ready", IncludeCIDRs: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		Destinations: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")},
		Node:         cloud.Node{ID: "i-1", Zone: "eu-central-1a", NextHop: "eni-1", Network: "vpc-1", Subnet: "subnet-1"},
		Socket:       "/run/ts.sock", SameZoneOnly: true, DryRun: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestParseNone(t *testing.T) {
	if _, err := Parse([]string{"PATH=/bin"}); err != ErrNone {
		t.Errorf("err = %v, want %v", err, ErrNone)
	}
}

func TestParseRejects(t *testing.T) {
	const table = "DYNAMODB_TABLE=x"
	for name, tc := range map[string]struct {
		vars []string
		want []string
	}{
		"no table":         {[]string{"CLUSTER=x"}, []string{"DYNAMODB_TABLE: not set"}},
		"empty table":      {[]string{"DYNAMODB_TABLE="}, []string{"DYNAMODB_TABLE: not set"}},
		"unknown variable": {[]string{table, "ROUTE_TABLES=x"}, []string{"ROUTE_TABLES: unknown variable"}},
		"unknown provider": {[]string{"PROVIDER=dc"}, []string{`unknown provider "dc"`}},
		"host bits":        {[]string{table, "DESTINATIONS=100.64.0.1/10"}, []string{"did you mean 100.64.0.0/10"}},
		"include all":      {[]string{table, "INCLUDE_CIDRS=0.0.0.0/0"}, []string{"INCLUDE_CIDRS: a default route"}},
		"exclude typo":     {[]string{table, "EXCLUDE_CIDRS=10.0.0.1/8"}, []string{"EXCLUDE_CIDRS: ", "10.0.0.0/8"}},
		"not a CIDR":       {[]string{table, "DESTINATIONS=tailnet"}, []string{"DESTINATIONS: "}},
		"only commas":      {[]string{table, "DESTINATIONS=,"}, []string{"contains no CIDR"}},
		"same zone only":   {[]string{table, "SAME_ZONE_ONLY=maybe"}, []string{"SAME_ZONE_ONLY: "}},
		"dry run":          {[]string{table, "DRY_RUN=maybe"}, []string{"DRY_RUN: "}},
	} {
		t.Run(name, func(t *testing.T) {
			var environ []string
			for _, v := range tc.vars {
				environ = append(environ, Prefix+v)
			}
			_, err := Parse(environ)
			if err == nil {
				t.Fatal("no error")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to contain %q", err, want)
				}
			}
		})
	}
}
