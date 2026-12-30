// Package kbuild builds the Kustomizations in a directory read with --from-dir, so an overlay is exported as kubectl kustomize builds it
// kustomize runs on an in-memory copy of the directory's regular files, with plugins and Helm off, so a build never reads outside the directory
// kustomize has no hook to turn its fetching off: krusty.Run makes its own loader, which clones git with the git binary and downloads http and https with a client of its own on http.DefaultTransport
// so there are two layers: before any build the copy is checked for every value kustomize could fetch, so a refusal names what and where, see copyTree
// and while a build runs http.DefaultTransport refuses every request without touching the network and git cant be found on PATH, a backstop that matches nothing, see offline in offline.go
// its a package of its own so only the commands that read a directory link kustomize, the agent never does
package kbuild

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/api/resmap"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// maxFile caps the size of a file copied, the read's own cap on a manifest file, so a stray huge file isnt read into memory
const maxFile = 64 << 20

// maxTreeBytes and maxTreeFiles cap the whole in-memory copy, so a tree of build artifacts beside a Kustomization cant grow a build to gigabytes
const (
	maxTreeBytes = 256 << 20
	maxTreeFiles = 20000
)

// treeReason is why a directory is refused when its files add up past maxTreeBytes or maxTreeFiles, in plain words
const treeReason = "its files add up to more than the read copies into memory for a build, 256 MiB or 20,000 files"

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
// the copy is refused when its files add up past maxTreeBytes or maxTreeFiles, before the file taking it past is read
// the copy is refused when anything in it could make kustomize fetch, since kustomize cant be stopped from fetching once it runs, see the package doc
// kustomize fetches only a path it reads from a Kustomization or a plugin config, so it checks
//   - every Kustomization file for any value kustomize would fetch, a generator's key=url included
//   - every inline generators, transformers or validators entry for a builtin plugin config naming one
//   - every file those entries name the same way, since they can name any file, even one the read skips
//   - and refuses those entries naming a directory, since kustomize builds a directory's configs first, so patches and replacements can write a url into one no check sees
func copyTree(dir string) (filesys.FileSystem, error) {
	fSys := filesys.MakeFsInMemory()
	// the Kustomization files copied, by their path in the copy, to check their plugin entries once the whole tree is there
	kustomizations := map[string][]byte{}
	// the bytes and files copied so far, counted against maxTreeBytes and maxTreeFiles
	var size int64
	files := 0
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
			size += fi.Size()
			files++
			// checking if the copy is past its budget with this file, if so its refused naming only the directory
			if size > maxTreeBytes || files > maxTreeFiles {
				return &collect.KustomizeError{Dir: dir, Reason: treeReason}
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
			return fSys.WriteFile(dst, b)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// checking each Kustomization's plugin entries, in path order so the same one is refused every run
	for _, dst := range slices.Sorted(maps.Keys(kustomizations)) {
		// invoking pluginEntries to check the files its plugin entries name and refuse one naming a directory, its defined below
		if err := pluginEntries(fSys, dir, dst, kustomizations[dst]); err != nil {
			return nil, err
		}
	}
	return fSys, nil
}

// pluginEntries takes the copy, the directory read, a Kustomization file's path in the copy and its contents, and checks each generators, transformers or validators entry naming something in the copy
// a file it names is refused when it holds a builtin plugin config naming anything kustomize would fetch, and a directory it names is refused outright
// kustomize builds such a directory before configuring the plugins in it, so its patches, replacements or generators can write a url into a config that no check of the files ever sees
func pluginEntries(fSys filesys.FileSystem, dir, dst string, data []byte) error {
	var k map[string]any
	// checking if it parses, collect.RefuseRemote already refused one that doesnt
	if err := yaml.Unmarshal(data, &k); err != nil {
		return nil
	}
	rel, err := filepath.Rel(copyRoot, filepath.Dir(dst))
	if err != nil {
		return err
	}
	kdir := filepath.Join(dir, rel)
	// checking each entry of each plugin field for a file or directory in the copy
	for _, field := range collect.PluginFields {
		entries, _ := k[field].([]any)
		for _, e := range entries {
			entry, _ := e.(string)
			// checking if its empty or on several lines, an inline config, collect.RefuseRemote checked those
			if entry == "" || strings.Contains(entry, "\n") {
				continue
			}
			// the path kustomize loads it from, an absolute one as it is, a relative one from the Kustomization's directory
			target := entry
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(dst), entry)
			}
			switch {
			case fSys.IsDir(target):
				// invoking redact.ShownURL so nothing like a credential in the entry reaches the message, its defined in pkg/redact/url.go
				return &collect.KustomizeError{Dir: kdir, Reason: "its " + field + " name the directory " + redact.ShownURL(entry) +
					", which kustomize builds into plugin configs the read can't check before they run"}
			case fSys.Exists(target):
				b, err := fSys.ReadFile(target)
				if err != nil {
					return err
				}
				// invoking collect.RefusePluginConfig to refuse a builtin plugin config naming anything remote, its defined in pkg/collect/files.go
				if err := collect.RefusePluginConfig(kdir, field, redact.ShownURL(entry), b); err != nil {
					return err
				}
			}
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
	var resMap resmap.ResMap
	// running kustomize with its default options, plugins and Helm off and loads limited to the Kustomization's root
	// invoking offline so any request it makes fails without touching the network, its defined in offline.go
	fetched, err := offline(func() (err error) {
		// invoking Run so a panic in kustomize comes back as an error, its defined below
		resMap, err = Run(rec, filepath.Join(copyRoot, rel))
		return err
	})
	// checking if kustomize tried to fetch anything, if so its refused whatever kustomize made of the failed request
	if fetched {
		return collect.Built{}, &collect.KustomizeError{Dir: filepath.Dir(file), Reason: "kustomize tried to download a URL it names, and the read never fetches anything"}
	}
	// checking if kustomize tried to clone a git repository, which offline leaves it no git for, if so its refused the same way
	// invoking noGitFound, its defined in offline.go
	if noGitFound(err) {
		return collect.Built{}, &collect.KustomizeError{Dir: filepath.Dir(file), Reason: "kustomize tried to clone a git repository it names, and the read never runs git"}
	}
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

// errPanicked is what Run gives back when kustomize panics, its own message is never kept, as it can quote a value
var errPanicked = errors.New("kustomize panicked")

// Run takes a filesystem and a Kustomization's directory in it, and gives back what kustomize builds with its default options, plugins and Helm off
// kyaml panics on some fields of the wrong type, like annotations written as a list, so a panic comes back as errPanicked rather than a crash that prints the value
// kustomize logs through the standard logger, and some of its lines quote a value, like a Secret's in a var or a label's in a selector, so the logger writes nowhere while it runs
func Run(fSys filesys.FileSystem, dir string) (resMap resmap.ResMap, err error) {
	// invoking quiet to send the standard logger nowhere until the build ends, its defined below
	defer quiet()()
	// checking if kustomize panicked, if so its message is dropped and errPanicked is given back
	defer func() {
		if recover() != nil {
			resMap, err = nil, errPanicked
		}
	}()
	return krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(fSys, dir)
}

// logMu guards logQuiet and logWriter, as builds can run at once
var logMu sync.Mutex

// logQuiet counts the builds running, and logWriter is where the standard logger wrote before the first of them
var (
	logQuiet  int
	logWriter io.Writer
)

// quiet sends the standard logger nowhere, and gives back the func that gives it back once the last build running ends
func quiet() func() {
	logMu.Lock()
	defer logMu.Unlock()
	// checking if this is the first build running, if so the logger's writer is kept and replaced
	if logQuiet == 0 {
		logWriter = log.Writer()
		log.SetOutput(io.Discard)
	}
	logQuiet++
	return func() {
		logMu.Lock()
		defer logMu.Unlock()
		logQuiet--
		// checking if this was the last build running, if so the logger writes where it did before
		if logQuiet == 0 {
			log.SetOutput(logWriter)
			logWriter = nil
		}
	}
}

// buildError takes a Kustomization's directory and the kind of failure, and gives back the error, with the kubectl kustomize command that shows kustomize's own message
func buildError(dir, kind string) error {
	return fmt.Errorf("%s: kustomize can't build it (%s); run kubectl kustomize %s to see kustomize's own message", dir, kind, text.ShellQuote(dir))
}

// BuildError takes a Kustomization's directory, kustomize's error and the root kustomize built the copy under, and gives back an error naming only the kind of failure, as the read gives it
// verify builds its own sealed copy, so its root is taken out of the message along with the read's
func BuildError(dir string, err error, root string) error {
	msg := err.Error()
	// checking if the copy has a root, if so its paths come out before any phrase is matched
	if root != "" {
		msg = regexp.MustCompile(regexp.QuoteMeta(root)+`\S*`).ReplaceAllString(msg, "")
	}
	// invoking buildError and failure, both defined below
	return buildError(dir, failure(msg))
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
	// checking if kustomize panicked, if so its a field of the wrong type
	if msg == errPanicked.Error() {
		return "kustomize crashed on it, often a field of the wrong type, like annotations written as a list"
	}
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
