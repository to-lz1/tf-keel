// Package report renders the drift fix results as a Markdown summary.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/example/tf-keel/internal/reason"
)

type Status int

const (
	Fixed Status = iota
	Skipped
)

// Result is the outcome for one drifted attribute.
type Result struct {
	Address   string
	Attribute string
	Code      string // value in .tf (plan "after")
	Actual    string // value in real infrastructure (plan "before")
	File      string
	Via       string // how the fix reaches the attribute, if not written in place
	Status    Status
	Reason    *reason.Reason // nil when fixed
}

// FormatValue renders a JSON-decoded value compactly for display.
func FormatValue(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// HasSkipped reports whether any result requires manual action.
func HasSkipped(results []Result) bool {
	for _, r := range results {
		if r.Status == Skipped {
			return true
		}
	}
	return false
}

// Render writes the Markdown summary. warnings are shown at the top so they
// remain visible when the output is used as a PR description.
func Render(w io.Writer, results []Result, warnings []string, dryRun bool) {
	var fixed, skipped []Result
	for _, r := range results {
		if r.Status == Fixed {
			fixed = append(fixed, r)
		} else {
			skipped = append(skipped, r)
		}
	}

	fmt.Fprintln(w, "## tf-keel Drift Report")
	fmt.Fprintln(w)
	if dryRun {
		fmt.Fprintln(w, "> **Dry-run**: no files were modified.")
		fmt.Fprintln(w)
	}
	for _, msg := range warnings {
		fmt.Fprintf(w, "> ⚠️ **Warning**: %s\n\n", strings.ReplaceAll(msg, "\n", " "))
	}
	if len(results) == 0 {
		fmt.Fprintln(w, "No drift detected in `update` resource changes. :tada:")
		return
	}

	fixedLabel := "Fixed"
	if dryRun {
		fixedLabel = "Fixable"
	}
	fmt.Fprintf(w, "- %s: **%d**\n- Skipped (manual action required): **%d**\n\n", fixedLabel, len(fixed), len(skipped))

	if len(fixed) > 0 {
		fmt.Fprintf(w, "### ✅ %s (%d)\n\n", fixedLabel, len(fixed))
		fmt.Fprintln(w, "| Resource | Attribute | Code (after) → Actual (before) | File |")
		fmt.Fprintln(w, "|---|---|---|---|")
		for _, r := range fixed {
			file := code(r.File)
			if r.Via != "" {
				file += " (" + cell(r.Via) + ")"
			}
			fmt.Fprintf(w, "| %s | %s | %s → %s | %s |\n",
				code(r.Address), code(r.Attribute), code(r.Code), code(r.Actual), file)
		}
		fmt.Fprintln(w)
	}

	if len(skipped) > 0 {
		fmt.Fprintf(w, "### ⚠️ Skipped (%d)\n\n", len(skipped))
		fmt.Fprintln(w, "| Resource | Attribute | Reason | Code (after) → Actual (before) |")
		fmt.Fprintln(w, "|---|---|---|---|")
		for _, r := range skipped {
			fmt.Fprintf(w, "| %s | %s | %s | %s → %s |\n",
				code(r.Address), code(r.Attribute), cell(r.Reason.Detail), code(r.Code), code(r.Actual))
		}
		fmt.Fprintln(w)
		renderReasonCounts(w, skipped)
	}
}

// renderReasonCounts summarizes skips by reason code, most frequent first.
// The codes are documented in README.md.
func renderReasonCounts(w io.Writer, skipped []Result) {
	counts := map[reason.Code]int{}
	for _, r := range skipped {
		counts[r.Reason.Code]++
	}
	codes := make([]reason.Code, 0, len(counts))
	for c := range counts {
		codes = append(codes, c)
	}
	sort.Slice(codes, func(i, j int) bool {
		if counts[codes[i]] != counts[codes[j]] {
			return counts[codes[i]] > counts[codes[j]]
		}
		return codes[i] < codes[j]
	})
	fmt.Fprintln(w, "#### Skipped by reason")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| Reason code | Count |")
	fmt.Fprintln(w, "|---|---|")
	for _, c := range codes {
		fmt.Fprintf(w, "| %s | %d |\n", code(string(c)), counts[c])
	}
	fmt.Fprintln(w)
}

const maxCellLen = 120

// cell makes a string safe for a single Markdown table cell.
func cell(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "|", `\|`).Replace(s)
	if r := []rune(s); len(r) > maxCellLen {
		s = string(r[:maxCellLen]) + "…"
	}
	return s
}

func code(s string) string {
	if s == "" {
		return "-"
	}
	return "`" + strings.ReplaceAll(cell(s), "`", "'") + "`"
}
