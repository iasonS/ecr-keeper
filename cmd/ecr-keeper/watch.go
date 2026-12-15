package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/iasonS/ecr-keeper/internal/check"
	"github.com/iasonS/ecr-keeper/internal/watch"
)

func runWatch(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("watch", flag.ExitOnError)
	interval := flags.Duration("interval", time.Hour, "time between checks")
	listen := flags.String("listen", ":8080", "address for /metrics and /healthz")
	flags.Parse(args)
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
	serverStopped := make(chan error, 1)
	go func() { serverStopped <- server.ListenAndServe() }()

	slog.Info("started", "version", version, "interval", interval.String(), "listen", *listen)
	go watcher.Run(ctx, *interval)

	select {
	case err := <-serverStopped:
		return err
	case <-ctx.Done():
		return server.Close()
	}
}

func routes(metrics *prometheus.Registry) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(metrics, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /healthz", func(out http.ResponseWriter, _ *http.Request) { out.WriteHeader(http.StatusOK) })
	return mux
}
