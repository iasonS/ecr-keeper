// Package watch repeats the check and publishes the result as Prometheus metrics.
package watch

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/iasonS/ecr-keeper/internal/check"
	"github.com/iasonS/ecr-keeper/internal/inuse"
)

// Checker runs one check.
type Checker interface {
	Run(ctx context.Context) (check.Report, error)
}

// Watcher holds the checker and the metrics it fills.
type Watcher struct {
	checker   Checker
	images    *prometheus.GaugeVec
	atRisk    *prometheus.GaugeVec
	failed    prometheus.Gauge
	skipped   prometheus.Gauge
	lastCheck prometheus.Gauge

	lastAtRisk []check.Finding
}

// New returns a Watcher whose metrics are in the given registry.
func New(checker Checker, metrics prometheus.Registerer) *Watcher {
	w := &Watcher{
		checker: checker,
		images: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ecr_keeper_images",
			Help: "ECR images the cluster needs, by what happens to them and why they are needed.",
		}, []string{"status", "need"}),
		atRisk: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ecr_keeper_image_at_risk",
			Help: "1 for each image the cluster may not be able to start again.",
		}, []string{"account", "region", "repository", "image", "status", "need"}),
		failed: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "ecr_keeper_repositories_failed",
			Help: "Repositories the last check could not read in full. Their images at risk stay as the check before found them.",
		}),
		skipped: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "ecr_keeper_repositories_skipped",
			Help: "Repositories in other AWS accounts that this identity may not read, such as those of the EKS add-ons.",
		}),
		lastCheck: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "ecr_keeper_last_check_timestamp_seconds",
			Help: "When the last check finished. It stops moving when the cluster cannot be read.",
		}),
	}
	metrics.MustRegister(w.images, w.atRisk, w.failed, w.skipped, w.lastCheck)
	return w
}

// Run checks now and then once per interval, until the context ends. A check that takes longer
// than the interval is given up, so a stuck call cannot stop the watch.
func (w *Watcher) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		checkCtx, cancel := context.WithTimeout(ctx, interval)
		w.checkOnce(checkCtx)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// checkOnce leaves the metrics as they were when the cluster cannot be read, or when watch is
// stopped in the middle of a check.
func (w *Watcher) checkOnce(ctx context.Context) {
	report, err := w.checker.Run(ctx)
	if err != nil {
		slog.Error("check failed", "error", err)
		return
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	w.publish(report)
	logReport(report)
}

func (w *Watcher) publish(report check.Report) {
	w.images.Reset()
	for _, status := range check.Statuses {
		for _, need := range inuse.Needs {
			w.images.WithLabelValues(string(status), need.String()).Set(0)
		}
	}
	for _, finding := range report.Findings {
		w.images.WithLabelValues(string(finding.Status), finding.Need.String()).Inc()
	}

	w.lastAtRisk = atRisk(report, w.lastAtRisk)
	w.atRisk.Reset()
	for _, finding := range w.lastAtRisk {
		repo := finding.Ref.Repo
		w.atRisk.WithLabelValues(repo.Account, repo.Region, repo.Name, finding.Image(), string(finding.Status), finding.Need.String()).Set(1)
	}
	w.failed.Set(float64(len(report.Failures)))
	w.skipped.Set(float64(len(report.Skipped)))
	w.lastCheck.SetToCurrentTime()
}

// atRisk returns the images at risk now. For a repository that could not be checked it keeps
// what the last check found, so that a failed check does not end an alert.
func atRisk(report check.Report, last []check.Finding) []check.Finding {
	var found []check.Finding
	for _, finding := range report.Findings {
		if finding.AtRisk() {
			found = append(found, finding)
		}
	}
	for _, finding := range last {
		failed := slices.ContainsFunc(report.Failures, func(failure check.Failure) bool { return failure.Repo == finding.Ref.Repo })
		seen := slices.ContainsFunc(found, func(now check.Finding) bool { return now.Ref == finding.Ref })
		if failed && !seen {
			found = append(found, finding)
		}
	}
	return found
}

func logReport(report check.Report) {
	for _, finding := range report.Findings {
		if finding.AtRisk() {
			slog.Warn("image at risk", "image", finding.Image(), "need", finding.Need.String(),
				"outcome", finding.Outcome(), "usedBy", finding.UsedBy)
		}
	}
	for _, failure := range report.Failures {
		slog.Error("could not check repository", "repository", failure.Repo.Name, "error", failure.Err)
	}
	slog.Info("checked", "repositories", report.Repositories, "skipped", len(report.Skipped),
		"images", len(report.Findings), "atRisk", report.AtRisk())
}
