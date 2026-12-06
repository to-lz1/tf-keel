package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func copySample(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src, err := os.ReadFile("examples/sample.tf")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.tf"), src, 0o640); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunRewritesSample(t *testing.T) {
	dir := copySample(t)
	var out, errOut bytes.Buffer
	code := run([]string{"-plan", "examples/sample_plan.json", "-dir", dir}, &out, &errOut)
	if code != exitSkipped {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, exitSkipped, errOut.String())
	}

	got, _ := os.ReadFile(filepath.Join(dir, "sample.tf"))
	for _, want := range []string{
		`instance_type = "t3.small" # drifted to t3.small in console`,
		`vpc_security_group_ids = ["sg-0111", "sg-0222"]`,
		`"kubernetes.io/role" = "web"`,
		`force_destroy = true`,
		`volume_size = 16`,
		`allocated_storage = 50`,
		`ami           = var.ami_id # expression: will be skipped`,
		`password          = "change-me"`,
		`# Web server. Instance size is managed here.`,
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("rewritten file missing %q\n%s", want, got)
		}
	}
	if info, _ := os.Stat(filepath.Join(dir, "sample.tf")); info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want 0640", info.Mode().Perm())
	}
	if strings.Contains(out.String(), "rotated-secret") {
		t.Error("sensitive value leaked into report")
	}
}

func TestRunDryRunDoesNotWrite(t *testing.T) {
	dir := copySample(t)
	before, _ := os.ReadFile(filepath.Join(dir, "sample.tf"))
	var out, errOut bytes.Buffer
	code := run([]string{"-plan", "examples/sample_plan.json", "-dir", dir, "-dry-run"}, &out, &errOut)
	if code != exitSkipped {
		t.Fatalf("exit = %d, want %d", code, exitSkipped)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "sample.tf"))
	if !bytes.Equal(before, after) {
		t.Error("dry-run modified the file")
	}
	if !strings.Contains(out.String(), `+  instance_type = "t3.small"`) {
		t.Errorf("dry-run output missing diff:\n%s", out.String())
	}
}

func TestRunExitCodes(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tfDir := filepath.Join(dir, "tf")
	os.Mkdir(tfDir, 0o755)
	os.WriteFile(filepath.Join(tfDir, "main.tf"), []byte("resource \"a\" \"b\" {\n  x = 1\n}\n"), 0o644)

	allFixed := write("fixed.json", `{"format_version":"1.2","resource_changes":[
	  {"address":"a.b","mode":"managed","type":"a","name":"b",
	   "change":{"actions":["update"],"before":{"x":2},"after":{"x":1},"after_unknown":{}}}]}`)
	noDrift := write("nodrift.json", `{"format_version":"1.2","resource_changes":[]}`)
	broken := write("broken.json", `{not json`)
	notPlan := write("notplan.json", `{"values":{}}`)

	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"all fixed", []string{"-plan", allFixed, "-dir", tfDir}, exitOK},
		{"no drift", []string{"-plan", noDrift, "-dir", tfDir}, exitOK},
		{"broken json", []string{"-plan", broken, "-dir", tfDir}, exitError},
		{"not a plan", []string{"-plan", notPlan, "-dir", tfDir}, exitError},
		{"missing plan flag", []string{"-dir", tfDir}, exitError},
		{"missing plan file", []string{"-plan", filepath.Join(dir, "nope.json")}, exitError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if got := run(tc.args, &out, &errOut); got != tc.want {
				t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", got, tc.want, out.String(), errOut.String())
			}
		})
	}

	got, _ := os.ReadFile(filepath.Join(tfDir, "main.tf"))
	if !strings.Contains(string(got), "x = 2") {
		t.Errorf("expected x = 2, got:\n%s", got)
	}
}
