package registry

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/iasonS/ecr-keeper/internal/fakeecr"
	"github.com/iasonS/ecr-keeper/internal/images"
)

var repo = images.Repo{Account: "123456789012", Region: "eu-west-1", Name: "api"}

func connect(t *testing.T, fake *fakeecr.Server) *ECR {
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return &ECR{Account: repo.Account, Config: aws.Config{
		BaseEndpoint: aws.String(server.URL),
		Credentials:  credentials.NewStaticCredentialsProvider("test", "test", ""),
	}, poll: time.Millisecond}
}

func TestListReadsEveryPage(t *testing.T) {
	ecr := connect(t, &fakeecr.Server{PageSize: 1, Repositories: map[string][]fakeecr.Image{"api": {
		{Digest: "sha256:a", Tags: []string{"v1", "v2"}}, {Digest: "sha256:b", Archived: true}, {Digest: "sha256:c"},
	}}})

	active, err := ecr.List(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if want := []images.Image{{Digest: "sha256:a", Tags: []string{"v1", "v2"}}, {Digest: "sha256:c"}}; !reflect.DeepEqual(active, want) {
		t.Fatalf("active: got %+v, want %+v", active, want)
	}

	all, err := ecr.ListWithArchived(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || !all[1].Archived {
		t.Fatalf("with archived: got %+v", all)
	}
}

func TestMissingRepositoryHasNoImages(t *testing.T) {
	found, err := connect(t, &fakeecr.Server{}).ListWithArchived(context.Background(), repo)
	if err != nil || found != nil {
		t.Fatalf("got %+v and error %v, want nothing", found, err)
	}
}

func TestOnlyRepositoriesOfOtherAccountsAreNotOurs(t *testing.T) {
	ecr := connect(t, &fakeecr.Server{Denied: map[string]bool{"api": true}})

	_, err := ecr.ListWithArchived(t.Context(), images.Repo{Account: "602401143452", Region: "eu-west-1", Name: "api"})
	if !errors.Is(err, ErrNotOurs) {
		t.Errorf("another account: got %v, want ErrNotOurs", err)
	}
	_, err = ecr.ListWithArchived(t.Context(), repo)
	if err == nil || errors.Is(err, ErrNotOurs) {
		t.Errorf("our own account: got %v, want a failure about the missing permission", err)
	}
}

func TestPreviewWaitsAndReadsEveryPage(t *testing.T) {
	fake := &fakeecr.Server{PageSize: 1, Repositories: map[string][]fakeecr.Image{"api": {
		{Digest: "sha256:a", Expires: 1}, {Digest: "sha256:b"}, {Digest: "sha256:c", Expires: 4},
	}}}
	removals, err := connect(t, fake).Preview(context.Background(), repo, "{new policy}")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]Removal{"sha256:a": {Rule: 1}, "sha256:c": {Rule: 4}}; !reflect.DeepEqual(removals, want) {
		t.Fatalf("got %+v, want %+v", removals, want)
	}
	if fake.PolicyTested != "{new policy}" {
		t.Fatalf("tested the policy %q", fake.PolicyTested)
	}
}

func TestPreviewStartsOverWhenAnotherCallerIsInTheWay(t *testing.T) {
	tests := map[string]*fakeecr.Server{
		"another preview runs at the start":       {BusyStarts: 2},
		"another preview replaces the first read": {Restarts: 1},
		"the results are for another policy":      {OtherPolicy: 1},
	}
	for name, fake := range tests {
		t.Run(name, func(t *testing.T) {
			fake.Repositories = map[string][]fakeecr.Image{"api": {{Digest: "sha256:a", Expires: 1}}}
			removals, err := connect(t, fake).Preview(t.Context(), repo, "")
			if err != nil {
				t.Fatal(err)
			}
			if want := map[string]Removal{"sha256:a": {Rule: 1}}; !reflect.DeepEqual(removals, want) {
				t.Fatalf("got %+v, want %+v", removals, want)
			}
		})
	}
}

func TestRepositoryWithoutPolicyRemovesNothing(t *testing.T) {
	fake := &fakeecr.Server{
		Repositories: map[string][]fakeecr.Image{"api": {{Digest: "sha256:a", Expires: 1}}}, NoPolicy: map[string]bool{"api": true},
	}
	removals, err := connect(t, fake).Preview(context.Background(), repo, "")
	if err != nil || len(removals) != 0 {
		t.Fatalf("got %+v and error %v, want nothing", removals, err)
	}
}

func TestAddAndRemoveTag(t *testing.T) {
	fake := &fakeecr.Server{Repositories: map[string][]fakeecr.Image{"api": {{Digest: "sha256:a", Tags: []string{"v1"}}}}}
	ecr := connect(t, fake)

	if err := ecr.AddTag(context.Background(), repo, "sha256:a", "in-use-prod-a"); err != nil {
		t.Fatal(err)
	}
	if got := fake.Repositories["api"][0].Tags; !reflect.DeepEqual(got, []string{"v1", "in-use-prod-a"}) {
		t.Fatalf("after adding: %v", got)
	}
	if err := ecr.RemoveTag(context.Background(), repo, "in-use-prod-a"); err != nil {
		t.Fatal(err)
	}
	if got := fake.Repositories["api"][0].Tags; !reflect.DeepEqual(got, []string{"v1"}) {
		t.Fatalf("after removing: %v", got)
	}
}
