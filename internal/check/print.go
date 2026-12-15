package check

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/aws/smithy-go"

	"github.com/iasonS/ecr-keeper/internal/images"
)

// Print writes every image that ECR does not keep as a table, then the repositories that were
// skipped or could not be checked, and a summary line. Old versions are only counted, unless
// withOldVersions lists them too.
func (r Report) Print(out io.Writer, withOldVersions bool) {
	var shown []Finding
	lost := 0
	for _, finding := range r.Findings {
		if finding.Status == Kept {
			continue
		}
		lost++
		if finding.AtRisk() || withOldVersions {
			shown = append(shown, finding)
		}
	}

	if len(shown) > 0 {
		printTable(out, shown)
	}
	if len(r.Skipped) > 0 {
		fmt.Fprintf(out, "skipped %d repositories of %s, which this AWS identity may not read\n",
			len(r.Skipped), strings.Join(accounts(r.Skipped), ", "))
	}
	for _, group := range groupFailures(r.Failures) {
		fmt.Fprintf(out, "could not check %s in full: %s\n", firstAndMore(group.repositories), group.reason)
	}
	fmt.Fprintf(out, "%d images in %d repositories: %d at risk, %d old versions lost or about to be, %d kept\n",
		len(r.Findings), r.Repositories, r.AtRisk(), lost-r.AtRisk(), len(r.Findings)-lost)
}

func printTable(out io.Writer, findings []Finding) {
	table := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(table, "NEED\tIMAGE\tWHAT HAPPENS\tUSED BY")
	for _, finding := range findings {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", finding.Need, finding.Image(), finding.Outcome(), firstAndMore(finding.UsedBy))
	}
	_ = table.Flush() // nothing useful to do when the terminal is gone
	fmt.Fprintln(out)
}

// Image is the image's name with its tag and the start of its digest, as far as they are known.
func (f Finding) Image() string {
	name := f.Ref.Repo.Name
	if f.Ref.Tag != "" {
		name += ":" + f.Ref.Tag
	}
	if f.Ref.Digest == "" {
		return name
	}
	hex := strings.TrimPrefix(f.Ref.Digest, "sha256:")
	return name + " (" + hex[:min(12, len(hex))] + ")"
}

// Outcome says in words what happens to the image.
func (f Finding) Outcome() string {
	var text string
	switch f.Status {
	case Kept:
		text = "kept"
	case Gone:
		text = "not in ECR"
	case Archived:
		text = "in the archive, cannot be pulled"
	case Expires:
		text = fmt.Sprintf("deleted within a day by rule %d", f.Rule)
	case Archives:
		text = fmt.Sprintf("archived within a day by rule %d", f.Rule)
	}
	if f.TagMoved {
		text += "; a restart pulls another image, the tag moved"
	}
	return text
}

func firstAndMore(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return fmt.Sprintf("%s and %d more", names[0], len(names)-1)
}

func accounts(repos []images.Repo) []string {
	var found []string
	for _, repo := range repos {
		if name := "account " + repo.Account; !slices.Contains(found, name) {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	return found
}

type failureGroup struct {
	code         string
	reason       string
	repositories []string
}

// groupFailures puts the failures with the same AWS error code together, because a missing
// permission fails every repository the same way. The first one gives the reason.
func groupFailures(failures []Failure) []failureGroup {
	var groups []failureGroup
	for _, failure := range failures {
		code, reason := failure.Err.Error(), failure.Err.Error()
		if answer, found := errors.AsType[smithy.APIError](failure.Err); found {
			code, reason = answer.ErrorCode(), answer.ErrorCode()+": "+answer.ErrorMessage()
		}
		at := slices.IndexFunc(groups, func(group failureGroup) bool { return group.code == code })
		if at < 0 {
			groups = append(groups, failureGroup{code: code, reason: reason})
			at = len(groups) - 1
		}
		groups[at].repositories = append(groups[at].repositories, failure.Repo.Name)
	}
	return groups
}
