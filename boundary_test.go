package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These cases need a .git directory or symlinks, which testdata/cases
// archives cannot carry.

func TestModuleWriteBoundary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		gitDirs  []string // where to create .git (relative to base)
		gitFile  string   // a .git file (submodule) to create
		wantCode int
		wantOut  string
	}{
		{name: "outside -dir, inside the repository", gitDirs: []string{"."}, wantCode: exitOK, wantOut: "+++ b/../../modules/network/main.tf"},
		{name: "outside the repository", gitDirs: []string{"stacks/prod"}, wantCode: exitSkipped, wantOut: "outside the git repository of -dir"},
		{name: "inside a submodule", gitDirs: []string{"."}, gitFile: "modules/.git", wantCode: exitSkipped, wantOut: "outside the git repository of -dir"},
		{name: "no repository", wantCode: exitSkipped, wantOut: "outside -dir and -dir is not in a git repository"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			files := map[string]string{
				"stacks/prod/main.tf": `module "network" {
  source = "../../modules/network"
}
`,
				"stacks/prod/.terraform/modules/modules.json": manifest("network", "../../modules/network", "../../modules/network"),
				"modules/network/main.tf":                     vpcModule,
			}
			if tc.gitFile != "" {
				files[tc.gitFile] = "gitdir: ../.git/modules/modules\n"
			}
			writeTree(t, base, files)
			for _, d := range tc.gitDirs {
				if err := os.MkdirAll(filepath.Join(base, d, ".git"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			planPath := writePlan(t, t.TempDir(), true,
				rc("module.network", "aws_vpc", "main", "update", kv{"enable_dns_hostnames": false}, kv{"enable_dns_hostnames": true}))

			code, out := runIn(t, "-plan", planPath, "-dir", filepath.Join(base, "stacks/prod"), "-dry-run")
			if code != tc.wantCode || !strings.Contains(out, tc.wantOut) {
				t.Fatalf("exit = %d (want %d), output missing %q:\n%s", code, tc.wantCode, tc.wantOut, out)
			}
		})
	}
}

func TestSymlinkedFileIsNotWritten(t *testing.T) {
	for _, tc := range []struct {
		name, link string
		files      map[string]string
		changes    []map[string]interface{}
	}{
		{
			name: "root resource", link: "main.tf",
			files:   map[string]string{"shared/main.tf": "resource \"a\" \"b\" {\n  x = 1\n}\n"},
			changes: []map[string]interface{}{rc("", "a", "b", "update", kv{"x": 2}, kv{"x": 1})},
		},
		{
			name: "module resource", link: "modules/network/main.tf",
			files: map[string]string{
				"main.tf":                         "module \"network\" {\n  source = \"./modules/network\"\n}\n",
				".terraform/modules/modules.json": manifest("network", "./modules/network", "modules/network"),
				"shared/main.tf":                  vpcModule,
			},
			changes: []map[string]interface{}{rc("module.network", "aws_vpc", "main", "update", kv{"enable_dns_hostnames": false}, kv{"enable_dns_hostnames": true})},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, tc.files)
			link := filepath.Join(dir, tc.link)
			os.MkdirAll(filepath.Dir(link), 0o755)
			target, _ := filepath.Rel(filepath.Dir(link), filepath.Join(dir, "shared/main.tf"))
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			before := readFile(t, link)
			planPath := writePlan(t, t.TempDir(), true, tc.changes...)

			code, out := runIn(t, "-plan", planPath, "-dir", dir)
			if code != exitSkipped || !strings.Contains(out, "file is a symlink") {
				t.Fatalf("exit = %d, want skip for symlink:\n%s", code, out)
			}
			if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("symlink was replaced")
			}
			if readFile(t, link) != before {
				t.Errorf("symlink target was modified")
			}
		})
	}
}
