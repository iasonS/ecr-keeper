package check

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/iasonS/ecr-keeper/internal/images"
	"github.com/iasonS/ecr-keeper/internal/inuse"
	"github.com/iasonS/ecr-keeper/internal/registry"
)

const (
	first  = "sha256:aaaaaaaaaaaa1111"
	second = "sha256:bbbbbbbbbbbb2222"
)

func repo(name string) images.Repo {
	return images.Repo{Account: "123456789012", Region: "eu-west-1", Name: name}
}

func running(name, tag, digest, pod string) inuse.Use {
	return inuse.Use{Ref: images.Ref{Repo: repo(name), Tag: tag, Digest: digest}, Need: inuse.Running, By: "pod " + pod}
}

func named(need inuse.Need, name, tag, by string) inuse.Use {
	return inuse.Use{Ref: images.Ref{Repo: repo(name), Tag: tag}, Need: need, By: by}
}

type fakeCluster []inuse.Use

func (f fakeCluster) All(context.Context) ([]inuse.Use, error) { return f, nil }

type fakeRegistry struct {
	images   map[string][]images.Image // by repository name
	removals map[string]map[string]registry.Removal
	broken   string // a repository whose preview fails

	mutex    sync.Mutex // repositories are checked in parallel
	policies []string
}

func (f *fakeRegistry) ListWithArchived(_ context.Context, repo images.Repo) ([]images.Image, error) {
	if repo.Account == "602401143452" {
		return nil, registry.ErrNotOurs
	}
	return f.images[repo.Name], nil
}

func (f *fakeRegistry) Preview(_ context.Context, repo images.Repo, policy string) (map[string]registry.Removal, error) {
	if repo.Name == f.broken {
		return nil, errors.New("access denied")
	}
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.policies = append(f.policies, policy)
	return f.removals[repo.Name], nil
}

func run(t *testing.T, checker Checker) Report {
	t.Helper()
	report, err := checker.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestWhatHappensToAnImage(t *testing.T) {
	tests := map[string]struct {
		held     []images.Image
		removals map[string]registry.Removal
		want     string
	}{
		"kept":     {held: []images.Image{{Digest: first, Tags: []string{"v1"}}}, want: "kept"},
		"gone":     {want: "not in ECR"},
		"archived": {held: []images.Image{{Digest: first, Archived: true}}, want: "in the archive, cannot be pulled"},
		"expires": {
			held:     []images.Image{{Digest: first, Tags: []string{"v1"}}},
			removals: map[string]registry.Removal{first: {Rule: 2}},
			want:     "deleted within a day by rule 2",
		},
		"archives": {
			held:     []images.Image{{Digest: first, Tags: []string{"v1"}}},
			removals: map[string]registry.Removal{first: {Rule: 3, Archive: true}},
			want:     "archived within a day by rule 3",
		},
		"another image expires": {
			held:     []images.Image{{Digest: first, Tags: []string{"v1"}}, {Digest: second}},
			removals: map[string]registry.Removal{second: {Rule: 1}},
			want:     "kept",
		},
		"the tag moved and the old image expires": {
			held:     []images.Image{{Digest: first}, {Digest: second, Tags: []string{"v1"}}},
			removals: map[string]registry.Removal{first: {Rule: 1}},
			want:     "deleted within a day by rule 1; a restart pulls another image, the tag moved",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			report := run(t, Checker{
				Cluster: fakeCluster{running("api", "v1", first, "web/api-1")},
				Registry: &fakeRegistry{
					images:   map[string][]images.Image{"api": test.held},
					removals: map[string]map[string]registry.Removal{"api": test.removals},
				},
			})
			if len(report.Findings) != 1 {
				t.Fatalf("got %d findings, want 1", len(report.Findings))
			}
			if got := report.Findings[0].Outcome(); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
			if got, want := report.AtRisk() == 1, test.want != "kept"; got != want {
				t.Errorf("at risk: got %v, want %v", got, want)
			}
		})
	}
}

func TestOneFindingPerImageNamedByItsMostUrgentUse(t *testing.T) {
	report := run(t, Checker{
		Cluster: fakeCluster{
			named(inuse.Rollback, "api", "v1", "replicaset web/api-5d"),
			named(inuse.Scheduled, "api", "v1", "deployment web/api"),
			running("api", "v1", first, "web/api-1"),
			running("api", "v1", first, "web/api-2"),
		},
		Registry: &fakeRegistry{images: map[string][]images.Image{"api": {{Digest: first, Tags: []string{"v1"}}}}},
	})
	want := []Finding{{
		Ref: images.Ref{Repo: repo("api"), Tag: "v1", Digest: first}, Status: Kept,
		Need: inuse.Running, UsedBy: []string{"pod web/api-1", "pod web/api-2"},
	}}
	if !reflect.DeepEqual(report.Findings, want) {
		t.Fatalf("got %+v, want %+v", report.Findings, want)
	}
}

func TestLostImagesWithTheSameTagAreCountedOnTheirOwn(t *testing.T) {
	report := run(t, Checker{
		Cluster: fakeCluster{
			named(inuse.Scheduled, "api", "prod", "deployment web/api"),
			running("api", "prod", first, "web/api-1"),
			running("api", "prod", second, "web/api-2"),
		},
		Registry: &fakeRegistry{},
	})
	if len(report.Findings) != 2 || report.AtRisk() != 2 {
		t.Fatalf("got %+v, want one finding for each of the two images", report.Findings)
	}
}

func TestPrint(t *testing.T) {
	report := run(t, Checker{
		Cluster: fakeCluster{
			named(inuse.Rollback, "api", "v0", "replicaset web/api-old"),
			named(inuse.Scheduled, "report", "v1", "cronjob web/report"),
			running("api", "v1", first, "web/api-1"),
			running("api", "v1", first, "web/api-2"),
			running("web", "v1", second, "web/web-1"),
			running("secret", "v1", second, "web/secret-1"),
		},
		Registry: &fakeRegistry{
			images: map[string][]images.Image{
				"api":    {{Digest: first, Tags: []string{"v1"}}},
				"web":    {{Digest: second, Tags: []string{"v1"}}},
				"secret": {{Digest: second, Tags: []string{"v1"}}},
			},
			removals: map[string]map[string]registry.Removal{"api": {first: {Rule: 2}}},
			broken:   "secret",
		},
	})

	var out strings.Builder
	report.Print(&out, true)
	want := `NEED        IMAGE                   WHAT HAPPENS                     USED BY
running     api:v1 (aaaaaaaaaaaa)   deleted within a day by rule 2   pod web/api-1 and 1 more
scheduled   report:v1               not in ECR                       cronjob web/report
rollback    api:v0                  not in ECR                       replicaset web/api-old

could not check secret in full: access denied
4 images in 4 repositories: 2 at risk, 1 old versions lost or about to be, 1 kept
`
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out.String(), want)
	}

	out.Reset()
	report.Print(&out, false)
	if want := strings.Replace(want, "rollback    api:v0                  not in ECR                       replicaset web/api-old\n", "", 1); out.String() != want {
		t.Fatalf("without old versions: got\n%s\nwant\n%s", out.String(), want)
	}
}

func TestFailedPreviewStillReportsWhatIsGone(t *testing.T) {
	report := run(t, Checker{
		Cluster: fakeCluster{running("api", "v1", first, "web/api-1"), running("api", "v2", second, "web/api-2")},
		Registry: &fakeRegistry{
			images: map[string][]images.Image{"api": {{Digest: second, Tags: []string{"v2"}}}}, broken: "api",
		},
	})
	if len(report.Failures) != 1 || len(report.Findings) != 1 || report.Findings[0].Status != Gone {
		t.Fatalf("got %+v, want one failure and the gone image api:v1", report)
	}
}

func TestPrintGroupsWhatWasNotChecked(t *testing.T) {
	denied := func(name string) Failure {
		return Failure{Repo: repo(name), Err: &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "not allowed on " + name}}
	}
	report := run(t, Checker{
		Cluster: fakeCluster{{
			Ref:  images.Ref{Repo: images.Repo{Account: "602401143452", Region: "eu-west-1", Name: "eks/coredns"}, Tag: "v1"},
			Need: inuse.Running, By: "pod kube-system/coredns-1",
		}},
		Registry: &fakeRegistry{},
	})
	report.Failures = []Failure{denied("api"), denied("web"), {Repo: repo("slow"), Err: errors.New("timeout")}}

	var out strings.Builder
	report.Print(&out, false)
	want := `skipped 1 repositories of account 602401143452, which this AWS identity may not read
could not check api and 1 more in full: AccessDeniedException: not allowed on api
could not check slow in full: timeout
0 images in 1 repositories: 0 at risk, 0 old versions lost or about to be, 0 kept
`
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out.String(), want)
	}
}

func TestPolicyAndRepositoryAreUsed(t *testing.T) {
	fake := &fakeRegistry{images: map[string][]images.Image{
		"api": {{Digest: first, Tags: []string{"v1"}}}, "web": {{Digest: second, Tags: []string{"v1"}}},
	}}
	report := run(t, Checker{
		Cluster:  fakeCluster{running("api", "v1", first, "web/api-1"), running("web", "v1", second, "web/web-1")},
		Registry: fake, Policy: "{new policy}", Repository: "api",
	})
	if report.Repositories != 1 || !reflect.DeepEqual(fake.policies, []string{"{new policy}"}) {
		t.Fatalf("checked %d repositories with the policies %q", report.Repositories, fake.policies)
	}
}
