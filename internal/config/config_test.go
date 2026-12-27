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
		"TAILRACE_CLUSTER=",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		Provider: AWS, Cluster: "default", DynamoDBTable: "x",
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
		"TAILRACE_NETWORK=vpc-1",
		"TAILRACE_DESTINATIONS=100.64.0.0/10, fd7a:115c:a1e0::/48",
		"TAILRACE_INSTANCE_ID=i-1",
		"TAILRACE_ZONE=eu-central-1a",
		"TAILRACE_NEXT_HOP=eni-1",
		"TAILRACE_SOCKET=/run/ts.sock",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &Config{
		Provider: AWS, Cluster: "blue", DynamoDBTable: "x",
		Destinations: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")},
		Node:         cloud.Node{ID: "i-1", Zone: "eu-central-1a", NextHop: "eni-1", Network: "vpc-1"},
		Socket:       "/run/ts.sock",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestParseRejects(t *testing.T) {
	const table = "DYNAMODB_TABLE=x"
	for name, tc := range map[string]struct {
		vars []string
		want []string
	}{
		"nothing set":      {nil, []string{"DYNAMODB_TABLE: not set"}},
		"unknown variable": {[]string{table, "ROUTE_TABLES=x"}, []string{"ROUTE_TABLES: unknown variable"}},
		"unknown provider": {[]string{"PROVIDER=dc"}, []string{`unknown provider "dc"`}},
		"host bits":        {[]string{table, "DESTINATIONS=100.64.0.1/10"}, []string{"did you mean 100.64.0.0/10"}},
		"not a CIDR":       {[]string{table, "DESTINATIONS=tailnet"}, []string{"DESTINATIONS: "}},
		"only commas":      {[]string{table, "DESTINATIONS=,"}, []string{"contains no CIDR"}},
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
