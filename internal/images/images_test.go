package images

import "testing"

const (
	digest   = "sha256:3f2a9c1b4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8"
	other    = "sha256:aaaa9c1b4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8"
	registry = "123456789012.dkr.ecr.eu-west-1.amazonaws.com"
)

var repo = Repo{Account: "123456789012", Region: "eu-west-1", Name: "team/api"}

func TestParseName(t *testing.T) {
	tests := map[string]struct {
		name string
		want Ref
	}{
		"tag":             {name: registry + "/team/api:v1", want: Ref{Repo: repo, Tag: "v1"}},
		"digest":          {name: registry + "/team/api@" + digest, want: Ref{Repo: repo, Digest: digest}},
		"digest wins":     {name: registry + "/team/api:v1@" + digest, want: Ref{Repo: repo, Digest: digest}},
		"neither":         {name: registry + "/team/api", want: Ref{Repo: repo, Tag: "latest"}},
		"dual-stack":      {name: "123456789012.dkr-ecr.eu-west-1.on.aws/team/api:v1", want: Ref{Repo: repo, Tag: "v1"}},
		"FIPS":            {name: "123456789012.dkr.ecr-fips.eu-west-1.amazonaws.com/team/api:v1", want: Ref{Repo: repo, Tag: "v1"}},
		"FIPS dual-stack": {name: "123456789012.dkr-ecr-fips.eu-west-1.on.aws/team/api:v1", want: Ref{Repo: repo, Tag: "v1"}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, found := ParseName(test.name)
			if !found || got != test.want {
				t.Fatalf("got %+v (found %v), want %+v", got, found, test.want)
			}
		})
	}
}

func TestParseNameSkipsOtherRegistries(t *testing.T) {
	for _, name := range []string{"nginx:1.27", "public.ecr.aws/nginx/nginx:1.27", "ghcr.io/team/api@" + digest, ""} {
		if got, found := ParseName(name); found {
			t.Errorf("%q was read as the ECR image %+v", name, got)
		}
	}
}

func TestParseContainer(t *testing.T) {
	ref, _ := ParseContainer(registry+"/team/api:v1", registry+"/team/api@"+digest)
	if want := (Ref{Repo: repo, Tag: "v1", Digest: digest}); ref != want {
		t.Fatalf("running: got %+v, want %+v", ref, want)
	}
	ref, _ = ParseContainer(registry+"/team/api:v1", "")
	if want := (Ref{Repo: repo, Tag: "v1"}); ref != want {
		t.Fatalf("not pulled yet: got %+v, want %+v", ref, want)
	}
	ref, _ = ParseContainer(registry+"/team/api:v1", registry+"/team/api-canary@"+digest)
	if want := (Ref{Repo: repo, Tag: "v1"}); ref != want {
		t.Fatalf("image ID of another repository: got %+v, want %+v", ref, want)
	}
}

func TestFindPrefersTheDigest(t *testing.T) {
	// v1 moved to another image after the pod started.
	held := []Image{{Digest: other, Tags: []string{"v1"}}, {Digest: digest}}

	if image, found := Find(Ref{Repo: repo, Tag: "v1", Digest: digest}, held); !found || image.Digest != digest {
		t.Fatalf("by digest: got %+v (found %v)", image, found)
	}
	if image, found := Find(Ref{Repo: repo, Tag: "v1"}, held); !found || image.Digest != other {
		t.Fatalf("by tag: got %+v (found %v)", image, found)
	}
	if _, found := Find(Ref{Repo: repo, Tag: "v1", Digest: digest}, held[:1]); found {
		t.Fatal("an image that is gone was found through its moved tag")
	}
}
