// Package images reads ECR image references out of what a cluster reports.
package images

import "regexp"

// Repo is one ECR repository.
type Repo struct {
	Account string
	Region  string
	Name    string
}

// Ref is one image in an ECR repository. The name api:v1 gives a tag and api@sha256:... gives a
// digest. A container that runs api:v1 gives both: the tag it asked for and what it got.
type Ref struct {
	Repo   Repo
	Tag    string
	Digest string
}

// Image is one image that ECR holds, with all of its tags.
type Image struct {
	Digest   string
	Tags     []string
	Archived bool // in archive storage, where it cannot be pulled
}

var ecrName = regexp.MustCompile(
	`^(\d{12})\.dkr[.-]ecr(?:-fips)?\.([a-z0-9-]+)\.(?:amazonaws\.com(?:\.cn)?|on\.aws)/([^@:]+)(?::([^@]+))?(?:@(sha256:[0-9a-f]+))?$`)

// ParseName reads an image name as a pod spec writes it. It reports false for an image that
// is not in ECR.
func ParseName(name string) (Ref, bool) {
	match := ecrName.FindStringSubmatch(name)
	if match == nil {
		return Ref{}, false
	}
	ref := Ref{
		Repo:   Repo{Account: match[1], Region: match[2], Name: match[3]},
		Tag:    match[4],
		Digest: match[5],
	}
	if ref.Digest != "" {
		ref.Tag = "" // in api:v1@sha256:... the digest decides what is pulled
	} else if ref.Tag == "" {
		ref.Tag = "latest"
	}
	return ref, true
}

// ParseContainer reads the image of a container: its name from the pod spec, and the digest
// that really runs from the image ID. The digest stays empty while the image is not pulled.
func ParseContainer(name, imageID string) (Ref, bool) {
	ref, found := ParseName(name)
	if !found {
		return Ref{}, false
	}
	// A node that holds the same image from two repositories may report the other one, whose
	// digest can differ. Then only the tag is known.
	if running, found := ParseName(imageID); found && running.Repo == ref.Repo && running.Digest != "" {
		ref.Digest = running.Digest
	}
	return ref, true
}

// Find returns the image a reference points at. The digest decides when there is one,
// because a tag may have moved to another image since.
func Find(ref Ref, held []Image) (Image, bool) {
	for _, image := range held {
		if ref.Digest != "" {
			if image.Digest == ref.Digest {
				return image, true
			}
			continue
		}
		for _, tag := range image.Tags {
			if tag == ref.Tag {
				return image, true
			}
		}
	}
	return Image{}, false
}

// String is the image without its registry: api:v1, or api@sha256:... when it has no tag.
func (r Ref) String() string {
	if r.Tag != "" {
		return r.Repo.Name + ":" + r.Tag
	}
	return r.Repo.Name + "@" + r.Digest
}
