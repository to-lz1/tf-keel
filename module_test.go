package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTree creates files (path relative to root -> content) under root.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// manifest renders .terraform/modules/modules.json; pairs are key, source, dir.
func manifest(pairs ...string) string {
	type entry struct{ Key, Source, Dir string }
	mods := []entry{{"", "", "."}}
	for i := 0; i+2 < len(pairs); i += 3 {
		mods = append(mods, entry{pairs[i], pairs[i+1], pairs[i+2]})
	}
	b, _ := json.Marshal(map[string]interface{}{"Modules": mods})
	return string(b)
}

// rc renders one resource_changes entry.
func rc(moduleAddr, typ, name, action string, before, after map[string]interface{}) map[string]interface{} {
	addr := typ + "." + name
	if moduleAddr != "" {
		addr = moduleAddr + "." + addr
	}
	return map[string]interface{}{
		"address": addr, "module_address": moduleAddr, "mode": "managed", "type": typ, "name": name,
		"change": map[string]interface{}{"actions": []string{action}, "before": before, "after": after, "after_unknown": map[string]interface{}{}},
	}
}

func writePlan(t *testing.T, dir string, complete bool, changes ...map[string]interface{}) string {
	t.Helper()
	b, err := json.Marshal(map[string]interface{}{"format_version": "1.2", "complete": complete, "resource_changes": changes})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

type kv = map[string]interface{}

const vpcModule = `resource "aws_vpc" "main" {
  cidr_block           = "10.0.0.0/16"
  enable_dns_hostnames = true
}
`

func runIn(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	if errOut.Len() > 0 {
		t.Logf("stderr: %s", errOut.String())
	}
	return code, out.String()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestModuleLiteral(t *testing.T) {
	drift := func(addr string) map[string]interface{} {
		return rc(addr, "aws_vpc", "main", "update", kv{"enable_dns_hostnames": false}, kv{"enable_dns_hostnames": true})
	}
	noop := func(addr string, v bool) map[string]interface{} {
		return rc(addr, "aws_vpc", "main", "no-op", kv{"enable_dns_hostnames": v}, kv{"enable_dns_hostnames": v})
	}
	single := `module "network" {
  source = "./modules/network"
}
`
	shared := `module "a" {
  source = "./modules/network"
}

module "b" {
  source = "./modules/network"
}
`
	forEach := `module "net" {
  source   = "./modules/network"
  for_each = toset(["x", "y"])
}
`

	for _, tc := range []struct {
		name       string
		root       string
		modJSON    string
		incomplete bool
		changes    []map[string]interface{}
		wantCode   int
		wantFixed  bool
		wantOut    string
	}{
		{
			name: "single instance", root: single,
			modJSON:  manifest("network", "./modules/network", "modules/network"),
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitOK, wantFixed: true, wantOut: "modules/network/main.tf",
		},
		{
			name: "shared by two calls, all drifted alike", root: shared,
			modJSON:  manifest("a", "./modules/network", "modules/network", "b", "./modules/network", "modules/network"),
			changes:  []map[string]interface{}{drift("module.a"), drift("module.b")},
			wantCode: exitOK, wantFixed: true,
		},
		{
			name: "shared by two calls, one without drift", root: shared,
			modJSON:  manifest("a", "./modules/network", "modules/network", "b", "./modules/network", "modules/network"),
			changes:  []map[string]interface{}{drift("module.a"), noop("module.b", true)},
			wantCode: exitSkipped, wantOut: "actual enable_dns_hostnames differs on module.b.aws_vpc.main",
		},
		{
			name: "for_each module, all instances drifted alike", root: forEach,
			modJSON:  manifest("net", "./modules/network", "modules/network"),
			changes:  []map[string]interface{}{drift(`module.net["x"]`), drift(`module.net["y"]`)},
			wantCode: exitOK, wantFixed: true,
		},
		{
			name: "for_each module, instance being deleted is ignored", root: forEach,
			modJSON: manifest("net", "./modules/network", "modules/network"),
			changes: []map[string]interface{}{drift(`module.net["x"]`),
				rc(`module.net["old"]`, "aws_vpc", "main", "delete", kv{"enable_dns_hostnames": true}, nil)},
			wantCode: exitOK, wantFixed: true,
		},
		{
			name: "incomplete plan", root: single, incomplete: true,
			modJSON:  manifest("network", "./modules/network", "modules/network"),
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: "plan is incomplete",
		},
		{
			name: "remote module", root: `module "network" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.0.0"
}
`,
			modJSON:  manifest("network", "registry.terraform.io/terraform-aws-modules/vpc/aws", ".terraform/modules/network"),
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: "non-local module module.network",
		},
		{
			name: "stale modules.json", root: `module "network" {
  source = "./modules/other"
}
`,
			modJSON:  manifest("network", "./modules/network", "modules/network"),
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: "modules.json is out of date for module.network",
		},
		{
			name: "modules.json missing", root: single,
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: "> ⚠️ **Warning**: `",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"main.tf": tc.root, "modules/network/main.tf": vpcModule}
			if tc.modJSON != "" {
				files[".terraform/modules/modules.json"] = tc.modJSON
			}
			writeTree(t, dir, files)
			planPath := writePlan(t, t.TempDir(), !tc.incomplete, tc.changes...)

			code, out := runIn(t, "-plan", planPath, "-dir", dir)
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d\n%s", code, tc.wantCode, out)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Errorf("output missing %q:\n%s", tc.wantOut, out)
			}
			got := readFile(t, filepath.Join(dir, "modules/network/main.tf"))
			if fixed := strings.Contains(got, "enable_dns_hostnames = false"); fixed != tc.wantFixed {
				t.Errorf("fixed = %v, want %v:\n%s", fixed, tc.wantFixed, got)
			}
		})
	}
}

func TestModuleMissingManifestWarnsOnlyForModules(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"main.tf": "resource \"a\" \"b\" {\n  x = 1\n}\n"})
	planPath := writePlan(t, t.TempDir(), true, rc("", "a", "b", "update", kv{"x": 2}, kv{"x": 1}))
	code, out := runIn(t, "-plan", planPath, "-dir", dir)
	if code != exitOK || strings.Contains(out, "Warning") {
		t.Fatalf("exit = %d, unexpected warning:\n%s", code, out)
	}
}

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

func TestModuleVariable(t *testing.T) {
	const varModule = `variable "dns" {
  type = bool

  validation {
    condition     = var.dns != null
    error_message = "required"
  }
}

resource "aws_vpc" "main" {
  cidr_block           = "10.0.0.0/16"
  enable_dns_hostnames = var.dns
}
`
	const call = `module "network" {
  source = "./modules/network"
  dns    = true # keep comments
}
`
	drift := func(addr string) map[string]interface{} {
		return rc(addr, "aws_vpc", "main", "update", kv{"enable_dns_hostnames": false}, kv{"enable_dns_hostnames": true})
	}

	for _, tc := range []struct {
		name      string
		root      string
		extra     string // appended to the module code
		modJSON   string
		changes   []map[string]interface{}
		wantCode  int
		wantFixed bool
		wantOut   string
	}{
		{
			name: "literal argument", root: call,
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitOK, wantFixed: true, wantOut: `via var.dns of module "network"`,
		},
		{
			name: "every direct use agrees", root: call,
			extra: "resource \"aws_vpc\" \"other\" {\n  enable_dns_support = var.dns\n}\n",
			changes: []map[string]interface{}{drift("module.network"),
				rc("module.network", "aws_vpc", "other", "no-op", kv{"enable_dns_support": false}, kv{"enable_dns_support": false})},
			wantCode: exitOK, wantFixed: true,
		},
		{
			name: "another direct use disagrees", root: call,
			extra: "resource \"aws_vpc\" \"other\" {\n  enable_dns_support = var.dns\n}\n",
			changes: []map[string]interface{}{drift("module.network"),
				rc("module.network", "aws_vpc", "other", "no-op", kv{"enable_dns_support": true}, kv{"enable_dns_support": true})},
			wantCode: exitSkipped, wantOut: "actual enable_dns_support differs on module.network.aws_vpc.other",
		},
		{
			name: "used in an output", root: call,
			extra:    "output \"dns\" {\n  value = var.dns\n}\n",
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: `var.dns is also used in output "dns" (value)`,
		},
		{
			name: "used in a nested block", root: call,
			extra:    "resource \"aws_x\" \"y\" {\n  lifecycle {\n    prevent_destroy = var.dns\n  }\n}\n",
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: `var.dns is also used in resource "aws_x" "y" (lifecycle.prevent_destroy)`,
		},
		{
			name: "used in a single nested block, all agree", root: call,
			extra: "resource \"aws_instance\" \"i\" {\n  metadata_options {\n    http_endpoint = var.dns\n  }\n}\n",
			changes: []map[string]interface{}{drift("module.network"),
				rc("module.network", "aws_instance", "i", "no-op",
					kv{"metadata_options": []interface{}{kv{"http_endpoint": false}}}, kv{"metadata_options": []interface{}{kv{"http_endpoint": false}}})},
			wantCode: exitOK, wantFixed: true,
		},
		{
			name: "used in a single nested block, disagrees", root: call,
			extra: "resource \"aws_instance\" \"i\" {\n  metadata_options {\n    http_endpoint = var.dns\n  }\n}\n",
			changes: []map[string]interface{}{drift("module.network"),
				rc("module.network", "aws_instance", "i", "no-op",
					kv{"metadata_options": []interface{}{kv{"http_endpoint": true}}}, kv{"metadata_options": []interface{}{kv{"http_endpoint": true}}})},
			wantCode: exitSkipped, wantOut: "actual metadata_options.http_endpoint differs on module.network.aws_instance.i",
		},
		{
			name: "used in repeated nested blocks", root: call,
			extra:    "resource \"aws_x\" \"y\" {\n  rule {\n    on = var.dns\n  }\n  rule {\n    on = true\n  }\n}\n",
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: `var.dns is also used in resource "aws_x" "y" (rule.on)`,
		},
		{
			name: "argument is an expression", root: "module \"network\" {\n  source = \"./modules/network\"\n  dns    = var.root_dns\n}\n",
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: `argument dns of module "network": expression/variable reference (var.root_dns)`,
		},
		{
			name:     "count module, all instances drifted alike",
			root:     "module \"network\" {\n  source = \"./modules/network\"\n  count  = 2\n  dns    = true\n}\n",
			changes:  []map[string]interface{}{drift("module.network[0]"), drift("module.network[1]")},
			wantCode: exitOK, wantFixed: true,
		},
		{
			name: "count module, one instance without drift",
			root: "module \"network\" {\n  source = \"./modules/network\"\n  count  = 2\n  dns    = true\n}\n",
			changes: []map[string]interface{}{drift("module.network[0]"),
				rc("module.network[1]", "aws_vpc", "main", "no-op", kv{"enable_dns_hostnames": true}, kv{"enable_dns_hostnames": true})},
			wantCode: exitSkipped, wantOut: "differs on module.network[1].aws_vpc.main",
		},
		{
			name:    "same source, other call is unaffected",
			root:    call + "\nmodule \"other\" {\n  source = \"./modules/network\"\n  dns    = true\n}\n",
			modJSON: manifest("network", "./modules/network", "modules/network", "other", "./modules/network", "modules/network"),
			changes: []map[string]interface{}{drift("module.network"),
				rc("module.other", "aws_vpc", "main", "no-op", kv{"enable_dns_hostnames": true}, kv{"enable_dns_hostnames": true})},
			wantCode: exitOK, wantFixed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.modJSON == "" {
				tc.modJSON = manifest("network", "./modules/network", "modules/network")
			}
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{
				"main.tf":                         tc.root,
				"modules/network/main.tf":         varModule + tc.extra,
				".terraform/modules/modules.json": tc.modJSON,
			})
			planPath := writePlan(t, t.TempDir(), true, tc.changes...)

			code, out := runIn(t, "-plan", planPath, "-dir", dir)
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d\n%s", code, tc.wantCode, out)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Errorf("output missing %q:\n%s", tc.wantOut, out)
			}
			got := readFile(t, filepath.Join(dir, "main.tf"))
			if fixed := strings.Contains(got, "dns    = false"); fixed != tc.wantFixed {
				t.Errorf("fixed = %v, want %v:\n%s", fixed, tc.wantFixed, got)
			}
			if tc.wantFixed && !strings.Contains(got, "# keep comments") && strings.Contains(tc.root, "# keep comments") {
				t.Errorf("comment lost:\n%s", got)
			}
			if mod := readFile(t, filepath.Join(dir, "modules/network/main.tf")); mod != varModule+tc.extra {
				t.Errorf("module code must not change:\n%s", mod)
			}
		})
	}
}

func TestModuleArgumentAdded(t *testing.T) {
	for _, tc := range []struct {
		name, varBlock string
		actual         interface{}
		wantCode       int
		wantOut        string
		wantInTF       string
	}{
		{
			name: "default in effect", varBlock: "variable \"evict\" {\n  type    = number\n  default = 5\n}\n",
			actual: 10, wantCode: exitOK, wantOut: `via var.evict of module "m", argument added`, wantInTF: "evict  = 10",
		},
		{
			name: "untyped variable", varBlock: "variable \"evict\" {\n  default = 5\n}\n",
			actual: 10, wantCode: exitOK, wantInTF: "evict  = 10",
		},
		{
			name: "converts like Terraform", varBlock: "variable \"evict\" {\n  type    = string\n  default = \"5\"\n}\n",
			actual: 10, wantCode: exitOK, wantInTF: "evict  = 10",
		},
		{
			name: "type mismatch", varBlock: "variable \"evict\" {\n  type    = list(string)\n  default = []\n}\n",
			actual: 10, wantCode: exitSkipped, wantOut: "actual value does not match type of var.evict (list(string))",
		},
		{
			name: "complex value", varBlock: "variable \"evict\" {\n  default = null\n}\n",
			actual: []interface{}{kv{"a": 1}}, wantCode: exitSkipped, wantOut: "actual value is a nested/complex structure",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{
				"main.tf":                         "module \"m\" {\n  source = \"./modules/m\"\n}\n",
				"modules/m/main.tf":               tc.varBlock + "\nresource \"a\" \"b\" {\n  evict = var.evict\n}\n",
				".terraform/modules/modules.json": manifest("m", "./modules/m", "modules/m"),
			})
			planPath := writePlan(t, t.TempDir(), true, rc("module.m", "a", "b", "update", kv{"evict": tc.actual}, kv{"evict": 5}))

			code, out := runIn(t, "-plan", planPath, "-dir", dir)
			if code != tc.wantCode || !strings.Contains(out, tc.wantOut) {
				t.Fatalf("exit = %d (want %d), output missing %q:\n%s", code, tc.wantCode, tc.wantOut, out)
			}
			got := readFile(t, filepath.Join(dir, "main.tf"))
			if tc.wantInTF != "" && !strings.Contains(got, tc.wantInTF) {
				t.Errorf("main.tf missing %q:\n%s", tc.wantInTF, got)
			}
			if tc.wantCode != exitOK && strings.Contains(got, "evict") {
				t.Errorf("argument must not be added:\n%s", got)
			}
		})
	}
}

func TestModuleArgumentAddedForCountModule(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"main.tf":                         "module \"m\" {\n  source = \"./modules/m\"\n  count  = 2\n}\n",
		"modules/m/main.tf":               "variable \"evict\" {\n  type    = number\n  default = 5\n}\n\nresource \"a\" \"b\" {\n  evict = var.evict\n}\n",
		".terraform/modules/modules.json": manifest("m", "./modules/m", "modules/m"),
	})
	drift := func(addr string) map[string]interface{} {
		return rc(addr, "a", "b", "update", kv{"evict": 10}, kv{"evict": 5})
	}
	planPath := writePlan(t, t.TempDir(), true, drift("module.m[0]"), drift("module.m[1]"))

	code, out := runIn(t, "-plan", planPath, "-dir", dir)
	if code != exitOK || strings.Count(out, `via var.evict of module "m", argument added`) != 2 {
		t.Fatalf("exit = %d, want both instances reported as argument added:\n%s", code, out)
	}
	if got := readFile(t, filepath.Join(dir, "main.tf")); strings.Count(got, "evict") != 1 {
		t.Errorf("argument must be added once:\n%s", got)
	}
}
