package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"time"

	"github.com/iasonS/ecr-keeper/internal/keeper"
)

func runTag(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("tag", flag.ContinueOnError)
	cluster := flags.String("cluster", "", "name of this cluster, part of the marker tag (required)")
	prefix := flags.String("prefix", "in-use-", "start of the marker tag")
	mode := flags.String("mode", "report", "report only logs what would change; apply writes tags")
	interval := flags.Duration("interval", 5*time.Minute, "time between rounds")
	grace := flags.Duration("grace", 14*24*time.Hour, "how long a marker stays after its image stops running")
	if err := parseFlags(flags, args); err != nil {
		return err
	}

	if *cluster == "" {
		return errors.New("--cluster is required")
	}
	if *mode != "report" && *mode != "apply" {
		return errors.New("--mode must be report or apply")
	}
	if *interval <= 0 {
		return errors.New("--interval must be more than 0")
	}

	pods, ecr, err := connect(ctx)
	if err != nil {
		return err
	}
	k := &keeper.Keeper{
		Pods:     pods,
		Registry: ecr,
		Marker:   *prefix + *cluster + "-",
		Grace:    *grace,
		Apply:    *mode == "apply",
		Now:      time.Now,
	}

	slog.Info("started", "version", version, "marker", k.Marker, "mode", *mode, "interval", interval.String(), "grace", grace.String())
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		roundCtx, cancel := context.WithTimeout(ctx, *interval)
		if err := k.RunOnce(roundCtx); err != nil {
			slog.Error("round failed", "error", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
