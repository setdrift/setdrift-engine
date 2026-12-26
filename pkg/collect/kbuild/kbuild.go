// Package kbuild builds the Kustomizations in a directory read with --from-dir, so an overlay is exported as kubectl kustomize builds it
// kustomize runs on an in-memory copy of the directory's regular files, with plugins and Helm off, so a build never reads outside the directory
// kustomize has no hook to turn its fetching off: krusty.Run makes its own loader, which clones git with the git binary and downloads http and https with a client of its own on http.DefaultTransport
// so before any build the copy is checked for every value kustomize could fetch, in each Kustomization file, in each builtin plugin config file or inline entry, and plugin configs kustomize would build from a directory are refused, see copyTree
// its a package of its own so only the commands that read a directory link kustomize, the agent never does
package kbuild

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/redact"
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
// the copy is refused when anything in it could make kustomize fetch, since kustomize cant be stopped from fetching once it runs, see the package doc
// kustomize fetches only a path it reads from a Kustomization or a plugin config, so it checks
//   - every Kustomization file for any value kustomize would fetch, a generator's key=url included
//   - every file for a builtin plugin config naming one, since generators, transformers and validators can name any file, even one the read skips
//   - every inline generators, transformers or validators entry the same way
//   - and refuses those entries naming a directory, since kustomize builds a directory's configs first, so patches and replacements can write a url into one no check sees
func copyTree(dir string) (filesys.FileSystem, error) {
	fSys := filesys.MakeFsInMemory()
	// the Kustomization files copied, by their path in the copy, to check their plugin entries once the whole tree is there
	kustomizations := map[string][]byte{}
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
			// checking if its a Kustomization file, if so its refused when it names anything remote, whether or not the read walked it
			// a Kustomization the read skips, like one under an export's snapshots, can still be loaded by one it builds, so each one in the copy is checked
			// invoking collect.RefuseRemote to check it, its defined in pkg/collect/files.go
			if collect.IsKustomizationFile(d.Name()) {
				if err := collect.RefuseRemote(path, b); err != nil {
					return err
				}
				kustomizations[dst] = b
			}
			// invoking collect.RefusePluginConfig to refuse a builtin plugin config naming anything remote, in any file, its defined in pkg/collect/files.go
			if err := collect.RefusePluginConfig(path, b); err != nil {
				return err
			}
			return fSys.WriteFile(dst, b)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// checking each Kustomization's plugin entries, in path order so the same one is refused every run
	for _, dst := range slices.Sorted(maps.Keys(kustomizations)) {
		// invoking pluginDir to refuse an entry naming a directory, its defined below
		if err := pluginDir(fSys, dir, dst, kustomizations[dst]); err != nil {
			return nil, err
		}
	}
	return fSys, nil
}

// pluginDir takes the copy, the directory read, a Kustomization file's path in the copy and its contents, and refuses it when a generators, transformers or validators entry names a directory
// kustomize builds such a directory before configuring the plugins in it, so its patches, replacements or generators can write a url into a config that no check of the files ever sees
func pluginDir(fSys filesys.FileSystem, dir, dst string, data []byte) error {
	var k map[string]any
	// checking if it parses, collect.RefuseRemote already refused one that doesnt
	if err := yaml.Unmarshal(data, &k); err != nil {
		return nil
	}
	// checking each entry of each plugin field for a directory in the copy
	for _, field := range collect.PluginFields {
		entries, _ := k[field].([]any)
		for _, e := range entries {
			entry, _ := e.(string)
			// checking if its one line naming a directory in the copy, an inline config is on several lines
			if entry == "" || strings.Contains(entry, "\n") || !fSys.IsDir(filepath.Join(filepath.Dir(dst), entry)) {
				continue
			}
			rel, err := filepath.Rel(copyRoot, filepath.Dir(dst))
			if err != nil {
				return err
			}
			// invoking redact.ShownURL so nothing like a credential in the entry reaches the message, its defined in pkg/redact/url.go
			return &collect.KustomizeError{Dir: filepath.Join(dir, rel), Reason: "its " + field + " name the directory " + redact.ShownURL(entry) +
				", which kustomize builds into plugin configs the read can't check before they run"}
		}
	}
	return nil
}

// Build takes the directory read and the Kustomization files in it, and builds each one on a single in-memory copy of the directory, a collect.Builder
// copyTree refuses anything kustomize could fetch first, the copy holds only the directory's own files, and plugins and Helm stay off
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
	// checking if kustomize failed, if so the message names the directory and the kind of failure, never kustomize's own text, which can echo a value
	if err != nil {
		// invoking failure to name the kind of failure, its defined below
		return collect.Built{}, buildError(filepath.Dir(file), failure(err.Error()))
	}
	out, err := resMap.AsYaml()
	if err != nil {
		return collect.Built{}, buildError(filepath.Dir(file), "its output doesn't serialize")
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

// buildError takes a Kustomization's directory and the kind of failure, and gives back the error, with the kubectl kustomize command that shows kustomize's own message
func buildError(dir, kind string) error {
	return fmt.Errorf("%s: kustomize can't build it (%s); run kubectl kustomize %s to see kustomize's own message", dir, kind, dir)
}

// failures name the kinds of failure kustomize reports, matched in order by a phrase in its message
// kustomize's message can echo a generator literal or a value a replacement reads, so its only matched, never shown
// a file being outside the root or missing comes first, since kustomize names it along with what was loading it, a patch or a generator
var failures = []struct{ phrase, kind string }{
	{"is not in or below", "it reads a file outside its own directory"},
	{"doesn't exist", "a file or directory it names isn't there"},
	{"external plugin", "it runs a plugin, and the read never runs plugins"},
	{"enable-helm", "it renders a Helm chart, and the read never runs helm"},
	{"KV pairs", "a generator's literals, files or envs don't load"},
	{"cannot merge or replace", "a generator merges into or replaces an object that isn't there"},
	{"replacement", "a replacement doesn't apply"},
	{"patch", "a patch doesn't apply"},
}

// named matches what kustomize's message names rather than says: a quoted path or name, a path in parentheses, a config it echoes in backticks, and any path in the copy
// a folder or file called helm-values or patches would otherwise match a phrase
var named = regexp.MustCompile("'[^'\\s]*'|\"[^\"\\s]*\"|`[^`]*`|\\([^()\\s]*\\)|" + regexp.QuoteMeta(copyRoot) + "\\S*")

// failure takes kustomize's message and gives back the kind of failure it reports, a general one when no phrase matches
func failure(msg string) string {
	// taking out what the message names, so only kustomize's own words are matched
	msg = named.ReplaceAllString(msg, "")
	// checking each kind in order for its phrase
	for _, f := range failures {
		if strings.Contains(msg, f.phrase) {
			return f.kind
		}
	}
	return "kustomize refused it"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
