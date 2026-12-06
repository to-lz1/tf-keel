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

func TestModuleOutsideDir(t *testing.T) {
	base := t.TempDir()
	writeTree(t, base, map[string]string{
		"stacks/prod/main.tf": `module "network" {
  source = "../../modules/network"
}
`,
		"stacks/prod/.terraform/modules/modules.json": manifest("network", "../../modules/network", "../../modules/network"),
		"modules/network/main.tf":                     vpcModule,
	})
	planPath := writePlan(t, t.TempDir(), true,
		rc("module.network", "aws_vpc", "main", "update", kv{"enable_dns_hostnames": false}, kv{"enable_dns_hostnames": true}))

	code, out := runIn(t, "-plan", planPath, "-dir", filepath.Join(base, "stacks/prod"), "-dry-run")
	if code != exitOK || !strings.Contains(out, "+++ b/../../modules/network/main.tf") {
		t.Fatalf("exit = %d, want dry-run diff for the module outside -dir:\n%s", code, out)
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
			wantCode: exitSkipped, wantOut: `var.dns is also used in resource "aws_x" "y" (lifecycle block)`,
		},
		{
			name: "argument not set", root: "module \"network\" {\n  source = \"./modules/network\"\n}\n",
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: `var.dns is not set by module "network" (variable default)`,
		},
		{
			name: "argument is an expression", root: "module \"network\" {\n  source = \"./modules/network\"\n  dns    = var.root_dns\n}\n",
			changes:  []map[string]interface{}{drift("module.network")},
			wantCode: exitSkipped, wantOut: `argument dns of module "network": expression/variable reference (var.root_dns)`,
		},
		{
			name: "count module, all instances drifted alike",
			root: "module \"network\" {\n  source = \"./modules/network\"\n  count  = 2\n  dns    = true\n}\n",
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
			name: "same source, other call is unaffected",
			root: call + "\nmodule \"other\" {\n  source = \"./modules/network\"\n  dns    = true\n}\n",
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
