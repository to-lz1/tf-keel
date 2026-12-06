package main

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/example/tf-keel/internal/reason"
)

const (
	readmeStart = "<!-- reason-codes:start -->\n"
	readmeEnd   = "<!-- reason-codes:end -->"
)

// TestReadmeReasonCodes keeps the reason code table in README.md in sync
// with reason.All. Run with -update to regenerate it.
func TestReadmeReasonCodes(t *testing.T) {
	var table strings.Builder
	table.WriteString("| Code | Description |\n|---|---|\n")
	seen := map[reason.Code]bool{}
	for _, info := range reason.All {
		if seen[info.Code] {
			t.Errorf("duplicate code %s in reason.All", info.Code)
		}
		seen[info.Code] = true
		fmt.Fprintf(&table, "| `%s` | %s |\n", info.Code, info.Summary)
	}

	src, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := string(src)
	i, j := strings.Index(readme, readmeStart), strings.Index(readme, readmeEnd)
	if i < 0 || j < i {
		t.Fatal("README.md has no reason code markers")
	}
	i += len(readmeStart)
	if *update {
		if err := os.WriteFile("README.md", []byte(readme[:i]+table.String()+readme[j:]), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if got := readme[i:j]; got != table.String() {
		t.Errorf("README.md reason code table is out of date; run go test -run TestReadmeReasonCodes -update .\n--- got ---\n%s\n--- want ---\n%s", got, table.String())
	}
}
