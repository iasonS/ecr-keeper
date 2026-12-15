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
	previewPoll    = 2 * time.Second
	previewMaxPoll = 10 * time.Second
	previewTimeout = 5 * time.Minute
)

// Removal is what the lifecycle policy will do to one image at its next run.
type Removal struct {
	Rule    int  // priority of the rule that matched
	Archive bool // moved to archive storage instead of deleted
}

// Preview asks ECR which images a lifecycle policy would remove now, by digest. ECR works the
// answer out itself and removes nothing. An empty policy means the one the repository has; a
// repository without a policy removes nothing.
func (e *ECR) Preview(ctx context.Context, repo images.Repo, policy string) (map[string]Removal, error) {
	client := e.client(repo)
	start := &ecr.StartLifecyclePolicyPreviewInput{
		RegistryId:     aws.String(repo.Account),
		RepositoryName: aws.String(repo.Name),
	}
	if policy != "" {
		start.LifecyclePolicyText = aws.String(policy)
	}

	_, err := client.StartLifecyclePolicyPreview(ctx, start)
	var noPolicy *types.LifecyclePolicyNotFoundException
	if errors.As(err, &noPolicy) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("starting the lifecycle preview: %w", err)
	}
	return readPreview(ctx, client, repo)
}

func readPreview(ctx context.Context, client *ecr.Client, repo images.Repo) (map[string]Removal, error) {
	request := &ecr.GetLifecyclePolicyPreviewInput{
		RegistryId:     aws.String(repo.Account),
		RepositoryName: aws.String(repo.Name),
	}
	waiter := ecr.NewLifecyclePolicyPreviewCompleteWaiter(client, func(options *ecr.LifecyclePolicyPreviewCompleteWaiterOptions) {
		options.MinDelay = previewPoll
		options.MaxDelay = previewMaxPoll
	})
	if err := waiter.Wait(ctx, request, previewTimeout); err != nil {
		return nil, fmt.Errorf("waiting for the lifecycle preview: %w", err)
	}

	removals := map[string]Removal{}
	pages := ecr.NewGetLifecyclePolicyPreviewPaginator(client, request)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("reading the lifecycle preview: %w", err)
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
