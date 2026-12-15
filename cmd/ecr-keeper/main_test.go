package main

import (
	"errors"
	"flag"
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
		"wrong mode":          {"tag", "--cluster", "prod", "--mode", "write"},
		"interval of zero":    {"watch", "--interval", "0s"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			err := run(t.Context(), args)
			if err == nil || errors.Is(err, errAtRisk) || errors.Is(err, flag.ErrHelp) {
				t.Fatalf("run(%q) = %v, want an error that exits with 1", args, err)
			}
		})
	}
}
