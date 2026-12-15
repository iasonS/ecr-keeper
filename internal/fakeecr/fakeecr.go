// Package fakeecr is an ECR API for tests. It holds images in memory and answers the calls
// ecr-keeper makes. A lifecycle preview returns the images that were marked to expire; it
// does not evaluate a policy.
package fakeecr

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Image is one image in a repository.
type Image struct {
	Digest   string   `json:"digest"`
	Tags     []string `json:"tags"`
	Archived bool     `json:"archived"`
	Expires  int      `json:"expires"` // priority of the rule that removes it; 0 keeps it
}

// Server is the fake. Repositories maps a repository name to its images.
type Server struct {
	Repositories map[string][]Image
	NoPolicy     map[string]bool // repositories without a lifecycle policy
	Denied       map[string]bool // repositories that may not be read
	PageSize     int             // images per page; 0 means all in one page
	BusyStarts   int             // this many previews are refused because another one runs
	Restarts     int             // this many completed previews are replaced by another caller's
	OtherPolicy  int             // this many previews answer for another caller's policy

	mutex        sync.Mutex
	polls        map[string]int
	PolicyTested string // the policy text of the last preview
}

type request struct {
	RepositoryName      string
	LifecyclePolicyText string
	NextToken           string
	ImageTag            string
	ImageDigest         string
	ImageIDs            []imageID
	Filter              struct{ ImageStatus string }
}

type imageID struct {
	ImageDigest string `json:"imageDigest,omitempty"`
	ImageTag    string `json:"imageTag,omitempty"`
}

// ServeHTTP answers ECR calls, which are all POST. A GET returns the images it holds now.
func (s *Server) ServeHTTP(out http.ResponseWriter, in *http.Request) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if in.Method == http.MethodGet {
		reply(out, s.Repositories)
		return
	}

	if in.Header.Get("X-Amz-Target") == "" {
		replyIdentity(out)
		return
	}
	var body request
	if err := json.NewDecoder(in.Body).Decode(&body); err != nil {
		fail(out, "InvalidParameterException")
		return
	}
	if s.Denied[body.RepositoryName] {
		fail(out, "AccessDeniedException")
		return
	}
	if _, exists := s.Repositories[body.RepositoryName]; !exists {
		fail(out, "RepositoryNotFoundException")
		return
	}

	_, operation, _ := strings.Cut(in.Header.Get("X-Amz-Target"), ".")
	switch operation {
	case "DescribeImages":
		s.describeImages(out, body)
	case "StartLifecyclePolicyPreview":
		s.startPreview(out, body)
	case "GetLifecyclePolicyPreview":
		s.getPreview(out, body)
	case "BatchGetImage":
		reply(out, map[string]any{"images": []any{map[string]any{"imageManifest": "{}", "imageId": body.ImageIDs[0]}}})
	case "PutImage":
		s.putImage(out, body)
	case "BatchDeleteImage":
		s.deleteTag(out, body)
	default:
		fail(out, "UnsupportedCommandType")
	}
}

// replyIdentity answers the one STS call, so that one address can stand in for all of AWS.
func replyIdentity(out http.ResponseWriter) {
	out.Header().Set("Content-Type", "text/xml")
	_, _ = io.WriteString(out, `<GetCallerIdentityResponse><GetCallerIdentityResult>`+ // fails only when the client hung up
		`<Account>123456789012</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`)
}

func (s *Server) describeImages(out http.ResponseWriter, body request) {
	var details []any
	for _, image := range s.Repositories[body.RepositoryName] {
		status := "ACTIVE"
		if image.Archived {
			status = "ARCHIVED"
		}
		wanted := body.Filter.ImageStatus
		if wanted == "" {
			wanted = "ACTIVE" // as ECR does
		}
		if wanted == "ANY" || wanted == status {
			details = append(details, map[string]any{"imageDigest": image.Digest, "imageTags": image.Tags, "imageStatus": status})
		}
	}
	s.replyPage(out, "imageDetails", details, body.NextToken, map[string]any{})
}

func (s *Server) startPreview(out http.ResponseWriter, body request) {
	if s.NoPolicy[body.RepositoryName] && body.LifecyclePolicyText == "" {
		fail(out, "LifecyclePolicyNotFoundException")
		return
	}
	if s.BusyStarts > 0 {
		s.BusyStarts--
		fail(out, "LifecyclePolicyPreviewInProgressException")
		return
	}
	s.PolicyTested = body.LifecyclePolicyText
	if s.polls == nil {
		s.polls = map[string]int{}
	}
	s.polls[body.RepositoryName] = 0
	reply(out, map[string]any{"status": "IN_PROGRESS", "lifecyclePolicyText": s.PolicyTested})
}

// getPreview is still in progress at the first call after a start.
func (s *Server) getPreview(out http.ResponseWriter, body request) {
	s.polls[body.RepositoryName]++
	if s.polls[body.RepositoryName] == 1 {
		reply(out, map[string]any{"status": "IN_PROGRESS"})
		return
	}
	if s.polls[body.RepositoryName] > 2 && s.Restarts > 0 {
		s.Restarts--
		reply(out, map[string]any{"status": "IN_PROGRESS"})
		return
	}
	if s.polls[body.RepositoryName] > 2 && s.OtherPolicy > 0 {
		s.OtherPolicy--
		reply(out, map[string]any{"status": "COMPLETE", "lifecyclePolicyText": "{their policy}"})
		return
	}
	var results []any
	for _, image := range s.Repositories[body.RepositoryName] {
		if image.Expires > 0 {
			results = append(results, map[string]any{
				"imageDigest": image.Digest, "appliedRulePriority": image.Expires, "action": map[string]string{"type": "EXPIRE"},
			})
		}
	}
	s.replyPage(out, "previewResults", results, body.NextToken, map[string]any{"status": "COMPLETE", "lifecyclePolicyText": s.PolicyTested})
}

func (s *Server) putImage(out http.ResponseWriter, body request) {
	held := s.Repositories[body.RepositoryName]
	at := slices.IndexFunc(held, func(image Image) bool { return image.Digest == body.ImageDigest })
	if at < 0 {
		fail(out, "ImageNotFoundException")
		return
	}
	held[at].Tags = append(held[at].Tags, body.ImageTag)
	reply(out, map[string]any{})
}

// deleteTag deletes the image with its last tag, as ECR does.
func (s *Server) deleteTag(out http.ResponseWriter, body request) {
	var left []Image
	for _, image := range s.Repositories[body.RepositoryName] {
		had := len(image.Tags)
		image.Tags = slices.DeleteFunc(slices.Clone(image.Tags), func(tag string) bool { return tag == body.ImageIDs[0].ImageTag })
		if had == 0 || len(image.Tags) > 0 {
			left = append(left, image)
		}
	}
	s.Repositories[body.RepositoryName] = left
	reply(out, map[string]any{})
}

// replyPage sends one page. The token is the number of pages already sent, as that many "x".
func (s *Server) replyPage(out http.ResponseWriter, field string, items []any, token string, body map[string]any) {
	size := s.PageSize
	if size == 0 {
		size = len(items)
	}
	start := min(len(token)*size, len(items))
	end := min(start+size, len(items))
	body[field] = items[start:end]
	if end < len(items) {
		body["nextToken"] = token + "x"
	}
	reply(out, body)
}

func reply(out http.ResponseWriter, body any) {
	out.Header().Set("Content-Type", "application/x-amz-json-1.1")
	_ = json.NewEncoder(out).Encode(body) // fails only when the client hung up
}

func fail(out http.ResponseWriter, code string) {
	out.Header().Set("Content-Type", "application/x-amz-json-1.1")
	out.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(out).Encode(map[string]string{"__type": code, "message": code})
}
