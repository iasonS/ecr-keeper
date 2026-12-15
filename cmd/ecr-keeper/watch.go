package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/errgroup"

	"github.com/iasonS/ecr-keeper/internal/check"
	"github.com/iasonS/ecr-keeper/internal/watch"
)

func runWatch(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("watch", flag.ContinueOnError)
	interval := flags.Duration("interval", time.Hour, "time between checks")
	listen := flags.String("listen", ":8080", "address for /metrics and /healthz")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *interval <= 0 {
		return errors.New("--interval must be more than 0")
	}

	cluster, ecr, err := connect(ctx)
	if err != nil {
		return err
	}
	metrics := prometheus.NewRegistry()
	watcher := watch.New(&check.Checker{Cluster: cluster, Registry: ecr}, metrics)

	server := &http.Server{Addr: *listen, Handler: routes(metrics), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("started", "version", version, "interval", interval.String(), "listen", *listen)

	// The server and the watcher run until the context ends or the server fails.
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		watcher.Run(groupCtx, *interval)
		return nil
	})
	group.Go(func() error {
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve metrics: %w", err)
		}
		return nil
	})
	group.Go(func() error {
		<-groupCtx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	})
	return group.Wait()
}

func routes(metrics *prometheus.Registry) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(metrics, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /healthz", func(out http.ResponseWriter, _ *http.Request) { out.WriteHeader(http.StatusOK) })
	return mux
}
