package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Report and diff paths do not depend on how -dir is given: they are
// relative to the git repository (as in the PR), or to -dir without one.
func TestDisplayPaths(t *testing.T) {
	setup := func(t *testing.T, git bool) (base, planPath string) {
		base = t.TempDir()
		writeTree(t, base, map[string]string{
			"stacks/prod/main.tf":                         "resource \"a\" \"b\" {\n  x = 1\n}\n\nmodule \"network\" {\n  source = \"../../modules/network\"\n}\n",
			"stacks/prod/.terraform/modules/modules.json": manifest("network", "../../modules/network", "../../modules/network"),
			"modules/network/main.tf":                     vpcModule,
		})
		if git {
			if err := os.Mkdir(filepath.Join(base, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		planPath = writePlan(t, t.TempDir(), true,
			rc("", "a", "b", "update", kv{"x": 2}, kv{"x": 1}),
			rc("module.network", "aws_vpc", "main", "update", kv{"enable_dns_hostnames": false}, kv{"enable_dns_hostnames": true}))
		return base, planPath
	}
	check := func(t *testing.T, out, base string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("output missing %q:\n%s", w, out)
			}
		}
		if real, _ := filepath.EvalSymlinks(base); strings.Contains(out, base) || strings.Contains(out, real) {
			t.Errorf("output contains the absolute path %s:\n%s", base, out)
		}
	}
	inRepo := []string{
		"| `stacks/prod/main.tf` |", "| `modules/network/main.tf` |",
		"+++ b/stacks/prod/main.tf", "+++ b/modules/network/main.tf",
	}

	t.Run("absolute -dir in a repository", func(t *testing.T) {
		base, planPath := setup(t, true)
		_, out := runIn(t, "-plan", planPath, "-dir", filepath.Join(base, "stacks/prod"), "-dry-run")
		check(t, out, base, inRepo...)
	})
	t.Run("relative -dir in a repository", func(t *testing.T) {
		base, planPath := setup(t, true)
		t.Chdir(filepath.Join(base, "stacks"))
		_, out := runIn(t, "-plan", planPath, "-dir", "prod", "-dry-run")
		check(t, out, base, inRepo...)
	})
	t.Run("absolute -dir without a repository", func(t *testing.T) {
		base := t.TempDir()
		writeTree(t, base, map[string]string{"main.tf": "resource \"a\" \"b\" {\n  x = 1\n}\n"})
		planPath := writePlan(t, t.TempDir(), true, rc("", "a", "b", "update", kv{"x": 2}, kv{"x": 1}))
		_, out := runIn(t, "-plan", planPath, "-dir", base, "-dry-run")
		check(t, out, base, "| `main.tf` |", "+++ b/main.tf")
	})
}
