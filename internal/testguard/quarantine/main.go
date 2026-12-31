// quarantine keeps the tests internal/testguard/bouncer.tsv lists out of the merge gate and runs them every night instead, until each one is fixed and its row comes out
// a row marked security stays in the gate, a test guarding secrets or access is fixed, never evicted
//
//	quarantine skip [package...]   prints the -skip pattern for the quarantined Go tests in those packages, or in all of them, nothing when there are none
//	quarantine gate script...      runs each shell test given, in order, stopping at the first that fails, and passes over the quarantined ones
//	quarantine run [-count n] [-race]   runs every quarantined test n times, with the race detector as ci.yaml runs them, and prints a markdown summary, test failures are only reported
//
// it runs from the repo root, where make and the workflows call it
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// listFile is bouncer.tsv's path from the repo root
const listFile = "internal/testguard/bouncer.tsv"

// testTimeout bounds one package's go test or one shell test's run, well under the nightly job's limit, so a hung test is reported instead of ending the job
const testTimeout = 10 * time.Minute

// row is one test bouncer.tsv lists, by its file and test, the checks it fails and whether it guards secrets or access
type row struct {
	file, test, checks string
	security           bool
}

// shell tells if the row is a shell test, which bouncer.tsv names by its file
func (r row) shell() bool { return strings.HasSuffix(r.file, ".sh") }

// pkg gives back the row's package as go test takes it, like ./internal/testguard
func (r row) pkg() string { return "./" + path.Dir(r.file) }

// parse reads bouncer.tsv's rows, past its comment lines and its header, every row has five fields and a security of yes or no
func parse(b []byte) ([]row, error) {
	var rows []row
	header := false
	for i, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			return nil, fmt.Errorf("%s:%d has %d fields, want file, test, checks, security, sum", listFile, i+1, len(f))
		}
		if !header {
			if f[0] != "file" || f[3] != "security" {
				return nil, fmt.Errorf("%s:%d isn't the header, want file, test, checks, security, sum", listFile, i+1)
			}
			header = true
			continue
		}
		if f[3] != "yes" && f[3] != "no" {
			return nil, fmt.Errorf("%s:%d has security %q, want yes or no", listFile, i+1, f[3])
		}
		rows = append(rows, row{file: f[0], test: f[1], checks: f[2], security: f[3] == "yes"})
	}
	if !header {
		return nil, fmt.Errorf("%s has no header", listFile)
	}
	return rows, nil
}

// quarantined gives back the rows evicted from the gate, every row but the security ones
func quarantined(rows []row) []row {
	var q []row
	for _, r := range rows {
		if !r.security {
			q = append(q, r)
		}
	}
	return q
}

// pattern gives back a go test -run or -skip pattern matching exactly the named top-level tests
func pattern(names []string) string {
	q := make([]string, 0, len(names))
	for _, n := range names {
		q = append(q, regexp.QuoteMeta(n))
	}
	slices.Sort(q)
	q = slices.Compact(q)
	return "^(" + strings.Join(q, "|") + ")$"
}

// skipPattern gives back the -skip pattern for the quarantined Go tests in pkgs, ./... or none meaning every package, "" when none is quarantined there
// a pattern names tests, not packages, so the tests of pkgs that share a quarantined test's name are skipped too, main_test.go fails if any do
func skipPattern(rows []row, pkgs []string) string {
	all := len(pkgs) == 0
	in := map[string]bool{}
	for _, p := range pkgs {
		p = "./" + strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
		if p == "./..." {
			all = true
		}
		in[p] = true
	}
	var names []string
	for _, r := range quarantined(rows) {
		if !r.shell() && (all || in[r.pkg()]) {
			names = append(names, r.test)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return pattern(names)
}

// gate runs each shell test in scripts in order, stopping at the first that fails, a quarantined one is passed over with a notice saying where it runs
func gate(rows []row, scripts []string, stdout, stderr io.Writer) error {
	out := map[string]bool{}
	for _, r := range quarantined(rows) {
		if r.shell() {
			out[r.file] = true
		}
	}
	for _, s := range scripts {
		if out[path.Clean(s)] {
			fmt.Fprintf(stdout, "::notice::%s is quarantined in %s, the nightly quarantine workflow runs it\n", s, listFile)
			continue
		}
		cmd := exec.Command(s)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

// result is how one quarantined test did over its runs, with the output of the runs that failed
type result struct {
	row                     row
	passed, failed, skipped int
	output, cur             []string
}

// event is the part of a go test -json line the summary reads
type event struct {
	Action, Test, Output string
}

// runGo runs one package's quarantined tests count times with go test -json, the raw output goes to log, and counts each top-level test's runs
// a package that fails without a test failing, like one that doesn't build, marks each of its tests failed once with go test's output
func runGo(root, pkg string, rows []row, count int, race bool, log io.Writer) []result {
	names := make([]string, 0, len(rows))
	res := map[string]*result{}
	for _, r := range rows {
		names = append(names, r.test)
		res[r.test] = &result{row: r}
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout+time.Minute)
	defer cancel()
	args := []string{"test", "-json", "-count", fmt.Sprint(count), "-timeout", testTimeout.String(), "-run", pattern(names)}
	if race {
		args = append(args, "-race")
	}
	cmd := exec.CommandContext(ctx, "go", append(args, pkg)...)
	cmd.Dir = root
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	// the package's own output, outside any test, like a build failure
	var pkgOut []string
	sc := bufio.NewScanner(&buf)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e event
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			pkgOut = append(pkgOut, sc.Text())
			fmt.Fprintln(log, sc.Text())
			continue
		}
		if e.Output != "" {
			fmt.Fprint(log, e.Output)
		}
		top, _, sub := strings.Cut(e.Test, "/")
		r := res[top]
		if r == nil {
			if e.Output != "" {
				pkgOut = append(pkgOut, strings.TrimRight(e.Output, "\n"))
			}
			continue
		}
		// a run's output is kept until the run ends, and only a failed run's stays
		switch {
		case e.Output != "":
			r.cur = append(r.cur, strings.TrimRight(e.Output, "\n"))
		case sub:
		case e.Action == "pass":
			r.passed++
			r.cur = nil
		case e.Action == "fail":
			r.failed++
			r.output = append(r.output, r.cur...)
			r.cur = nil
		case e.Action == "skip":
			r.skipped++
			r.cur = nil
		}
	}
	out := make([]result, 0, len(rows))
	for _, r := range rows {
		x := res[r.test]
		if err != nil && x.passed+x.failed+x.skipped == 0 {
			x.failed = 1
			x.output = slices.Concat(pkgOut, []string{err.Error()})
		}
		out = append(out, *x)
	}
	return out
}

// runShell runs one shell test count times, each under testTimeout, its output goes to log
func runShell(root string, r row, count int, log io.Writer) result {
	res := result{row: r}
	for range count {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		cmd := exec.CommandContext(ctx, "./"+r.file)
		cmd.Dir = root
		var buf bytes.Buffer
		cmd.Stdout = io.MultiWriter(&buf, log)
		cmd.Stderr = cmd.Stdout
		err := cmd.Run()
		cancel()
		if err != nil {
			res.failed++
			res.output = append(strings.Split(strings.TrimRight(buf.String(), "\n"), "\n"), err.Error())
			continue
		}
		res.passed++
	}
	return res
}

// maxOutput is the most output lines the summary shows for one failing test, the last ones, the run's log has the rest
const maxOutput = 40

// run runs every quarantined test count times, Go tests one go test per package, and writes a markdown summary to w
// each row is written as its test finishes, so a run stopped at its time limit still shows what it got through
func run(root string, rows []row, count int, race bool, w, log io.Writer) {
	q := quarantined(rows)
	fmt.Fprintf(w, "## Quarantine\n\n")
	if len(q) == 0 {
		fmt.Fprintf(w, "%s quarantines no tests, the list is done.\n", listFile)
		return
	}
	fmt.Fprintf(w, "%d tests from %s, run %d times each. Security tests aren't here, they stay in the gate. A failure here doesn't block a merge.\n\n", len(q), listFile, count)
	fmt.Fprintf(w, "| Test | File | Checks | Passed | Failed | Skipped |\n|---|---|---|---|---|---|\n")
	var failed []result
	report := func(rs ...result) {
		for _, r := range rs {
			fmt.Fprintf(w, "| `%s` | `%s` | %s | %d | %d | %d |\n", r.row.test, r.row.file, r.row.checks, r.passed, r.failed, r.skipped)
			if r.failed > 0 {
				failed = append(failed, r)
			}
		}
	}
	byPkg := map[string][]row{}
	var pkgs []string
	for _, r := range q {
		if r.shell() {
			continue
		}
		if byPkg[r.pkg()] == nil {
			pkgs = append(pkgs, r.pkg())
		}
		byPkg[r.pkg()] = append(byPkg[r.pkg()], r)
	}
	for _, p := range pkgs {
		report(runGo(root, p, byPkg[p], count, race, log)...)
	}
	for _, r := range q {
		if r.shell() {
			report(runShell(root, r, count, log))
		}
	}
	fmt.Fprintf(w, "\n%d of %d failed at least once.\n", len(failed), len(q))
	for _, r := range failed {
		lines := r.output
		if len(lines) > maxOutput {
			lines = lines[len(lines)-maxOutput:]
		}
		fmt.Fprintf(w, "\n<details><summary>%s output</summary>\n\n```\n%s\n```\n\n</details>\n", r.row.test, strings.Join(lines, "\n"))
	}
}

// main reads bouncer.tsv and runs the command given, it exits 2 on a bad command or a list it can't read
func main() {
	if err := cmd(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "quarantine:", err)
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			os.Exit(1)
		}
		os.Exit(2)
	}
}

// cmd runs one command line against bouncer.tsv in the working directory
func cmd(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("want skip, gate or run")
	}
	b, err := os.ReadFile(listFile)
	if err != nil {
		return err
	}
	rows, err := parse(b)
	if err != nil {
		return err
	}
	switch args[0] {
	case "skip":
		if p := skipPattern(rows, args[1:]); p != "" {
			fmt.Fprintln(stdout, p)
		}
		return nil
	case "gate":
		return gate(rows, args[1:], stdout, stderr)
	case "run":
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		count := fs.Int("count", 3, "runs of each test")
		race := fs.Bool("race", false, "run the Go tests with the race detector")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *count < 1 {
			return errors.New("-count must be at least 1")
		}
		run(".", rows, *count, *race, stdout, stderr)
		return nil
	}
	return fmt.Errorf("unknown command %q, want skip, gate or run", args[0])
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
