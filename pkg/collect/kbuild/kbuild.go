// Package kbuild builds the Kustomizations in a directory read with --from-dir, so an overlay is exported as kubectl kustomize builds it
// kustomize runs on an in-memory copy of the directory's regular files, with plugins and Helm off, so a build never reads outside the directory, and collect refuses anything remote before it runs
// its a package of its own so only the commands that read a directory link kustomize, the agent never does
package kbuild

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// maxFile caps the size of a file copied, the read's own cap on a manifest file, so a stray huge file isnt read into memory
const maxFile = 64 << 20

// copyRoot is where the in-memory copy of the directory read sits, a fixed path so a windows drive letter never gets in the way
const copyRoot = "/from-dir"

// recordingFS is a filesystem that notes every file kustomize reads, so those files arent read again on their own
type recordingFS struct {
	filesys.FileSystem
	mu   sync.Mutex
	read map[string]bool
}

// ReadFile reads the file and notes its path
func (r *recordingFS) ReadFile(path string) ([]byte, error) {
	r.mu.Lock()
	r.read[filepath.Clean(path)] = true
	r.mu.Unlock()
	return r.FileSystem.ReadFile(path)
}

// copyTree takes the directory read and copies its regular files into memory under copyRoot, the same files the read walks
// dot-directories, symlinks and files over the manifest cap are left out, so a build can only read what the directory read would
func copyTree(dir string) (filesys.FileSystem, error) {
	fSys := filesys.MakeFsInMemory()
	// walking the directory read to copy it
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// checking if its a dot-directory, if so its skipped as the read skips it
		if d.IsDir() && path != dir && strings.HasPrefix(d.Name(), ".") {
			return fs.SkipDir
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(copyRoot, rel)
		// checking what the entry is, a directory is made, a regular file under the cap is copied, anything else is left out
		switch {
		case d.IsDir():
			return fSys.MkdirAll(dst)
		case d.Type().IsRegular():
			fi, err := d.Info()
			// checking if the file is over the cap, if so its left out rather than read into memory
			if err != nil || fi.Size() > maxFile {
				return err
			}
			b, err := os.ReadFile(path) //#nosec G304,G122 -- a regular file in the directory the user named with --from-dir
			if err != nil {
				return err
			}
			return fSys.WriteFile(dst, b)
		}
		return nil
	})
	return fSys, err
}

// Build takes the directory read and the Kustomization files in it, and builds each one on a single in-memory copy of the directory, a collect.Builder
// callers refuse anything remote first, the copy holds only the directory's own files, and plugins and Helm stay off
func Build(dir string, files []string) ([]collect.Built, error) {
	// invoking copyTree for the in-memory copy, its defined above
	fSys, err := copyTree(dir)
	if err != nil {
		return nil, err
	}
	var builds []collect.Built
	// building each Kustomization in turn
	for _, file := range files {
		// invoking buildOne to build it, its defined below
		b, err := buildOne(fSys, dir, file)
		if err != nil {
			return nil, err
		}
		builds = append(builds, b)
	}
	return builds, nil
}

// buildOne takes the in-memory copy, the directory read and a Kustomization file, and gives back what kustomize builds from it and the files it read
func buildOne(fSys filesys.FileSystem, dir, file string) (collect.Built, error) {
	rel, err := filepath.Rel(dir, filepath.Dir(file))
	if err != nil {
		return collect.Built{}, err
	}
	rec := &recordingFS{FileSystem: fSys, read: map[string]bool{}}
	// running kustomize with its default options, plugins and Helm off and loads limited to the Kustomization's root
	resMap, err := krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(rec, filepath.Join(copyRoot, rel))
	if err != nil {
		// putting the real directory back in kustomize's message in place of the copy's path
		return collect.Built{}, fmt.Errorf("%s: kustomize can't build it: %s", filepath.Dir(file), strings.ReplaceAll(err.Error(), copyRoot, dir))
	}
	out, err := resMap.AsYaml()
	if err != nil {
		return collect.Built{}, fmt.Errorf("%s: %w", filepath.Dir(file), err)
	}
	loaded := map[string]bool{}
	// turning each path kustomize read back into the real file's path
	for p := range rec.read {
		r, err := filepath.Rel(copyRoot, p)
		// checking if the path is outside the copy, which cant happen, if so its ignored
		if err != nil || strings.HasPrefix(r, "..") {
			continue
		}
		loaded[filepath.Join(dir, r)] = true
	}
	return collect.Built{File: file, Output: out, Loaded: loaded}, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
