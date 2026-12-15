package watch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/iasonS/ecr-keeper/internal/check"
	"github.com/iasonS/ecr-keeper/internal/images"
	"github.com/iasonS/ecr-keeper/internal/inuse"
)

type fakeChecker struct {
	report check.Report
	err    error
}

func (f *fakeChecker) Run(context.Context) (check.Report, error) { return f.report, f.err }

func finding(name string, status check.Status, need inuse.Need) check.Finding {
	repo := images.Repo{Account: "123456789012", Region: "eu-west-1", Name: name}
	return check.Finding{Ref: images.Ref{Repo: repo, Tag: "v1"}, Status: status, Need: need, UsedBy: []string{"pod web/x"}}
}

func TestMetricsFollowTheLastCheck(t *testing.T) {
	const atRisk = "# HELP ecr_keeper_image_at_risk 1 for each image the cluster may not be able to start again.\n" +
		"# TYPE ecr_keeper_image_at_risk gauge\n"
	const apiExpires = atRisk +
		`ecr_keeper_image_at_risk{account="123456789012",image="api:v1",need="running",region="eu-west-1",repository="api",status="expires"} 1` + "\n"

	checker := &fakeChecker{report: check.Report{
		Findings: []check.Finding{
			finding("api", check.Expires, inuse.Running),
			finding("web", check.Kept, inuse.Running),
			finding("old", check.Gone, inuse.Rollback),
		},
		Failures: []check.Failure{{Repo: images.Repo{Name: "secret"}, Err: errors.New("access denied")}},
	}}
	metrics := prometheus.NewRegistry()
	watcher := New(checker, metrics)
	expectAtRisk := func(want string) {
		t.Helper()
		if err := testutil.GatherAndCompare(metrics, strings.NewReader(want), "ecr_keeper_image_at_risk"); err != nil {
			t.Fatal(err)
		}
	}

	watcher.checkOnce(context.Background())
	expectAtRisk(apiExpires)
	if got := testutil.ToFloat64(watcher.images.WithLabelValues("gone", "rollback")); got != 1 {
		t.Errorf("old versions lost or about to be: got %v, want 1", got)
	}
	if got := testutil.ToFloat64(watcher.failed); got != 1 {
		t.Errorf("failed repositories: got %v, want 1", got)
	}

	// The cluster cannot be read: an alert that fires must keep firing.
	checker.err = errors.New("no connection")
	watcher.checkOnce(context.Background())
	expectAtRisk(apiExpires)

	// The repository cannot be checked: the same.
	api := checker.report.Findings[0].Ref.Repo
	checker.err, checker.report = nil, check.Report{Failures: []check.Failure{{Repo: api, Err: errors.New("throttled")}}}
	watcher.checkOnce(context.Background())
	expectAtRisk(apiExpires)

	// watch is stopped in the middle of a check: the half report is not published.
	stopped, stop := context.WithCancel(context.Background())
	stop()
	checker.report = check.Report{}
	watcher.checkOnce(stopped)
	expectAtRisk(apiExpires)

	checker.report = check.Report{Findings: []check.Finding{finding("api", check.Kept, inuse.Running)}}
	watcher.checkOnce(context.Background())
	if got := testutil.CollectAndCount(watcher.atRisk); got != 0 {
		t.Errorf("images at risk after the fix: got %d, want 0", got)
	}
}
