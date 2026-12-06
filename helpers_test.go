package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
