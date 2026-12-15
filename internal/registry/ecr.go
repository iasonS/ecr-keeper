// Package registry reads and writes image tags in ECR.
package registry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"

	"github.com/iasonS/ecr-keeper/internal/images"
)

// ECR talks to ECR in whichever region a repository is in.
type ECR struct {
	Config  aws.Config
	Account string // the AWS account the credentials belong to

	poll time.Duration // between looks at a running preview; 0 means defaultPoll
}

func (e *ECR) client(repo images.Repo) *ecr.Client {
	return ecr.NewFromConfig(e.Config, func(options *ecr.Options) { options.Region = repo.Region })
}

// List returns every image of a repository that can be pulled.
func (e *ECR) List(ctx context.Context, repo images.Repo) ([]images.Image, error) {
	return e.list(ctx, repo, types.ImageStatusFilterActive)
}

// ErrNotOurs means a repository belongs to another AWS account that does not let us read it.
// Every EKS cluster has some: its add-ons come from AWS's own registry.
var ErrNotOurs = errors.New("repository of another account, not readable")

// ListWithArchived also returns the images in archive storage. A repository that does not
// exist has no images.
func (e *ECR) ListWithArchived(ctx context.Context, repo images.Repo) ([]images.Image, error) {
	found, err := e.list(ctx, repo, types.ImageStatusFilterAny)
	if _, missing := errors.AsType[*types.RepositoryNotFoundException](err); missing {
		return nil, nil
	}
	if repo.Account != e.Account && errorCode(err) == "AccessDeniedException" {
		return nil, ErrNotOurs
	}
	return found, err
}

// errorCode is the code of an error that AWS answered with, or empty for any other error.
func errorCode(err error) string {
	if answer, found := errors.AsType[smithy.APIError](err); found {
		return answer.ErrorCode()
	}
	return ""
}

func (e *ECR) list(ctx context.Context, repo images.Repo, status types.ImageStatusFilter) ([]images.Image, error) {
	pages := ecr.NewDescribeImagesPaginator(e.client(repo), &ecr.DescribeImagesInput{
		RegistryId:     aws.String(repo.Account),
		RepositoryName: aws.String(repo.Name),
		Filter:         &types.DescribeImagesFilter{ImageStatus: status},
	})

	var found []images.Image
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, detail := range page.ImageDetails {
			found = append(found, images.Image{
				Digest: aws.ToString(detail.ImageDigest),
				Tags:   detail.ImageTags,
				// An image on its way out of the archive cannot be pulled yet either.
				Archived: detail.ImageStatus == types.ImageStatusArchived || detail.ImageStatus == types.ImageStatusActivating,
			})
		}
	}
	return found, nil
}

// AddTag gives an image one more tag by putting its own manifest again under that tag.
func (e *ECR) AddTag(ctx context.Context, repo images.Repo, digest, tag string) error {
	client := e.client(repo)
	got, err := client.BatchGetImage(ctx, &ecr.BatchGetImageInput{
		RegistryId:     aws.String(repo.Account),
		RepositoryName: aws.String(repo.Name),
		ImageIds:       []types.ImageIdentifier{{ImageDigest: aws.String(digest)}},
	})
	if err != nil {
		return err
	}
	if len(got.Images) == 0 {
		return fmt.Errorf("image %s is not in %s", digest, repo.Name)
	}

	_, err = client.PutImage(ctx, &ecr.PutImageInput{
		RegistryId:             aws.String(repo.Account),
		RepositoryName:         aws.String(repo.Name),
		ImageManifest:          got.Images[0].ImageManifest,
		ImageManifestMediaType: got.Images[0].ImageManifestMediaType,
		ImageDigest:            aws.String(digest),
		ImageTag:               aws.String(tag),
	})
	var exists *types.ImageAlreadyExistsException
	if errors.As(err, &exists) {
		return nil
	}
	return err
}

// RemoveTag removes one tag. ECR deletes an image when its last tag goes, so the plan
// never asks for that.
func (e *ECR) RemoveTag(ctx context.Context, repo images.Repo, tag string) error {
	out, err := e.client(repo).BatchDeleteImage(ctx, &ecr.BatchDeleteImageInput{
		RegistryId:     aws.String(repo.Account),
		RepositoryName: aws.String(repo.Name),
		ImageIds:       []types.ImageIdentifier{{ImageTag: aws.String(tag)}},
	})
	if err != nil {
		return err
	}
	if len(out.Failures) > 0 {
		return fmt.Errorf("%s: %s", out.Failures[0].FailureCode, aws.ToString(out.Failures[0].FailureReason))
	}
	return nil
}
