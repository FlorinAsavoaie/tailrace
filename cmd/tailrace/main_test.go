package main

import (
	"log/slog"
	"testing"
)

func TestCheckConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		environ []string
		want    int
	}{
		"valid":   {[]string{"TAILRACE_DYNAMODB_TABLE=x"}, 0},
		"none":    {[]string{"PATH=/bin"}, 1},
		"invalid": {[]string{"TAILRACE_DYNAMODB_TABEL=x"}, 255},
	} {
		t.Run(name, func(t *testing.T) {
			if got := checkConfig(tc.environ, slog.New(slog.DiscardHandler)); got != tc.want {
				t.Errorf("exit code %d, want %d", got, tc.want)
			}
		})
	}
}
