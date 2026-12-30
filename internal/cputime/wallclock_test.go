// checks that no test bounds work by the wall clock, which a busy machine stretches, so a test that passes alone fails beside other work

package cputime

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// wallClockAllowed are the tests, by file and function, that may read elapsed wall time, each with why wall time is the behavior under test and how loose its bound is
var wallClockAllowed = map[string]string{
	"test/e2e/groundtruth/lib_test.go:TestProbeCallsHaveADeadline": "a hung CLI's child must be stopped, its 300 second hang holds the output open, the 30 second bound is 15 times the 2 second deadline",
}

// reportCalls are the calls that only report a time, a time.Since inside one of them is a message, never a bound
var reportCalls = map[string]bool{"Log": true, "Logf": true, "Error": true, "Errorf": true, "Fatal": true, "Fatalf": true, "Skip": true, "Skipf": true, "Sprintf": true, "Printf": true, "Fprintf": true}

// check that every time.Since or time.Until in a test only reports, or is in a test allowed to read wall time, so a new wall-clock bound is caught here
// a test bounding how work grows times it with Thread or Growth, a wait for something to happen gives it a long deadline, and a timeout path takes an injected clock
func TestNoWallClockBounds(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("no go.mod at %s: %v", root, err)
	}
	var found []string
	used := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, f := range wallClockReads(t, path) {
			key := rel + ":" + f.fn
			if _, ok := wallClockAllowed[key]; ok {
				used[key] = true
				continue
			}
			found = append(found, rel+":"+f.line+" in "+f.fn)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(found)
	for _, f := range found {
		t.Errorf("%s reads elapsed wall time, time it with cputime.Thread or cputime.Growth, wait with a long deadline, or add it to wallClockAllowed with why", f)
	}
	// checking every allowed test still reads wall time, so the list never keeps a test that no longer needs it
	for key := range wallClockAllowed {
		if !used[key] {
			t.Errorf("%s is in wallClockAllowed but reads no wall time, take it out", key)
		}
	}
}

// wallClockRead is a time.Since or time.Until outside a report, by its line and function
type wallClockRead struct{ line, fn string }

// wallClockReads parses a test file and gives back each time.Since or time.Until in it that isnt inside a report call
func wallClockReads(t *testing.T, path string) []wallClockRead {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var reads []wallClockRead
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		var stack []ast.Node
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			if call, ok := n.(*ast.CallExpr); ok && isWallClockRead(call) && !inReport(stack[:len(stack)-1]) {
				reads = append(reads, wallClockRead{line: strconv.Itoa(fset.Position(call.Pos()).Line), fn: fn.Name.Name})
			}
			return true
		})
	}
	return reads
}

// isWallClockRead tells if a call is time.Since or time.Until
func isWallClockRead(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "time" && (sel.Sel.Name == "Since" || sel.Sel.Name == "Until")
}

// durationCalls are a duration's own methods, which shape a time for a report and pass it on, so the call around them decides
var durationCalls = map[string]bool{"Round": true, "Truncate": true, "Seconds": true, "Milliseconds": true, "Microseconds": true, "String": true}

// inReport tells if the nearest call around a node, past a duration's own methods, is a report call, t.Logf or fmt.Sprintf and the like
func inReport(stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		call, ok := stack[i].(*ast.CallExpr)
		if !ok {
			continue
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if durationCalls[sel.Sel.Name] {
			continue
		}
		return reportCalls[sel.Sel.Name]
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
