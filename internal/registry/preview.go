package registry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/iasonS/ecr-keeper/internal/images"
)

const (
	defaultPoll    = 2 * time.Second
	previewTimeout = 5 * time.Minute
)

// errBusy means another caller runs a preview of the same repository. ECR keeps only one per
// repository, so a new one replaces the results of the last.
var errBusy = errors.New("another lifecycle preview of this repository is running")

// Removal is what the lifecycle policy will do to one image at its next run.
type Removal struct {
	Rule    int  // priority of the rule that matched
	Archive bool // moved to archive storage instead of deleted
}

// Preview asks ECR which images a lifecycle policy would remove now, by digest. ECR works the
// answer out itself and removes nothing. An empty policy means the one the repository has; a
// repository without a policy removes nothing. While another caller's preview is in the way,
// Preview waits and starts over.
func (e *ECR) Preview(ctx context.Context, repo images.Repo, policy string) (map[string]Removal, error) {
	ctx, cancel := context.WithTimeout(ctx, previewTimeout)
	defer cancel()
	for {
		removals, err := e.previewOnce(ctx, repo, policy)
		if !errors.Is(err, errBusy) {
			return removals, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(e.pollInterval()):
		}
	}
}

func (e *ECR) previewOnce(ctx context.Context, repo images.Repo, policy string) (map[string]Removal, error) {
	client := e.client(repo)
	start := &ecr.StartLifecyclePolicyPreviewInput{
		RegistryId:     aws.String(repo.Account),
		RepositoryName: aws.String(repo.Name),
	}
	if policy != "" {
		start.LifecyclePolicyText = aws.String(policy)
	}

	started, err := client.StartLifecyclePolicyPreview(ctx, start)
	if _, noPolicy := errors.AsType[*types.LifecyclePolicyNotFoundException](err); noPolicy {
		return nil, nil
	}
	if _, busy := errors.AsType[*types.LifecyclePolicyPreviewInProgressException](err); busy {
		return nil, errBusy
	}
	if err != nil {
		return nil, fmt.Errorf("start lifecycle preview: %w", err)
	}
	return e.readPreview(ctx, client, repo, aws.ToString(started.LifecyclePolicyText))
}

// readPreview returns errBusy when the results are not those of the policy we started.
func (e *ECR) readPreview(ctx context.Context, client *ecr.Client, repo images.Repo, policy string) (map[string]Removal, error) {
	request := &ecr.GetLifecyclePolicyPreviewInput{
		RegistryId:     aws.String(repo.Account),
		RepositoryName: aws.String(repo.Name),
	}
	waiter := ecr.NewLifecyclePolicyPreviewCompleteWaiter(client, func(options *ecr.LifecyclePolicyPreviewCompleteWaiterOptions) {
		options.MinDelay = e.pollInterval()
		options.MaxDelay = 5 * e.pollInterval()
	})
	if err := waiter.Wait(ctx, request, previewTimeout); err != nil {
		return nil, fmt.Errorf("wait for lifecycle preview: %w", err)
	}

	removals := map[string]Removal{}
	pages := ecr.NewGetLifecyclePolicyPreviewPaginator(client, request)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("read lifecycle preview: %w", err)
		}
		// Another caller may have started a new preview since ours. Its page is empty until it
		// is done, which would read as "nothing is removed", and then it answers for their policy.
		if page.Status != types.LifecyclePolicyPreviewStatusComplete || aws.ToString(page.LifecyclePolicyText) != policy {
			return nil, errBusy
		}
		for _, result := range page.PreviewResults {
			removals[aws.ToString(result.ImageDigest)] = Removal{
				Rule:    int(aws.ToInt32(result.AppliedRulePriority)),
				Archive: result.Action != nil && result.Action.Type == types.ImageActionTypeTransition,
			}
		}
	}
	return removals, nil
}

func (e *ECR) pollInterval() time.Duration {
	if e.poll == 0 {
		return defaultPoll
	}
	return e.poll
}
