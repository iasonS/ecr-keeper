// Package check finds the images a cluster needs that ECR no longer has, or is about to remove.
package check

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/iasonS/ecr-keeper/internal/images"
	"github.com/iasonS/ecr-keeper/internal/inuse"
	"github.com/iasonS/ecr-keeper/internal/registry"
)

// ECR runs one preview per repository at a time; this many repositories are read together.
const parallelRepositories = 5

// Status is what happens to an image the cluster needs.
type Status string

const (
	Gone     Status = "gone"     // ECR does not have it
	Archived Status = "archived" // in archive storage, where it cannot be pulled
	Expires  Status = "expires"  // the next lifecycle run deletes it
	Archives Status = "archives" // the next lifecycle run moves it to archive storage
	Kept     Status = "kept"
)

// Statuses lists every status, the most urgent first.
var Statuses = []Status{Gone, Archived, Expires, Archives, Kept}

// Finding is one image the cluster needs and what happens to it.
type Finding struct {
	Ref      images.Ref
	Status   Status
	Rule     int        // priority of the lifecycle rule; 0 unless the status is Expires or Archives
	TagMoved bool       // a pod runs this image, but its tag now points at another one
	Need     inuse.Need // the most urgent need
	UsedBy   []string   // everything with that need
}

// AtRisk says that ECR lost or is about to lose an image the cluster runs or starts next. An old
// version that can no longer be rolled back to is reported, but is not at risk.
func (f Finding) AtRisk() bool {
	return f.Status != Kept && f.Need != inuse.Rollback
}

// Failure is a repository that could not be checked in full. Its images that are already lost are
// still among the findings.
type Failure struct {
	Repo images.Repo
	Err  error
}

// Report is the result of one check.
type Report struct {
	Findings     []Finding
	Failures     []Failure
	Skipped      []images.Repo // in another account that does not let us read them
	Repositories int
}

// Cluster lists the images a cluster needs.
type Cluster interface {
	All(ctx context.Context) ([]inuse.Use, error)
}

// Registry reads what ECR holds and what a lifecycle policy would remove.
type Registry interface {
	ListWithArchived(ctx context.Context, repo images.Repo) ([]images.Image, error)
	Preview(ctx context.Context, repo images.Repo, policy string) (map[string]registry.Removal, error)
}

// Checker holds what a check needs.
type Checker struct {
	Cluster    Cluster
	Registry   Registry
	Policy     string // lifecycle policy to test; empty means the one each repository has
	Repository string // check only this repository; empty means all
}

// Run checks every repository the cluster uses. A repository that cannot be checked in full
// becomes a Failure and does not stop the others.
func (c *Checker) Run(ctx context.Context) (Report, error) {
	uses, err := c.Cluster.All(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("reading the cluster: %w", err)
	}

	byRepo := map[images.Repo][]inuse.Use{}
	for _, use := range uses {
		if c.Repository == "" || c.Repository == use.Ref.Repo.Name {
			byRepo[use.Ref.Repo] = append(byRepo[use.Ref.Repo], use)
		}
	}

	results := make(chan Report, len(byRepo))
	var group errgroup.Group
	group.SetLimit(parallelRepositories)
	for repo, repoUses := range byRepo {
		group.Go(func() error {
			results <- c.checkRepository(ctx, repo, repoUses)
			return nil
		})
	}
	_ = group.Wait() // a task never returns an error; it reports a Failure
	close(results)

	report := Report{Repositories: len(byRepo)}
	for result := range results {
		report.Findings = append(report.Findings, result.Findings...)
		report.Failures = append(report.Failures, result.Failures...)
		report.Skipped = append(report.Skipped, result.Skipped...)
	}
	report.sort()
	return report, nil
}

func (c *Checker) checkRepository(ctx context.Context, repo images.Repo, uses []inuse.Use) Report {
	held, err := c.Registry.ListWithArchived(ctx, repo)
	if errors.Is(err, registry.ErrNotOurs) {
		return Report{Skipped: []images.Repo{repo}}
	}
	if err != nil {
		return Report{Failures: []Failure{{Repo: repo, Err: err}}}
	}
	if len(held) == 0 {
		return Report{Findings: judge(uses, nil, nil)}
	}
	removals, err := c.Registry.Preview(ctx, repo, c.Policy)
	if err != nil {
		return Report{Findings: alreadyLost(uses, held), Failures: []Failure{{Repo: repo, Err: err}}}
	}
	return Report{Findings: judge(uses, held, removals)}
}

// alreadyLost returns what is known without a preview: the images that cannot be pulled now.
func alreadyLost(uses []inuse.Use, held []images.Image) []Finding {
	return slices.DeleteFunc(judge(uses, held, nil), func(finding Finding) bool { return finding.Status == Kept })
}

// judge turns the uses of one repository into one finding per image. The most urgent use of an
// image comes first, so it names the finding.
func judge(uses []inuse.Use, held []images.Image, removals map[string]registry.Removal) []Finding {
	slices.SortStableFunc(uses, func(a, b inuse.Use) int { return cmp.Compare(a.Need, b.Need) })

	var findings []Finding
	position := map[string]int{} // in findings, by digest, or by name when the digest is not known
	for _, use := range uses {
		image, found := images.Find(use.Ref, held)
		key := cmp.Or(image.Digest, use.Ref.Digest, use.Ref.String())
		at, seen := position[key]
		if !seen {
			at = len(findings)
			findings = append(findings, newFinding(use, image, found, held, removals))
			position[key] = at
		}
		if !found {
			position[use.Ref.String()] = at // the workload of this pod knows the lost image by name only
		}
		finding := &findings[at]
		if use.Need == finding.Need && !slices.Contains(finding.UsedBy, use.By) {
			finding.UsedBy = append(finding.UsedBy, use.By)
		}
	}
	return findings
}

func newFinding(use inuse.Use, image images.Image, found bool, held []images.Image, removals map[string]registry.Removal) Finding {
	status, rule := statusOf(image, found, removals)
	return Finding{Ref: use.Ref, Status: status, Rule: rule, TagMoved: tagMoved(use.Ref, held), Need: use.Need}
}

func statusOf(image images.Image, found bool, removals map[string]registry.Removal) (Status, int) {
	if !found {
		return Gone, 0
	}
	if image.Archived {
		return Archived, 0
	}
	removal, removed := removals[image.Digest]
	if !removed {
		return Kept, 0
	}
	if removal.Archive {
		return Archives, removal.Rule
	}
	return Expires, removal.Rule
}

// tagMoved compares the image a container runs with the image its tag points at now.
func tagMoved(ref images.Ref, held []images.Image) bool {
	if ref.Tag == "" || ref.Digest == "" {
		return false
	}
	tagged, found := images.Find(images.Ref{Repo: ref.Repo, Tag: ref.Tag}, held)
	return found && tagged.Digest != ref.Digest
}

// sort puts what breaks first on top, so two runs over the same cluster print the same.
func (r Report) sort() {
	slices.SortFunc(r.Findings, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(a.Need, b.Need),
			cmp.Compare(slices.Index(Statuses, a.Status), slices.Index(Statuses, b.Status)),
			cmp.Compare(a.Ref.String(), b.Ref.String()),
			cmp.Compare(a.Ref.Digest, b.Ref.Digest),
		)
	})
	slices.SortFunc(r.Failures, func(a, b Failure) int { return cmp.Compare(a.Repo.Name, b.Repo.Name) })
}

// AtRisk counts the images that may stop a pod from starting.
func (r Report) AtRisk() int {
	count := 0
	for _, finding := range r.Findings {
		if finding.AtRisk() {
			count++
		}
	}
	return count
}
