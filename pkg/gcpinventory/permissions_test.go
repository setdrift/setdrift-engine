// tests that docs/cli/permissions/gcp.md lists exactly the Google Cloud reads export --cloud can make

package gcpinventory

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// check that the permissions in the Google Cloud API calls table are exactly the reads Collect can make
func TestPermissionsDocMatchesCalls(t *testing.T) {
	b, err := os.ReadFile("../../docs/cli/permissions/gcp.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "## Google Cloud API calls\n")
	// checking if the doc has no Google Cloud API calls section, if so the table cant be read
	if !ok {
		t.Fatal("docs/cli/permissions/gcp.md has no Google Cloud API calls section")
	}
	// cutting the section off at the next heading
	section, _, _ = strings.Cut(section, "\n## ")
	var table []string
	// collecting the permission in the first column of each table row
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z]+\\.[A-Za-z]+\\.[A-Za-z]+)` \\|").FindAllStringSubmatch(section, -1) {
		table = append(table, m[1])
	}
	slices.Sort(table)
	// invoking Reads and checking if the table differs from it, its defined in gcpinventory.go
	if !slices.Equal(table, Reads()) {
		t.Errorf("docs/cli/permissions/gcp.md's Google Cloud API calls table lists %v, the code reads %v", table, Reads())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
