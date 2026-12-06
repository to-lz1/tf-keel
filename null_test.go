package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNullLiteralInCode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		files    map[string]string
		change   map[string]interface{}
		wantCode int
		wantOut  string
		file     string
		wantInTF string
	}{
		{
			name:     "root attribute",
			files:    map[string]string{"main.tf": "resource \"a\" \"b\" {\n  description = null # keep\n}\n"},
			change:   rc("", "a", "b", "update", kv{"description": "set in console"}, kv{"description": nil}),
			wantCode: exitOK, file: "main.tf", wantInTF: `description = "set in console" # keep`,
		},
		{
			name:     "list value",
			files:    map[string]string{"main.tf": "resource \"a\" \"b\" {\n  ids = null\n}\n"},
			change:   rc("", "a", "b", "update", kv{"ids": []interface{}{"x", "y"}}, kv{"ids": nil}),
			wantCode: exitOK, file: "main.tf", wantInTF: `ids = ["x", "y"]`,
		},
		{
			name:     "inside a nested block",
			files:    map[string]string{"main.tf": "resource \"a\" \"b\" {\n  cfg {\n    mode = null\n  }\n}\n"},
			change:   rc("", "a", "b", "update", kv{"cfg": []interface{}{kv{"mode": "strict"}}}, kv{"cfg": []interface{}{kv{"mode": nil}}}),
			wantCode: exitOK, file: "main.tf", wantInTF: `mode = "strict"`,
		},
		{
			name: "module argument via var",
			files: map[string]string{
				"main.tf":                         "module \"m\" {\n  source = \"./modules/m\"\n  desc   = null\n}\n",
				"modules/m/main.tf":               "variable \"desc\" {\n  type = string\n}\n\nresource \"a\" \"b\" {\n  description = var.desc\n}\n",
				".terraform/modules/modules.json": manifest("m", "./modules/m", "modules/m"),
			},
			change:   rc("module.m", "a", "b", "update", kv{"description": "set in console"}, kv{"description": nil}),
			wantCode: exitOK, wantOut: `via var.desc of module "m"`, file: "main.tf", wantInTF: `desc   = "set in console"`,
		},
		{
			name:     "actual value is null",
			files:    map[string]string{"main.tf": "resource \"a\" \"b\" {\n  force_destroy = false\n}\n"},
			change:   rc("", "a", "b", "update", kv{"force_destroy": nil}, kv{"force_destroy": false}),
			wantCode: exitSkipped, wantOut: "actual value is null (removed outside Terraform, or not read back by the provider)",
			file: "main.tf", wantInTF: "force_destroy = false",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, tc.files)
			planPath := writePlan(t, t.TempDir(), true, tc.change)

			code, out := runIn(t, "-plan", planPath, "-dir", dir)
			if code != tc.wantCode || !strings.Contains(out, tc.wantOut) {
				t.Fatalf("exit = %d (want %d), output missing %q:\n%s", code, tc.wantCode, tc.wantOut, out)
			}
			if got := readFile(t, filepath.Join(dir, tc.file)); !strings.Contains(got, tc.wantInTF) {
				t.Errorf("%s missing %q:\n%s", tc.file, tc.wantInTF, got)
			}
		})
	}
}
