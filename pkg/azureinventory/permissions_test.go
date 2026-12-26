// checks that docs/cli/permissions/azure.md lists exactly the Azure reads export --cloud can make

package azureinventory

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// check that the actions in the Azure API calls table are exactly the reads Collect can make
func TestPermissionsDocMatchesCalls(t *testing.T) {
	b, err := os.ReadFile("../../docs/cli/permissions/azure.md")
	if err != nil {
		t.Fatal(err)
	}
	// the actions in the table, one per row starting with a backticked read action
	var table []string
	for _, m := range regexp.MustCompile("(?m)^\\| `(Microsoft\\.[A-Za-z]+/[A-Za-z/]+/read)` \\| (?:the|those)").FindAllStringSubmatch(string(b), -1) {
		table = append(table, m[1])
	}
	slices.Sort(table)
	// checking if the table lists other actions than the reads, Reads is defined in azureinventory.go
	if !slices.Equal(table, Reads()) {
		t.Errorf("docs/cli/permissions/azure.md's Azure API calls table lists %v, the code reads %v", table, Reads())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
