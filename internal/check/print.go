package check

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// Print writes every image that ECR does not keep as a table, then the repositories that could
// not be checked and a summary line.
func (r Report) Print(out io.Writer) {
	var lost []Finding
	for _, finding := range r.Findings {
		if finding.Status != Kept {
			lost = append(lost, finding)
		}
	}

	if len(lost) > 0 {
		printTable(out, lost)
	}
	for _, failure := range r.Failures {
		fmt.Fprintf(out, "could not check %s in full: %v\n", failure.Repo.Name, failure.Err)
	}
	fmt.Fprintf(out, "%d images in %d repositories: %d at risk, %d old versions without their image, %d kept\n",
		len(r.Findings), r.Repositories, r.AtRisk(), len(lost)-r.AtRisk(), len(r.Findings)-len(lost))
}

func printTable(out io.Writer, findings []Finding) {
	table := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(table, "NEED\tIMAGE\tWHAT HAPPENS\tUSED BY")
	for _, finding := range findings {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", finding.Need, finding.Image(), finding.Outcome(), usedBy(finding.UsedBy))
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

func usedBy(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return fmt.Sprintf("%s and %d more", names[0], len(names)-1)
}
