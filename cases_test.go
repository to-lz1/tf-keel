package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/txtar"
)

var update = flag.Bool("update", false, "rewrite the want sections of testdata/cases/**/*.txtar from the actual results")

// TestCases runs every testdata/cases/<group>/<name>.txtar end to end.
// Each archive looks like:
//
//	<description>
//	args: -dry-run            (optional extra flags)
//	exit: 2
//	-- main.tf --             (input files, written under -dir)
//	-- plan.json --           (the plan passed with -plan)
//	-- want/report.md --      (expected stdout)
//	-- want/main.tf --        (expected content of each file tf-keel changes)
//
// Input files without a want/ section must stay unchanged. Run
// `go test -run TestCases -update` to regenerate the want sections.
func TestCases(t *testing.T) {
	paths, err := filepath.Glob("testdata/cases/*/*.txtar")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no test cases found")
	}
	for _, p := range paths {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(p), "testdata/cases/"), ".txtar")
		t.Run(name, func(t *testing.T) { runCase(t, p) })
	}
}

type testCase struct {
	desc     []string
	args     []string
	exit     int
	inputs   []txtar.File // in archive order
	want     map[string][]byte
	wantSeen []string // want/ names in archive order
}

func parseCase(t *testing.T, ar *txtar.Archive) testCase {
	t.Helper()
	c := testCase{want: map[string][]byte{}}
	for _, line := range strings.Split(strings.TrimRight(string(ar.Comment), "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "args:"):
			c.args = strings.Fields(strings.TrimPrefix(line, "args:"))
		case strings.HasPrefix(line, "exit:"):
			n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "exit:")))
			if err != nil {
				t.Fatalf("bad exit line %q", line)
			}
			c.exit = n
		default:
			c.desc = append(c.desc, line)
		}
	}
	hasPlan := false
	for _, f := range ar.Files {
		if name, ok := strings.CutPrefix(f.Name, "want/"); ok {
			c.want[name] = f.Data
			c.wantSeen = append(c.wantSeen, name)
			continue
		}
		hasPlan = hasPlan || f.Name == "plan.json"
		c.inputs = append(c.inputs, f)
	}
	if !hasPlan {
		t.Fatal("case has no plan.json")
	}
	return c
}

func runCase(t *testing.T, path string) {
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	ar, err := txtar.ParseFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	c := parseCase(t, ar)

	dir := t.TempDir()
	for _, f := range c.inputs {
		p := filepath.Join(dir, filepath.FromSlash(f.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Relative paths keep the report independent of the temp directory.
	t.Chdir(dir)

	var out, errOut bytes.Buffer
	code := run(append([]string{"-plan", "plan.json", "-dir", "."}, c.args...), &out, &errOut)
	if errOut.Len() > 0 {
		t.Logf("stderr: %s", errOut.String())
	}
	got := map[string][]byte{"report.md": out.Bytes()}
	for _, f := range c.inputs {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Name)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, f.Data) {
			got[f.Name] = b
		}
	}

	if *update {
		writeCase(t, abs, c, code, got)
		return
	}
	if code != c.exit {
		t.Errorf("exit = %d, want %d", code, c.exit)
	}
	for name, b := range got {
		want, ok := c.want[name]
		if !ok {
			t.Errorf("%s changed unexpectedly:\n%s", name, b)
			continue
		}
		if !bytes.Equal(b, want) {
			t.Errorf("%s mismatch\n--- got ---\n%s\n--- want ---\n%s", name, b, want)
		}
	}
	for name := range c.want {
		if _, ok := got[name]; !ok {
			t.Errorf("want/%s given, but %s did not change", name, name)
		}
	}
}

func writeCase(t *testing.T, path string, c testCase, code int, got map[string][]byte) {
	t.Helper()
	var comment strings.Builder
	for _, line := range c.desc {
		fmt.Fprintln(&comment, line)
	}
	if len(c.args) > 0 {
		fmt.Fprintf(&comment, "args: %s\n", strings.Join(c.args, " "))
	}
	fmt.Fprintf(&comment, "exit: %d\n", code)

	ar := &txtar.Archive{Comment: []byte(comment.String()), Files: c.inputs}
	names := make([]string, 0, len(got))
	for name := range got {
		if name != "report.md" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range append([]string{"report.md"}, names...) {
		ar.Files = append(ar.Files, txtar.File{Name: "want/" + name, Data: got[name]})
	}
	if err := os.WriteFile(path, txtar.Format(ar), 0o644); err != nil {
		t.Fatal(err)
	}
}
