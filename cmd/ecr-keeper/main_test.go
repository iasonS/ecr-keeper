package main

import (
	"errors"
	"flag"
	"os"
	"testing"
)

func TestWrongUseIsNotReadAsImagesAtRisk(t *testing.T) {
	tests := map[string][]string{
		"no command":          {},
		"unknown command":     {"chekc"},
		"unknown flag":        {"check", "--nope"},
		"flag without value":  {"check", "--policy"},
		"unexpected argument": {"check", "team/api"},
		"missing flag":        {"tag"},
		"empty policy":        {"check", "--policy", os.DevNull},
		"wrong mode":          {"tag", "--cluster", "prod", "--mode", "write"},
		"interval of zero":    {"watch", "--interval", "0s"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			err := run(t.Context(), args)
			if got := exitCode(err); got != 1 {
				t.Fatalf("run(%q) = %v, exits with %d, want 1", args, err, got)
			}
		})
	}
}

func TestExitCodes(t *testing.T) {
	tests := map[string]struct {
		err  error
		want int
	}{
		"nothing at risk": {err: nil, want: 0},
		"help":            {err: flag.ErrHelp, want: 0},
		"images at risk":  {err: errAtRisk, want: 2},
		"failure":         {err: errors.New("no connection"), want: 1},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if got := exitCode(test.err); got != test.want {
				t.Fatalf("exitCode(%v) = %d, want %d", test.err, got, test.want)
			}
		})
	}
}
