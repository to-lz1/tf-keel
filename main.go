// tf-keel rewrites literal attribute values in .tf files so that the code
// matches the real infrastructure, based on `terraform show -json` output.
//
// It intentionally does nothing else: running terraform plan, terraform fmt,
// committing and opening PRs are left to the surrounding CI pipeline.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/example/tf-keel/internal/diff"
	"github.com/example/tf-keel/internal/plan"
	"github.com/example/tf-keel/internal/report"
	"github.com/example/tf-keel/internal/rewriter"
)

const (
	exitOK      = 0 // no drift, or every drift fixed
	exitError   = 1 // runtime error (parse / IO)
	exitSkipped = 2 // at least one drift needs manual action
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("tf-keel", flag.ContinueOnError)
	fset.SetOutput(stderr)
	planPath := fset.String("plan", "", "path to plan JSON produced by `terraform show -json` (required)")
	dir := fset.String("dir", ".", "directory containing the target .tf files")
	dryRun := fset.Bool("dry-run", false, "print the planned diff and summary without modifying files")
	fset.Usage = func() {
		fmt.Fprintln(stderr, "Usage: tf-keel -plan plan.json [-dir DIR] [-dry-run]")
		fmt.Fprintln(stderr)
		fset.PrintDefaults()
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Exit codes: 0 = no drift / all fixed, 1 = error, 2 = some drift skipped")
	}

	if err := fset.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	if *planPath == "" {
		fmt.Fprintln(stderr, "error: -plan is required")
		fset.Usage()
		return exitError
	}
	if fset.NArg() > 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %v\n", fset.Args())
		return exitError
	}

	p, err := plan.Load(*planPath)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitError
	}
	ws, err := rewriter.Load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitError
	}
	if len(ws.RootFiles()) == 0 {
		fmt.Fprintf(stderr, "warning: no .tf files found in %s\n", *dir)
	}

	results := ws.Apply(p)

	if !*dryRun {
		if err := ws.Save(); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return exitError
		}
	}

	report.Render(stdout, results, ws.Warnings(), *dryRun)
	if *dryRun {
		printDiffs(stdout, ws, *dir)
	}

	if report.HasSkipped(results) {
		return exitSkipped
	}
	return exitOK
}

func printDiffs(w io.Writer, ws *rewriter.Workspace, dir string) {
	changed := ws.Changed()
	if len(changed) == 0 {
		return
	}
	fmt.Fprintln(w, "### Planned changes")
	fmt.Fprintln(w)
	for _, f := range changed {
		name, err := filepath.Rel(dir, f.Path)
		if err != nil {
			name = f.Path
		}
		fmt.Fprintln(w, "```diff")
		fmt.Fprint(w, diff.Unified(filepath.ToSlash(name), string(f.Original), string(f.AST.Bytes()), 3))
		fmt.Fprintln(w, "```")
		fmt.Fprintln(w)
	}
}
