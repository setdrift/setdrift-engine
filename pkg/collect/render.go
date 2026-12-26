// sorts the Kustomizations in a directory read with --from-dir into builds, so an overlay is exported as kubectl kustomize builds it
// the build itself is FileSource.Build, kbuild.Build in the CLI, so packages that never read a directory, like the agent, dont link kustomize

package collect

import (
	"path/filepath"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Built is what kustomize built from one Kustomization, its file, the YAML it built and the files of the directory read that the build read
type Built struct {
	File   string
	Output []byte
	Loaded map[string]bool
}

// Builder takes the directory read and the Kustomization files in it to build, and gives back each one's build, reading nothing outside the directory and fetching nothing
type Builder func(dir string, files []string) ([]Built, error)

// renderAll takes the Kustomization files to build and builds them with f.Build
// a Kustomization another one builds, like a base under an overlay, is dropped, since its objects come out through the overlay
func (f FileSource) renderAll(files []string) ([]Built, error) {
	// checking if theres nothing to build, if so the builder isnt called
	if len(files) == 0 {
		return nil, nil
	}
	builds, err := f.Build(f.Dir, files)
	if err != nil {
		return nil, err
	}
	var kept []Built
	// keeping each build whose Kustomization no other build read
	for i, r := range builds {
		built := false
		// checking each other build for this Kustomization file
		for j, o := range builds {
			// checking if its another build that read this one's file, if so this one is a base of it
			if i != j && o.Loaded[r.File] {
				built = true
				break
			}
		}
		if !built {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

// ownedBy takes a built Kustomization's directory and a manifest file, and tells if the file is under that directory with no Kustomization of its own closer to it
func ownedBy(dir, path string) bool {
	// walking up from the file's directory to the Kustomization's
	for d := filepath.Dir(path); ; d = filepath.Dir(d) {
		// checking if its the Kustomization's directory, if so the file is its
		if d == dir {
			return true
		}
		// checking if the walk left dir, or theres a Kustomization closer to the file, if so the file isnt its
		if rel, err := filepath.Rel(dir, d); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || hasKustomization(d) || d == filepath.Dir(d) {
			return false
		}
	}
}

// leftOutFindings takes the builds and the manifest files the read found, and splits the files into those still to read and one warning per build naming how many in its directory it leaves out
// a file a build read is never read again, and a file in a built Kustomization's directory that it doesnt read is left out, as kubectl kustomize leaves it out
// inside a setdrift export nothing is left out, an export leaves its ExternalSecrets and secret store out of its Kustomizations on purpose
func (f FileSource) leftOutFindings(renders []Built, paths []string) ([]string, []*snapshotv1alpha1.Finding) {
	root, _ := filepath.Abs(f.Dir)
	var keep []string
	leftOut := map[string]int{}
	// sorting each file into read already, left out, or still to read
	for _, p := range paths {
		read, owner := false, ""
		// checking each build for this file
		for _, r := range renders {
			// checking if the build read it
			if r.Loaded[p] {
				read = true
				break
			}
			dir := filepath.Dir(r.File)
			// invoking ownedBy and inExport to check if its in the build's directory outside an export, both defined in this package
			if ownedBy(dir, p) && !inExport(dir, root) {
				owner = r.File
			}
		}
		switch {
		case read:
		case owner != "" && exportable(p):
			// invoking exportable so a Component or other kustomize file isnt counted, its defined in files.go
			leftOut[owner]++
		case owner != "":
		default:
			keep = append(keep, p)
		}
	}
	files := make([]string, 0, len(leftOut))
	// collecting the builds that left files out, to sort them for a stable order
	for file := range leftOut {
		files = append(files, file)
	}
	sort.Strings(files)
	var findings []*snapshotv1alpha1.Finding
	// adding one warning per build that left files out
	for _, file := range files {
		n := leftOut[file]
		findings = append(findings, resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "KUSTOMIZE_LEFT_OUT",
			"%s in %s not exported, the Kustomization there doesn't build %s", text.Plural(n, "file", "files"), f.relPath(filepath.Dir(file)), text.Word(n, "it", "them")))
	}
	return keep, findings
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
