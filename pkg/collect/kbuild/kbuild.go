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
	"io/fs"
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

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// maxFile caps the size of a file copied, the read's own cap on a manifest file, so a stray huge file isnt read into memory
const maxFile = 64 << 20

// copyRoot is where the in-memory copy of the directory read sits, a fixed path so a windows drive letter never gets in the way
const copyRoot = "/from-dir"

// recordingFS is a filesystem that notes every file kustomize reads, so those files arent read again on their own, and counts what their aliases add
type recordingFS struct {
	filesys.FileSystem
	mu      sync.Mutex
	read    map[string]bool
	aliases *aliasCount
}

// aliasCount counts the nodes and string bytes aliases add across every build on one copy, a file's each time kustomize reads it, since one base under many overlays is decoded once per overlay
type aliasCount struct {
	mu sync.Mutex
	// added holds the nodes and bytes each file checked adds, by its path in the copy, from copyTree or from its first read
	added map[string]collect.Added
	total collect.Added
	// over is the path in the copy of the read that took the total past collect.MaxBuildAliasNodes or collect.MaxBuildAliasBytes
	over string
	// refused is the error for a file read whose own check refused it, an AliasError or SyntaxError naming its path in the copy
	refused error
}

// ReadFile reads the file and notes its path, and refuses it once the nodes or string bytes the reads' aliases add pass collect.MaxBuildAliasNodes or collect.MaxBuildAliasBytes, with an error naming only the path
// a file copyTree didnt check, since its not named like yaml, is checked the first time kustomize reads it, so a file in the tree kustomize never reads, like a README, is never checked
func (r *recordingFS) ReadFile(path string) ([]byte, error) {
	clean := filepath.Clean(path)
	r.mu.Lock()
	r.read[clean] = true
	r.mu.Unlock()
	a := r.aliases
	if a == nil {
		return r.FileSystem.ReadFile(path)
	}
	a.mu.Lock()
	n, ok := a.added[clean]
	a.mu.Unlock()
	var data []byte
	// checking if its checked already, if not its read and checked now, and refused when its aliases alone are past the budget
	if !ok {
		b, err := r.FileSystem.ReadFile(path)
		if err != nil {
			return nil, err
		}
		// one holding anchors and aliases that doesnt parse is refused, since sigs.k8s.io/yaml reads the first node of a patch yaml.v3 refuses and expands its aliases, and a generator's files and envs, never parsed as yaml, were counted as adding nothing in copyTree
		// invoking collect.FileAdds, which counts the aliases in its strings too, for a replacement that parses one, its defined in pkg/collect/aliases.go
		n, err = collect.FileAdds(clean, b)
		if err != nil {
			a.mu.Lock()
			if a.refused == nil {
				a.refused = err
			}
			a.mu.Unlock()
			return nil, err
		}
		data = b
	}
	// counting its aliases, and refusing the read once either total is past its budget
	a.mu.Lock()
	if !ok {
		if a.added == nil {
			a.added = map[string]collect.Added{}
		}
		a.added[clean] = n
	}
	a.total.Nodes += n.Nodes
	a.total.Bytes += n.Bytes
	over := n != (collect.Added{}) && (a.total.Nodes > collect.MaxBuildAliasNodes || a.total.Bytes > collect.MaxBuildAliasBytes)
	if over && a.over == "" {
		a.over = clean
	}
	a.mu.Unlock()
	if over {
		return nil, &collect.AliasError{Path: clean}
	}
	if data != nil {
		return data, nil
	}
	return r.FileSystem.ReadFile(path)
}

// yamlNamed tells if a file is named like the yaml the read decodes, or like a Kustomization, the files copyTree checks before any build
func yamlNamed(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml", ".json":
		return true
	}
	return collect.IsKustomizationFile(name)
}

// copyTree takes the directory read and copies its regular files into memory under copyRoot, the same files the read walks
// dot-directories, symlinks and files over the manifest cap are left out, so a build can only read what the directory read would
// the copy is refused when a file named like yaml has aliases, or strings holding aliases, expanding past the budget in pkg/collect/aliases.go, or holds anchors and aliases and doesnt parse, so nested aliases cant grow a build to gigabytes, and any other file is checked when kustomize reads it, see ReadFile
// it gives back the nodes and string bytes each file checked adds, by its path in the copy, so the builds can count them against collect.MaxBuildAliasNodes and collect.MaxBuildAliasBytes as kustomize reads them
// the copy is refused when anything in it could make kustomize fetch, since kustomize cant be stopped from fetching once it runs, see the package doc
// kustomize fetches only a path it reads from a Kustomization or a plugin config, so it checks
//   - every Kustomization file for any value kustomize would fetch, a generator's key=url included
//   - every inline generators, transformers or validators entry for a builtin plugin config naming one
//   - every file those entries name the same way, since they can name any file, even one the read skips
//   - and refuses those entries naming a directory, since kustomize builds a directory's configs first, so patches and replacements can write a url into one no check sees
func copyTree(dir string) (filesys.FileSystem, map[string]collect.Added, error) {
	fSys := filesys.MakeFsInMemory()
	added := map[string]collect.Added{}
	// the Kustomization files copied, by their path in the copy, to check their plugin entries once the whole tree is there
	kustomizations := map[string][]byte{}
	// the files refused for their aliases, by their path in the copy, refused once the whole tree is there unless theyre only ever a generator's data
	refused := map[string]error{}
	// the files refused for the aliases in their strings alone, by their path in the copy, refused once the plugin entries are checked unless theyre a plugin config, whose strings collect.CheckPluginConfig counts, or only ever a generator's data
	stringsRefused := map[string]error{}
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
			// checking if its named like yaml and its aliases, or those in its strings, expand past the budget, or it holds anchors and aliases and doesnt parse, if so its refused before kustomize or any check here decodes it, since kustomize's decoders have no cap of their own
			// a Kustomization that doesnt parse is left to collect.CheckKustomization, which refuses it, and its strings are counted there
			// invoking collect.AliasesAdd and collect.FileAdds, theyre defined in pkg/collect/aliases.go
			// a file a generator names as data is never parsed, so a refusal waits for the whole tree, see generatorData
			if yamlNamed(d.Name()) {
				kust := collect.IsKustomizationFile(d.Name())
				n, err := collect.AliasesAdd(path, b)
				// checking its strings when its own aliases pass, a plugin config's strings are counted again in pluginEntries, which then takes the place of this check, see there
				if err == nil && !kust {
					s, serr := collect.StringsAdd(path, b)
					if serr != nil {
						stringsRefused[dst] = serr
					}
					n = n.Plus(s)
				}
				var serr *collect.SyntaxError
				switch {
				case kust && errors.As(err, &serr):
				case err != nil && kust:
					return err
				case err != nil:
					refused[dst] = err
				default:
					added[dst] = n
				}
			}
			// checking if its a Kustomization file, if so its refused when it names anything remote, whether or not the read walked it
			// a Kustomization the read skips, like one under an export's snapshots, can still be loaded by one it builds, so each one in the copy is checked
			// the strings in it kustomize parses as yaml, like an inline patch, add to what it adds each time kustomize reads it
			// invoking collect.CheckKustomization to check it, its defined in pkg/collect/files.go
			if collect.IsKustomizationFile(d.Name()) {
				n, err := collect.CheckKustomization(path, b)
				if err != nil {
					return err
				}
				added[dst] = added[dst].Plus(n)
				kustomizations[dst] = b
			}
			return fSys.WriteFile(dst, b)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	// invoking generatorData for the files a generator names as data, its defined below
	// kustomize copies their bytes into a ConfigMap or Secret as one string, or a string for each line of an env file, so their own aliases never expand, but a replacement whose field path runs into that string parses it, see collect.DataAdds
	// so each counts what its values add when any Kustomization has a replacement or plugin entry, and one only ever a generator's data counts that alone, its own count and any refusal for it dropped, while one also read another way keeps both
	// a Kustomization file is never one, and a file already counted keeps the larger count, so what it adds still counts
	gens, parsed := generatorData(kustomizations)
	for p, use := range gens {
		if _, ok := kustomizations[p]; ok {
			continue
		}
		b, err := fSys.ReadFile(p)
		if err != nil {
			continue
		}
		// invoking dataAdds for what its values add when a replacement could parse them, its defined below
		var n collect.Added
		if use.parsed {
			n, err = use.dataAdds(p, b)
			if err != nil {
				refused[p] = err
				continue
			}
		}
		_, counted := added[p]
		_, isRefused := refused[p]
		switch {
		case counted:
			added[p] = added[p].Max(n)
		case use.only:
			added[p] = n
			delete(refused, p)
			delete(stringsRefused, p)
		case !isRefused:
			// checking a file copyTree didnt check, as ReadFile would, since what it adds as data takes the place of that check, see ReadFile
			// invoking collect.FileAdds, its defined in pkg/collect/aliases.go
			f, ferr := collect.FileAdds(p, b)
			if ferr != nil {
				refused[p] = ferr
				continue
			}
			added[p] = f.Max(n)
		}
	}
	// counting each Kustomization's generator literals the same way, only when a replacement could parse them, in path order so the same one is refused every run
	// invoking collect.LiteralsAdd, its defined in pkg/collect/files.go, and realPath to name the Kustomization in the directory read, its defined below
	if parsed {
		for _, dst := range slices.Sorted(maps.Keys(kustomizations)) {
			n, err := collect.LiteralsAdd(realPath(dir, dst), kustomizations[dst])
			if err != nil {
				return nil, nil, err
			}
			added[dst] = added[dst].Plus(n)
		}
	}
	// refusing a file whose aliases expand past the budget, in path order so the same one is refused every run
	// invoking nearestKustomization to name the directory to render, its defined below, and collect.FileReason to say why, its defined in pkg/collect/aliases.go
	if paths := slices.Sorted(maps.Keys(refused)); len(paths) > 0 {
		return nil, nil, &collect.KustomizeError{Dir: realPath(dir, nearestKustomization(paths[0], kustomizations)), Reason: collect.FileReason(refused[paths[0]], realPath(dir, paths[0]))}
	}
	// checking each Kustomization's plugin entries, in path order so the same one is refused every run
	for _, dst := range slices.Sorted(maps.Keys(kustomizations)) {
		// invoking pluginEntries to check the files its plugin entries name and refuse one naming a directory, its defined below
		if err := pluginEntries(fSys, dir, dst, kustomizations[dst], added, stringsRefused); err != nil {
			return nil, nil, err
		}
	}
	// refusing a file whose strings hold aliases expanding past the budget, in path order so the same one is refused every run
	if paths := slices.Sorted(maps.Keys(stringsRefused)); len(paths) > 0 {
		return nil, nil, &collect.KustomizeError{Dir: realPath(dir, nearestKustomization(paths[0], kustomizations)), Reason: collect.FileReason(stringsRefused[paths[0]], realPath(dir, paths[0]))}
	}
	return fSys, added, nil
}

// nearestKustomization takes a path in the copy and the Kustomization files, by their path in the copy, and gives back the nearest directory at or above it holding one, copyRoot when none does
func nearestKustomization(path string, kustomizations map[string][]byte) string {
	for d := filepath.Dir(path); d != copyRoot && strings.HasPrefix(d, copyRoot); d = filepath.Dir(d) {
		for k := range kustomizations {
			if filepath.Dir(k) == d {
				return d
			}
		}
	}
	return copyRoot
}

// generatorUse is how the Kustomizations name a file for a configMapGenerator or secretGenerator's data, in files, in envs, and if thats the only way any names it
// parsed is set when a replacement could parse its values, since a Kustomization in the copy has a replacements field or a plugin entry, which can be a ReplacementTransformer
type generatorUse struct {
	file, env, only, parsed bool
}

// dataAdds takes a file's path in the copy and contents, and gives back what its values add once a replacement parses them, as a files entry and as an env file, whichever its named as, added
// invoking collect.DataAdds and collect.EnvAdds, theyre defined in pkg/collect/aliases.go
func (u generatorUse) dataAdds(path string, data []byte) (collect.Added, error) {
	var n collect.Added
	if u.file {
		a, err := collect.DataAdds(path, data)
		if err != nil {
			return a, err
		}
		n = a
	}
	if u.env {
		a, err := collect.EnvAdds(path, data)
		if err != nil {
			return a, err
		}
		n = n.Plus(a)
	}
	return n, nil
}

// generatorData takes the Kustomization files, by their path in the copy, and gives back the paths in the copy that a configMapGenerator or secretGenerator names as files or envs, and how, and if a replacement could parse a generator's data, see generatorUse
// kustomize reads those files as bytes, never as yaml, so their aliases never expand, while a path also named as a resource, a patch or anything else is still parsed, so its not only a generator's data
// no path is only a generator's data when any Kustomization has a generators, transformers or validators entry, since a plugin config, in a file or inline, can load any file as a patch or a replacement's source
func generatorData(kustomizations map[string][]byte) (map[string]generatorUse, bool) {
	data, other := map[string]generatorUse{}, map[string]bool{}
	plugins, replacements := false, false
	for dst, b := range kustomizations {
		var k map[string]any
		// checking if it parses, collect.CheckKustomization already refused one that doesnt
		if err := yaml.Unmarshal(b, &k); err != nil {
			continue
		}
		// checking if it has any plugin entry, if so no file is a generator's data alone
		// invoking collect.FieldList so a field kustomize decodes whatever its case, like Transformers, counts too, its defined in pkg/collect/files.go
		for _, field := range collect.PluginFields {
			if len(collect.FieldList(k, field)) > 0 {
				plugins = true
			}
		}
		if len(collect.FieldValues(k, "replacements")) > 0 {
			replacements = true
		}
		at := func(p string) string {
			if filepath.IsAbs(p) {
				return filepath.Clean(p)
			}
			return filepath.Join(filepath.Dir(dst), p)
		}
		// collecting each generator's files, a key=path entry by its path, and envs
		// invoking collect.FieldList and collect.FieldValues so each field counts whatever its case, as kustomize decodes it, theyre defined in pkg/collect/files.go
		for _, field := range generatorFields {
			for _, g := range collect.FieldList(k, field) {
				gen, _ := g.(map[string]any)
				for _, f := range collect.FieldList(gen, "files") {
					if p, _ := f.(string); p != "" {
						if _, after, ok := strings.Cut(p, "="); ok {
							p = after
						}
						u := data[at(p)]
						u.file = true
						data[at(p)] = u
					}
				}
				envs := collect.FieldList(gen, "envs")
				for _, v := range collect.FieldValues(gen, "env") {
					if env, _ := v.(string); env != "" {
						envs = append(envs, env)
					}
				}
				for _, e := range envs {
					if p, _ := e.(string); p != "" {
						u := data[at(p)]
						u.env = true
						data[at(p)] = u
					}
				}
			}
		}
		// collecting every other string in it that could name a file, anywhere but in a generator, so a file named both ways is still checked
		var walk func(v any)
		walk = func(v any) {
			switch t := v.(type) {
			case string:
				if t != "" {
					other[at(t)] = true
				}
			case map[string]any:
				for _, x := range t {
					walk(x)
				}
			case []any:
				for _, x := range t {
					walk(x)
				}
			}
		}
		for key, v := range k {
			if !slices.ContainsFunc(generatorFields, func(f string) bool { return strings.EqualFold(key, f) }) {
				walk(v)
			}
		}
	}
	for p, u := range data {
		u.only = !plugins && !other[p]
		u.parsed = plugins || replacements
		data[p] = u
	}
	return data, plugins || replacements
}

// generatorFields are the Kustomization fields that name a generator's data files
var generatorFields = []string{"configMapGenerator", "secretGenerator"}

// pluginEntries takes the copy, the directory read, a Kustomization file's path in the copy and its contents, and checks each generators, transformers or validators entry naming something in the copy
// a file it names is refused when it holds a builtin plugin config naming anything kustomize would fetch, and a directory it names is refused outright
// kustomize builds such a directory before configuring the plugins in it, so its patches, replacements or generators can write a url into a config that no check of the files ever sees
// what a file it names adds once kustomize parses it, the strings in it kustomize parses as yaml included, goes in added by its path in the copy
// a file it names is dropped from stringsRefused, since collect.CheckPluginConfig counts its strings too, past where collect.StringsAdd does
func pluginEntries(fSys filesys.FileSystem, dir, dst string, data []byte, added map[string]collect.Added, stringsRefused map[string]error) error {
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
	// invoking collect.FieldList so a field kustomize decodes whatever its case, like Transformers, is checked too, its defined in pkg/collect/files.go
	for _, field := range collect.PluginFields {
		for _, e := range collect.FieldList(k, field) {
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
				// invoking collect.CheckPluginConfig to refuse a builtin plugin config naming anything remote, its defined in pkg/collect/files.go
				// what it adds counts its own aliases too, so it takes the place of the file's own count
				n, err := collect.CheckPluginConfig(kdir, field, redact.ShownURL(entry), b)
				if err != nil {
					return err
				}
				added[target] = n
				delete(stringsRefused, target)
			}
		}
	}
	return nil
}

// Build takes the directory read and the Kustomization files in it, and builds each one on a single in-memory copy of the directory, a collect.Builder
// copyTree refuses anything kustomize could fetch first, the copy holds only the directory's own files, and plugins and Helm stay off
// the nodes and string bytes aliases add are counted across all the builds, so the files they read cant add past collect.MaxBuildAliasNodes or collect.MaxBuildAliasBytes between them
func Build(dir string, files []string) ([]collect.Built, error) {
	// invoking copyTree for the in-memory copy, its defined above
	fSys, added, err := copyTree(dir)
	if err != nil {
		return nil, err
	}
	aliases := &aliasCount{added: added}
	var builds []collect.Built
	// building each Kustomization in turn
	for _, file := range files {
		// invoking buildOne to build it, its defined below
		b, err := buildOne(fSys, aliases, dir, file)
		if err != nil {
			return nil, err
		}
		builds = append(builds, b)
	}
	return builds, nil
}

// buildOne takes the in-memory copy, the count of nodes aliases add so far, the directory read and a Kustomization file, and gives back what kustomize builds from it and the files it read
func buildOne(fSys filesys.FileSystem, aliases *aliasCount, dir, file string) (collect.Built, error) {
	rel, err := filepath.Rel(dir, filepath.Dir(file))
	if err != nil {
		return collect.Built{}, err
	}
	rec := &recordingFS{FileSystem: fSys, read: map[string]bool{}, aliases: aliases}
	var resMap resmap.ResMap
	// running kustomize with its default options, plugins and Helm off and loads limited to the Kustomization's root
	// invoking offline so any request it makes fails without touching the network, its defined in offline.go
	fetched, err := offline(func() (err error) {
		resMap, err = krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(rec, filepath.Join(copyRoot, rel))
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
	// checking if a read took the nodes or bytes aliases add past the budget, or was refused by its own check, if so its refused naming the file, whatever kustomize made of the failed read
	aliases.mu.Lock()
	over, refused := aliases.over, aliases.refused
	aliases.mu.Unlock()
	// invoking realPath to name the file in the directory read, its defined below, and collect.FileReason to say why, its defined in pkg/collect/aliases.go
	var aerr *collect.AliasError
	var serr *collect.SyntaxError
	switch {
	case errors.As(refused, &aerr):
		return collect.Built{}, &collect.KustomizeError{Dir: filepath.Dir(file), Reason: collect.FileReason(refused, realPath(dir, aerr.Path))}
	case errors.As(refused, &serr):
		return collect.Built{}, &collect.KustomizeError{Dir: filepath.Dir(file), Reason: collect.FileReason(refused, realPath(dir, serr.Path))}
	}
	if over != "" {
		return collect.Built{}, &collect.KustomizeError{Dir: filepath.Dir(file), Reason: collect.BuildAliasReason + ", once it reads " + realPath(dir, over)}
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

// realPath takes the directory read and a path in the copy, and gives back the path of the file it copies
func realPath(dir, path string) string {
	r, _ := filepath.Rel(copyRoot, path)
	return filepath.Join(dir, r)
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
