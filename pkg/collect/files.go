// collects manifests from a directory instead of a cluster, for export --from-dir
// it reads every yaml and json file in the tree, skipping what isnt a manifest, building a Kustomization that changes its files and refusing one that would fetch anything
// a document with no apiVersion or kind, like a chart's values.yaml or a tool's config.json, is skipped with a warning for its file, a yaml syntax error still stops the read

package collect

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/kustomize/kyaml/kio"
	"sigs.k8s.io/kustomize/kyaml/resid"
	kyaml "sigs.k8s.io/kustomize/kyaml/yaml"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// FileSource reads the manifests in a directory, a value type with no client and no state
type FileSource struct {
	// the directory to read
	Dir string
	// Build builds a Kustomization that changes its files, kbuild.Build in pkg/collect/kbuild, when nil such a Kustomization is refused
	Build Builder
}

// manifestPaths lists the manifest files under f.Dir and the Kustomizations to build, refusing one that would fetch anything or read outside the directory
func (f FileSource) manifestPaths() (paths, builds []string, err error) {
	// walking the tree, the func below decides for each entry
	err = filepath.WalkDir(f.Dir, func(path string, d fs.DirEntry, err error) error {

		if err != nil {
			return err
		}
		// checking if its a symlink, if so its not followed since it could lead out of the directory read
		// WalkDir follows none to directories, this covers files
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		// checking if its a dot-directory like .git or .github, if so its skipped so Dir can be a repository checkout
		if d.IsDir() && path != f.Dir && strings.HasPrefix(d.Name(), ".") {
			return fs.SkipDir
		}
		// checking if its one of an export's own records beside its clusters/, the snapshots and verify reports, which arent manifests
		if d.IsDir() && exportRecords[d.Name()] {
			// checking if theres a clusters/ beside it, if so its an export's and its skipped
			if fi, err := os.Stat(filepath.Join(filepath.Dir(path), "clusters")); err == nil && fi.IsDir() {
				return fs.SkipDir
			}
		}
		// invoking exportOwnDir to check if its a directory an export writes for people and tools in a cluster's directory, which isnt manifests, its defined below
		if d.IsDir() && exportOwnDir(path) {
			return fs.SkipDir
		}
		// checking if its a Kustomization file, a Kustomization that only lists files in the tree builds exactly those files, so its skipped
		// one that changes them (patches, a namespace, images, generators) is built with kustomize, and one that pulls in anything remote or from outside the tree, or renders Helm, is refused
		if !d.IsDir() && kustomizationFiles[d.Name()] {
			// invoking kustomization to tell if it builds anything other than its files, its defined below
			reason, build, err := f.kustomization(path)
			if err != nil {
				return err
			}
			// checking if it has to be built and theres no builder, if so its refused with why it has to be
			if build != "" && f.Build == nil {
				reason = build
			}
			// checking if it gave a reason, if so the directory is refused with a KustomizeError
			if reason != "" {
				return &KustomizeError{Dir: filepath.Dir(path), Reason: reason, Helm: strings.HasSuffix(reason, helmReason)}
			}
			// checking if it builds something other than its files, if so its built later
			if build != "" {
				builds = append(builds, path)
			}
			return nil
		}
		// checking the extension, yaml and json files are manifests
		switch filepath.Ext(path) {
		case ".yaml", ".yml", ".json":
			// checking its not a directory named like shop.yaml
			if !d.IsDir() {
				paths = append(paths, path)
			}
		}
		return nil
	})
	return paths, builds, err
}

// Collect reads every manifest under f.Dir, it makes FileSource a Collector
// runtime state kinds are left out with an info finding, objects with no name with a warning, files holding documents that arent Kubernetes objects with a warning each, namespaced objects with no namespace go to the default namespace, and Kustomization files are dropped since theyre not cluster objects
func (f FileSource) Collect(ctx context.Context) (*Result, error) {
	// invoking manifestPaths to find the files and the Kustomizations to build, its defined above
	paths, builds, err := f.manifestPaths()
	if err != nil {
		return nil, err
	}
	// invoking renderAll to build the Kustomizations with f.Build, its defined in render.go
	renders, err := f.renderAll(builds)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	// invoking leftOutFindings to drop the files the builds read or leave out, its defined in render.go
	paths, res.Findings = f.leftOutFindings(renders, paths)
	built := map[string][]byte{}
	// adding each build under its Kustomization file's path, so its objects come out in path order with the files
	for _, r := range renders {
		built[r.File] = r.Output
		paths = append(paths, r.File)
	}
	// sorting the paths so the objects come out in the same order every run
	sort.Strings(paths)

	skipped := map[string]int{}
	// counts the objects with no name, which kubectl create names from generateName, so theyre not objects a directory can hold
	unnamed := 0
	// reading each file in order
	for _, path := range paths {
		// checking if the context was cancelled, between files
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// invoking readFile to decode the file's objects, or decodeManifests for what a Kustomization built, both defined below
		var objs []*resource.Object
		var notObjects int
		if out, ok := built[path]; ok {
			objs, notObjects, err = decodeManifests(bytes.NewReader(out))
		} else {
			objs, notObjects, err = readFile(path)
		}

		// checking if the file couldnt be read, if so the first bad file is a terminal error with its path, unlike ClusterCollector which only warns
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		// checking if the file held documents that arent Kubernetes objects, if so one warning names the file, never its content
		if notObjects > 0 {
			// invoking relPath to name the file from the directory read, its defined below
			nf := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "NOT_MANIFEST_SKIPPED",
				"%s skipped in %s, with no apiVersion or kind %s", text.Plural(notObjects, "document", "documents"), f.relPath(path), text.Word(notObjects, "it's not a Kubernetes object", "they're not Kubernetes objects"))
			// the count as a field, so a reader doesnt parse the message
			nf.Count = int32(notObjects)
			res.Findings = append(res.Findings, nf)
		}
		// sorting each object into kept, skipped or dropped
		for _, o := range objs {
			gk := o.GroupVersionKind().GroupKind()
			// checking which of those it is
			switch {
			case gk.Group == kustomizeGroup:
				// Kustomization and Component files describe how to build manifests, theyre not cluster objects
			case DefaultSkipKind(gk):
				// invoking DefaultSkipKind for the same runtime state types the cluster collector skips, its defined in cluster.go
				skipped[gk.Kind]++
			case o.GetName() == "":
				// an object with no name would be written as <kind>/.yaml, which kustomize refuses, failing the whole export's build
				unnamed++
			default:
				res.Objects = append(res.Objects, o)
			}
		}
	}
	// invoking defaultNamespaces to give namespaced objects with no namespace the default one, as kubectl apply would, its defined in scope.go
	res.Findings = append(res.Findings, defaultNamespaces(res.Objects)...)
	kinds := make([]string, 0, len(skipped))
	// collecting the skipped kinds, to sort them for a stable order
	for k := range skipped {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	// adding one info finding per skipped kind
	for _, k := range kinds {
		// invoking resource.NewFinding to build it, its defined in pkg/resource/resource.go, and objectsWord for the wording, its defined below
		sf := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "RUNTIME_STATE_SKIPPED",
			"%d %s %s not exported: the cluster writes this kind itself", skipped[k], k, objectsWord(skipped[k]))
		// the count and the kind as fields, so a reader doesnt parse the message
		sf.Count, sf.Kinds = int32(skipped[k]), []string{k}
		res.Findings = append(res.Findings, sf)
	}
	// checking if any object had no name, if so one warning says how many were left out
	if unnamed > 0 {
		uf := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "UNNAMED_SKIPPED",
			"%d %s no metadata.name, not exported: kubectl create names them from generateName, so an export can't apply them", unnamed, unnamedWord(unnamed))
		// the count as a field, so a reader doesnt parse the message
		uf.Count = int32(unnamed)
		res.Findings = append(res.Findings, uf)
	}
	return res, nil
}

// relPath gives back path from the directory read, with forward slashes, or path itself when it isnt under it
func (f FileSource) relPath(path string) string {
	rel, err := filepath.Rel(f.Dir, path)
	// checking if it cant be made relative, if so the path is given as is
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}

// unnamedWord gives back "object has" or "objects have", for a count
func unnamedWord(n int) string {
	// checking if its exactly one, if so its singular
	if n == 1 {
		return "object has"
	}
	return "objects have"
}

// kustomizeGroup is the api group of Kustomization and Component, which describe a build and arent cluster objects
const kustomizeGroup = "kustomize.config.k8s.io"

// kustomizationFiles are the file names kustomize reads a directory's Kustomization from
var kustomizationFiles = map[string]bool{"kustomization.yaml": true, "kustomization.yml": true, "Kustomization": true}

// exportRecords are the directories setdrift writes at an export's root beside clusters/, export's snapshots and verify's reports
var exportRecords = map[string]bool{"snapshots": true, "verify": true}

// KustomizeError means the directory to read holds a Kustomization the read wont build, since it would fetch something, render Helm or read outside the directory, or theres no Build, so it must be rendered before it can be exported
// Dir is the Kustomization's directory, Reason says what it pulls in or renders, and Helm is set when it renders a Helm chart, which kubectl kustomize only does with --enable-helm
type KustomizeError struct {
	Dir, Reason string
	Helm        bool
}

// Error builds the message, with the kubectl kustomize command that renders the directory
func (e *KustomizeError) Error() string {
	flag := ""
	// checking if it renders Helm, if so the command needs the flag that turns Helm on
	if e.Helm {
		flag = " --enable-helm"
	}
	return fmt.Sprintf("%s is a Kustomize directory the read won't build (%s); "+
		"render it into a directory of its own and export that, e.g. kubectl kustomize%s %s > rendered/all.yaml", e.Dir, e.Reason, flag, e.Dir)
}

// helmReason ends the reason a Kustomization that renders Helm is refused
const helmReason = ", which renders a Helm chart, and the read never runs helm"

// helmFields are the Kustomization fields that render a Helm chart, which runs helm and can fetch the chart, so theyre refused
var helmFields = map[string]bool{"helmCharts": true, "helmGlobals": true, "helmChartInflationGenerator": true}

// kustomization reads the Kustomization at path, and gives back why its refused, or why it builds something other than the files in the tree and so has to be built
// its refused when it doesnt parse, renders Helm, names anything kustomize would fetch remotely, or lists a resource outside the directory read
func (f FileSource) kustomization(path string) (reason, build string, err error) {
	data, err := os.ReadFile(path) //#nosec G304 -- a Kustomization in the directory the user named
	if err != nil {
		return "", "", err
	}
	// checking if its yaml aliases expand past the budget, if so its refused before it decodes, since the decode copies an aliased string once per alias
	// one whose anchors and aliases cant be counted, since it doesnt parse, is refused as one that doesnt parse
	// invoking aliasesAdd to check it, its defined in aliases.go
	if _, err := aliasesAdd(data); err != nil {
		return aliasRefusal(err), "", nil
	}
	var k map[string]any
	// checking if it parses, one that doesnt is refused rather than guessed at
	if err := yaml.Unmarshal(data, &k); err != nil {
		return notParse, "", nil
	}
	var helm, other []string
	// collecting each top-level key beyond the ones that only list files, and the ones that render Helm
	for key := range k {
		// checking if its one of apiVersion, kind, metadata or resources, anything else changes the build
		switch {
		// invoking isAnyField so a key kustomize takes as a Helm field, whatever its case, counts, its defined below
		case isAnyField(key, helmFields):
			helm = append(helm, key)
		case key == "apiVersion", key == "kind", key == "metadata", key == "resources":
		default:
			other = append(other, key)
		}
	}
	// checking if it renders Helm, if so its refused, since rendering never runs helm or fetches a chart
	if len(helm) > 0 {
		sort.Strings(helm)
		return "it sets " + strings.Join(helm, ", ") + helmReason, "", nil
	}
	// invoking remoteReason to check if it names anything kustomize would fetch, its defined below
	if reason := remoteReason(k); reason != "" {
		return reason, "", nil
	}
	resources, _ := k["resources"].([]any)
	root, err := filepath.Abs(f.Dir)
	if err != nil {
		return "", "", err
	}
	var listed []string
	// checking each listed resource stays inside the directory read
	for _, r := range resources {
		ref, _ := r.(string)
		listed = append(listed, filepath.Clean(filepath.FromSlash(ref)))
		abs, err := filepath.Abs(filepath.Join(filepath.Dir(path), ref))
		// checking if the path cant be resolved, if so its refused as pulled in
		// invoking redact.ShownURL so a credential in the ref never reaches the message, its defined in pkg/redact/url.go
		if err != nil {
			return "it pulls in " + redact.ShownURL(ref), "", nil
		}
		// checking if the path leads outside the directory read
		if rel, err := filepath.Rel(root, abs); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "it pulls in " + redact.ShownURL(ref) + ", outside the directory read", "", nil
		}
	}
	// checking if any other key is set, if so it changes its files and is built
	if len(other) > 0 {
		sort.Strings(other)
		return "", "it sets " + strings.Join(other, ", "), nil
	}
	// invoking leftOut to find manifests under the Kustomization that it doesnt list, if so its built so they stay out as kubectl kustomize leaves them out, its defined below
	missing, err := leftOut(filepath.Dir(path), listed, root)
	return "", missing, err
}

// remoteReason takes a parsed Kustomization and gives back why its refused when it names anything kustomize would fetch, empty when it names nothing remote
func remoteReason(k map[string]any) string {
	// invoking kube.KustomizeRemoteValue to find a value in any field kustomize would fetch remotely, by kustomize's own rules, its defined in internal/kube/kube.go
	// invoking shownRef so a credential in the ref never reaches the message, its defined below
	if ref, ok := kube.KustomizeRemoteValue(k); ok {
		return "it pulls in " + shownRef(ref) + ", and the read never fetches anything"
	}
	return ""
}

// shownRef takes a value kustomize would fetch and gives back how its named in a message, with redact.ShownURL so a credential never shows, defined in pkg/redact/url.go
// only the url is shown, cut out by kube.KustomizeRemoteToken, so a generator's key=url entry or an inline config on one line never shows the rest of the value, its defined in internal/kube/kube.go
func shownRef(ref string) string {
	return redact.ShownURL(kube.KustomizeRemoteToken(ref))
}

// IsKustomizationFile tells if a file name is one kustomize reads a directory's Kustomization from
func IsKustomizationFile(name string) bool {
	return kustomizationFiles[name]
}

// RefuseRemote takes a Kustomization file's path and contents, and gives back a KustomizeError when it doesnt parse or names anything kustomize would fetch
// a Builder runs it on every Kustomization file it can load, so one the read skips, like one under an export's snapshots, still never fetches anything
func RefuseRemote(path string, data []byte) error {
	// invoking CheckKustomization, its defined below
	_, err := CheckKustomization(path, data)
	return err
}

// CheckKustomization is RefuseRemote, and also gives back what the strings in the Kustomization add once kustomize parses them as yaml, an inline patch or plugin config, each time one appears
// a Builder counts that against MaxBuildAliasNodes and MaxBuildAliasBytes each time kustomize reads the file, with what the file's own aliases add, so many inline patches each under the budget cant add past it between them
func CheckKustomization(path string, data []byte) (Added, error) {
	// checking if its yaml aliases expand past the budget, if so its refused before it decodes, since the decode copies an aliased string once per alias
	// one whose anchors and aliases cant be counted, since it doesnt parse, is refused as one that doesnt parse
	// invoking aliasesAdd to check it, its defined in aliases.go, and aliasRefusal to say why, its defined below
	if _, err := aliasesAdd(data); err != nil {
		return Added{}, &KustomizeError{Dir: filepath.Dir(path), Reason: aliasRefusal(err)}
	}
	var k map[string]any
	// checking if it parses, one that doesnt is refused rather than guessed at
	if err := yaml.Unmarshal(data, &k); err != nil {
		return Added{}, &KustomizeError{Dir: filepath.Dir(path), Reason: notParse}
	}
	// invoking remoteReason to check if it names anything remote, its defined above
	if reason := remoteReason(k); reason != "" {
		return Added{}, &KustomizeError{Dir: filepath.Dir(path), Reason: reason}
	}
	// checking each field for a string kustomize parses as yaml, like a patch or an inline plugin config, whose aliases expand past the budget, in key order so the same one is refused every run
	// invoking valueAdds to check its strings as they decode, before kustomize or pluginRemote parses them, and count what they add, its defined in aliases.go
	seen := checked{}
	var added Added
	for _, key := range slices.Sorted(maps.Keys(k)) {
		a, over := valueAdds(k[key], nestedDepth, seen)
		// invoking parsedAdds to count the nodes the strings kustomize parses are written with, each time one appears, an alias naming it included, its defined in aliases.go
		if !over {
			var p Added
			p, over = parsedAdds(key, k[key], nestedDepth, seen)
			a = a.Plus(p)
		}
		if over {
			// invoking fieldName so a key thats not a Kustomization field, which could be anything, never reaches the message, its defined below
			return Added{}, &KustomizeError{Dir: filepath.Dir(path), Reason: fieldName(key) + " holds a string" + aliasReason}
		}
		added = added.Plus(a)
	}
	// checking each generators, transformers and validators entry written inline, a plugin config kustomize configures with the same loader, so a path in it is fetched like one in the Kustomization
	// invoking FieldList so a field kustomize decodes whatever its case, like Transformers, is checked too, its defined below
	for _, field := range PluginFields {
		for _, e := range FieldList(k, field) {
			s, _ := e.(string)
			// invoking pluginRemote to find a builtin plugin config in the entry that names anything remote, its defined below
			if ref, ok := pluginRemote([]byte(s)); ok {
				return Added{}, &KustomizeError{Dir: filepath.Dir(path), Reason: "its " + field + " hold a plugin config that pulls in " + shownRef(ref) + ", and the read never fetches anything"}
			}
		}
	}
	return added, nil
}

// LiteralsAdd takes a Kustomization file's path and contents, and gives back what its generators' literals add once a replacement parses them, and a KustomizeError when thats past the budget
// a literal's value past the first = kustomize copies into a ConfigMap or Secret, where a replacement can parse it, so its counted as a resource's string is, not as the key=value string written here
// its only for a tree where a replacement can parse them, one with a replacements field or a plugin entry, as a generator's files and envs are, so a literal past the budget builds where nothing parses it
// one that doesnt parse adds nothing, CheckKustomization refuses it
func LiteralsAdd(path string, data []byte) (Added, error) {
	var k map[string]any
	if err := yaml.Unmarshal(data, &k); err != nil {
		return Added{}, nil
	}
	var added Added
	// invoking FieldList so a field kustomize decodes whatever its case counts too, and literalValue for the value kustomize makes, theyre defined below, and DataAdds to count it, its defined in aliases.go
	for _, field := range []string{"configMapGenerator", "secretGenerator"} {
		for _, g := range FieldList(k, field) {
			gen, _ := g.(map[string]any)
			for _, l := range FieldList(gen, "literals") {
				s, _ := l.(string)
				v, ok := literalValue(s)
				if !ok {
					continue
				}
				a, err := DataAdds(path, []byte(v))
				added = added.Plus(a)
				if err != nil || added.past(Added{Nodes: MaxBuildAliasNodes, Bytes: MaxBuildAliasBytes}) {
					return Added{}, &KustomizeError{Dir: filepath.Dir(path), Reason: "its " + field + " field holds a string" + aliasReason}
				}
			}
		}
	}
	return added, nil
}

// literalValue takes a generator's literal, key=value, and gives back the value kustomize makes of it, past the first = with a matching pair of quotes around it taken off, see parseLiteralSource in sigs.k8s.io/kustomize/api/kv, and false when it has no =
func literalValue(s string) (string, bool) {
	_, v, ok := strings.Cut(s, "=")
	if !ok {
		return "", false
	}
	if len(v) >= 2 && v[0] == v[len(v)-1] && (v[0] == '"' || v[0] == '\'') {
		v = v[1 : len(v)-1]
	}
	return v, true
}

// notParse is the reason a Kustomization that doesnt parse is refused
const notParse = "it does not parse"

// aliasRefusal takes the error aliasesAdd gave back for a Kustomization, and gives back the reason its refused, one that doesnt parse as one that doesnt parse
func aliasRefusal(err error) string {
	var perr *parseError
	if errors.As(err, &perr) {
		return notParse
	}
	return "its yaml aliases" + aliasBudget
}

// kustomizationFields are the top-level fields of a Kustomization, as kustomize's types.Kustomization has them
var kustomizationFields = map[string]bool{
	"apiVersion": true, "kind": true, "metadata": true, "bases": true, "buildMetadata": true, "commonAnnotations": true, "commonLabels": true,
	"components": true, "configMapGenerator": true, "configurations": true, "crds": true, "generatorOptions": true, "generators": true,
	"helmChartInflationGenerator": true, "helmCharts": true, "helmGlobals": true, "imageTags": true, "images": true, "labels": true,
	"namePrefix": true, "nameSuffix": true, "namespace": true, "openapi": true, "patches": true, "patchesJson6902": true,
	"patchesStrategicMerge": true, "replacements": true, "replicas": true, "resources": true, "secretGenerator": true,
	"sortOptions": true, "transformers": true, "validators": true, "vars": true,
}

// fieldName takes a top-level key of a Kustomization, and gives back how a message names it, by name when its a Kustomization field, otherwise only as a field, since a key can be anything, a secret pasted in included
// a key kustomize decodes as a field whatever its case, like Transformers, is named as the field, see isField below
func fieldName(key string) string {
	for f := range kustomizationFields {
		if isField(key, f) {
			return "its " + f + " field"
		}
	}
	return "a field"
}

// aliasReason ends the reason yaml in a Kustomization or plugin config is refused when its aliases expand past the budget, see added in aliases.go
const aliasReason = " whose yaml aliases" + aliasBudget

// PluginFields are the Kustomization fields that name plugin configs, as files, directories or inline documents
var PluginFields = []string{"generators", "transformers", "validators"}

// FieldValues takes a decoded Kustomization, or a part of one kustomize decodes the same way, like a generator, and a field name, and gives back the value of each key kustomize takes as that field, in key order
// kustomize decodes a Kustomization as json, and json matches a key to a field ignoring case, so Transformers is transformers too, and a key written twice that way is checked both times
func FieldValues(m map[string]any, name string) []any {
	var values []any
	for _, key := range slices.Sorted(maps.Keys(m)) {
		// invoking isField, its defined below
		if isField(key, name) {
			values = append(values, m[key])
		}
	}
	return values
}

// FieldList is FieldValues, giving back the items of each value that is a list, in turn, like the entries of a plugin field
func FieldList(m map[string]any, name string) []any {
	var items []any
	// invoking FieldValues, its defined above
	for _, v := range FieldValues(m, name) {
		list, _ := v.([]any)
		items = append(items, list...)
	}
	return items
}

// isField tells if kustomize decodes a key as the field name, matched the way encoding/json does, whose foldName is strings.EqualFold, so ſ matches s and the Kelvin sign matches k
func isField(key, name string) bool {
	return strings.EqualFold(key, name)
}

// isAnyField tells if kustomize decodes a key as any of fields, see isField
func isAnyField(key string, fields map[string]bool) bool {
	for f := range fields {
		if isField(key, f) {
			return true
		}
	}
	return false
}

// RefusePluginConfig takes a Kustomization's directory, the plugin field and entry naming a file, and the file's contents, and gives back a KustomizeError when it holds a builtin plugin config that names anything kustomize would fetch
// kustomize loads the paths in a plugin config, like a PatchTransformer's path or a ConfigMapGenerator's files, with the loader that downloads http and https
// a Builder runs it on every file a generators, transformers or validators entry names, even one the read skips, and every byte of it is parsed, since kustomize decodes utf-16 too
func RefusePluginConfig(dir, field, entry string, data []byte) error {
	// invoking CheckPluginConfig, its defined below
	_, err := CheckPluginConfig(dir, field, entry, data)
	return err
}

// CheckPluginConfig is RefusePluginConfig, and also gives back what the file adds once kustomize parses it, its own aliases and those of the strings in it kustomize parses as yaml, like a PatchTransformer's patch
// a Builder counts that against MaxBuildAliasNodes and MaxBuildAliasBytes each time kustomize reads the file
func CheckPluginConfig(dir, field, entry string, data []byte) (Added, error) {
	// invoking stringAdds to refuse a file whose aliases expand past the budget, or that holds a string kustomize parses as yaml whose aliases do, before pluginRemote decodes it, and count what it adds, its defined in aliases.go
	added, over := stringAdds(string(data), nestedDepth, checked{})
	if over {
		// checking if it holds anchors and aliases and doesnt parse, if so its refused as one that doesnt parse, since what they add cant be counted
		// invoking aliasesAdd again, only for a config refused, its defined in aliases.go
		var perr *parseError
		if _, err := aliasesAdd(data); errors.As(err, &perr) {
			return Added{}, &KustomizeError{Dir: dir, Reason: "its " + field + " name " + filepath.Base(entry) + ", a plugin config that holds yaml anchors and aliases and doesn't parse"}
		}
		return Added{}, &KustomizeError{Dir: dir, Reason: "its " + field + " name " + filepath.Base(entry) + ", a plugin config" + aliasReason}
	}
	// invoking pluginRemote to find a builtin plugin config in the file that names anything remote, its defined below
	if ref, ok := pluginRemote(data); ok {
		return Added{}, &KustomizeError{Dir: dir, Reason: "its " + field + " name " + filepath.Base(entry) + ", a plugin config that pulls in " + shownRef(ref) + ", and the read never fetches anything"}
	}
	return added, nil
}

// pluginRemote takes yaml or json documents and gives back the first value kustomize would fetch in any builtin plugin config among them, at any depth, so one inside a List counts too
// it parses with kio.FromBytes, the parser kustomize reads plugin configs with, so a file it cant parse gives back nothing here
// kustomize can still differ, by a document that decodes there but not here, so this is a first check that names the url, and the build's network backstop in pkg/collect/kbuild refuses any fetch it misses
func pluginRemote(data []byte) (string, bool) {
	nodes, err := kio.FromBytes(data)
	if err != nil {
		return "", false
	}
	// checking each document
	for _, n := range nodes {
		var v any
		// decoding it, a document that doesnt decode isnt a config kustomize can use
		if err := n.YNode().Decode(&v); err != nil {
			continue
		}
		// invoking builtinRemote to search it, its defined below
		if ref, ok := builtinRemote(v); ok {
			return ref, true
		}
	}
	return "", false
}

// builtinRemote searches a decoded document for a builtin plugin config, and gives back the first value in one that kustomize would fetch
// kustomize takes a config as builtin when its group is empty and its version is builtin, so apiVersion builtin or /builtin, see isBuiltin below
func builtinRemote(v any) (string, bool) {
	// checking what kind of value it is, a mapping is checked and searched, a list is searched
	switch v := v.(type) {
	case map[string]any:
		// checking if its a builtin config, if so kube.KustomizeRemoteValue finds a value kustomize would fetch in it, its defined in internal/kube/kube.go
		if av, _ := v["apiVersion"].(string); isBuiltin(av) {
			if ref, ok := kube.KustomizeRemoteValue(v); ok {
				return ref, true
			}
		}
		// searching each value, in key order so the answer is the same every run
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if ref, ok := builtinRemote(v[key]); ok {
				return ref, true
			}
		}
	case map[any]any:
		// a mapping with a key that isnt a string is searched with its keys as strings
		m := make(map[string]any, len(v))
		for key, child := range v {
			m[fmt.Sprint(key)] = child
		}
		return builtinRemote(m)
	case []any:
		// searching each item
		for _, child := range v {
			if ref, ok := builtinRemote(child); ok {
				return ref, true
			}
		}
	}
	return "", false
}

// isBuiltin tells if an apiVersion is a builtin plugin's, as kustomize's isBuiltinPlugin does in api/internal/plugins/loader, an empty group and the version builtin
// invoking resid.ParseGroupVersion to split it the way kustomize does, its defined in kyaml/resid/gvk.go
func isBuiltin(apiVersion string) bool {
	group, version := resid.ParseGroupVersion(apiVersion)
	return group == "" && version == "builtin"
}

// exportOwnDirs are the directories setdrift export writes in a cluster's directory for people and tools, not manifests, kustomize.ProfileDir in pkg/emit/kustomize/profile.go
// translations holds translate's overlays for other platforms, patches of the export's own manifests, not more of them
var exportOwnDirs = map[string]bool{"cluster_profile": true, "translations": true}

// exportOwnDir tells if a directory is one an export writes in a cluster's directory for people and tools, found by its name and the export marker beside it
func exportOwnDir(path string) bool {
	// checking the name first, then if the directory it is in is an export's cluster directory
	if !exportOwnDirs[filepath.Base(path)] {
		return false
	}
	_, err := os.Stat(filepath.Join(filepath.Dir(path), exportMarker))
	return err == nil
}

// exportMarker is the file setdrift export writes in each cluster's directory, kustomize.ExportInfoFile in pkg/emit/kustomize/exportinfo.go, named here so collect doesnt depend on the emitter
const exportMarker = ".setdrift-export"

// leftOut takes a Kustomization's directory, the paths its resources list and the directory read, and names the first manifest file under it that the list leaves out
// a Kustomization that leaves a file out is built, so the file stays out as with kubectl kustomize
// a subdirectory with a Kustomization of its own is a separate kustomize root, checked on its own, so its skipped here
// inside a setdrift export the check is skipped, an export leaves its ExternalSecrets, secret store and platform sets out of its Kustomizations on purpose
func leftOut(dir string, listed []string, root string) (string, error) {
	// invoking inExport to check if the Kustomization belongs to a setdrift export, its defined below
	if inExport(dir, root) {
		return "", nil
	}
	// covered tells if a path under dir is listed itself or sits under a listed directory
	covered := func(rel string) bool {
		// checking each listed path for this one or a directory holding it
		for _, l := range listed {
			// checking if its the listed path or under it
			if rel == l || strings.HasPrefix(rel, l+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}
	var missing string
	// walking everything under the Kustomization's directory for a manifest it doesnt list
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// checking if its a directory below the top
		if d.IsDir() && path != dir {
			// checking if its a dot-directory or an export's own directory, which the directory read skips, or has a Kustomization of its own, if so its not this one's to list
			// invoking exportOwnDir for the export's own directories, its defined above
			if strings.HasPrefix(d.Name(), ".") || exportOwnDir(path) || hasKustomization(path) {
				return fs.SkipDir
			}
			return nil
		}
		// checking if its a manifest file, other files are never read
		switch filepath.Ext(path) {
		case ".yaml", ".yml", ".json":
		default:
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		// checking if its a Kustomization file itself or listed, if not the Kustomization leaves it out
		if kustomizationFiles[d.Name()] || covered(rel) {
			return nil
		}
		// invoking exportable to check if the file holds anything the read would export, a Component or other kustomize file doesnt, its defined below
		if !exportable(path) {
			return nil
		}
		missing = rel
		return fs.SkipAll
	})
	// checking if the walk failed or found every manifest listed, if so the error goes back as is with no reason
	if err != nil || missing == "" {
		return "", err
	}
	return "it leaves out " + filepath.ToSlash(missing) + ", which would still be read", nil
}

// exportable tells if a manifest file holds an object the directory read would export, anything but kustomize's own kinds like Component
// a file that doesnt read counts as exportable, the read reports it as it goes
func exportable(path string) bool {
	// invoking readFile to decode the file the way the read does, its defined below
	objs, _, err := readFile(path)
	if err != nil {
		return true
	}
	// checking each object for one outside kustomize's own group
	for _, o := range objs {
		// checking if its a cluster object, if so the file would be exported
		if o.GroupVersionKind().Group != kustomizeGroup {
			return true
		}
	}
	return false
}

// hasKustomization tells if a directory holds a Kustomization file at its top
func hasKustomization(dir string) bool {
	// checking each name a Kustomization file can have
	for name := range kustomizationFiles {
		// checking if a file of that name is there
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

// inExport tells if dir is inside a setdrift export's cluster directory, found by its marker file in dir or a directory above it, up to the directory read
func inExport(dir, root string) bool {
	// walking up from dir to the directory read
	for d := dir; ; d = filepath.Dir(d) {
		// checking if the marker is here, if so its an export
		if _, err := os.Stat(filepath.Join(d, exportMarker)); err == nil {
			return true
		}
		// checking if the walk reached the directory read or the top of the filesystem, if so its not an export
		if rel, err := filepath.Rel(root, d); err != nil || rel == "." || d == filepath.Dir(d) {
			return false
		}
	}
}

// objectsWord gives back "object was" or "objects were", for a count
func objectsWord(n int) string {
	// checking if its exactly one, if so its singular
	if n == 1 {
		return "object was"
	}
	return "objects were"
}

// maxManifestFile caps the size of one manifest file, far above any real one (kubernetes caps an object at about 1.5 MiB), low enough that a stray huge file cant exhaust memory
const maxManifestFile = 64 << 20

// readFile reads the objects in a yaml or json file, each document as an object or a List of them, and counts the documents that arent Kubernetes objects
func readFile(path string) ([]*resource.Object, int, error) {
	file, err := os.Open(path) //#nosec G304 -- a file in the directory the user named with --from-dir
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	fi, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	// checking if the file is over the cap, if so its a terminal error before reading it
	if fi.Size() > maxManifestFile {
		return nil, 0, fmt.Errorf("%d MiB, more than a manifest file can be (%d MiB)", fi.Size()>>20, maxManifestFile>>20)
	}
	// reading it whole, limited in case it grows while being read, so its aliases are checked before anything decodes it
	data, err := io.ReadAll(io.LimitReader(file, maxManifestFile))
	if err != nil {
		return nil, 0, err
	}
	// checking if its yaml aliases expand past the budget, if so its a terminal error before the decode copies an aliased string once per alias
	// one whose anchors and aliases cant be counted, since a part holding them doesnt parse, gives back the parser's line, never its text
	// invoking aliasesAdd to check it, its defined in aliases.go
	if _, err := aliasesAdd(data); err != nil {
		return nil, 0, err
	}
	// invoking decodeManifests on the file, its defined below
	return decodeManifests(bytes.NewReader(data))
}

// decodeManifests decodes the objects in yaml or json documents, separated by ---, and counts the documents it skips as not Kubernetes objects
// a document is skipped when its not a mapping, or has no apiVersion or no kind, a syntax error or bad metadata is still a terminal error
func decodeManifests(r io.Reader) ([]*resource.Object, int, error) {
	var out []*resource.Object
	notObjects := 0
	// the yaml reader splits a multi document file on the --- delimiter
	reader := utilyaml.NewYAMLReader(bufio.NewReader(r))
	// reading one document at a time, n counts them for the error messages
	for n := 1; ; n++ {
		doc, err := reader.Read()
		// checking if the documents ran out, if so were done
		if errors.Is(err, io.EOF) {
			return out, notObjects, nil
		}
		// checking for any other error, the document number goes with it
		// invoking readerError so the message never quotes the file, its defined below
		if err != nil {
			return nil, 0, fmt.Errorf("document %d: %w", n, readerError(err))
		}
		// checking if the document is blank or only tabs and spaces, if so its skipped
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}
		data, err := yaml.YAMLToJSON(doc)
		// checking if the document doesnt parse, if so syntaxError says where without the content, its defined below
		if err != nil {
			return nil, 0, fmt.Errorf("document %d: %w", n, syntaxError(err))
		}

		// checking if the document came out null, documents holding only comments, null or ~ do, if so its skipped
		if string(bytes.TrimSpace(data)) == "null" {
			continue
		}
		// checking if the document isnt a mapping, a list or a plain value like a test's expected output, if so its not an object and its skipped
		if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 || trimmed[0] != '{' {
			notObjects++
			continue
		}
		// decoding with the unstructured scheme, which keeps numbers as int64 and requires apiVersion and kind
		obj, _, err := unstructured.UnstructuredJSONScheme.Decode(data, nil, nil)
		// checking if it failed for want of a kind or an apiVersion, if so its some other tool's file and its skipped
		if runtime.IsMissingKind(err) || runtime.IsMissingVersion(err) {
			notObjects++
			continue
		}
		// checking if it failed some other way, if so decodeError says why without the content, its defined below
		if err != nil {
			return nil, 0, fmt.Errorf("document %d: %w", n, decodeError(err))
		}
		// checking what came out, an object is kept, a List gives one object per item, anything else is a terminal error
		switch o := obj.(type) {
		case *unstructured.Unstructured:
			// checking if the apiVersion is missing, the decoder accepts a kind with no apiVersion, if so its skipped like one with no kind
			if o.GetAPIVersion() == "" {
				notObjects++
				continue
			}
			// invoking checkMetadata to refuse metadata the API server would, its defined below
			if err := checkMetadata(o); err != nil {
				return nil, 0, fmt.Errorf("document %d: %w", n, err)
			}
			out = append(out, newObject(o))
		case *unstructured.UnstructuredList:
			// invoking listObjects to give one object per item of the List, its defined below
			items, err := listObjects(o)
			if err != nil {
				return nil, 0, fmt.Errorf("document %d: %w", n, err)
			}
			out = append(out, items...)
		default:
			return nil, 0, fmt.Errorf("document %d: unexpected object type %T", n, obj)
		}
	}
}

// listObjects takes a decoded List and gives back one object per item, checked the way a single object is
// an item without an apiVersion or with metadata the API server would refuse is a terminal error, for the whole List
func listObjects(l *unstructured.UnstructuredList) ([]*resource.Object, error) {
	var out []*resource.Object
	// going through each item of the List
	err := l.EachListItem(func(item runtime.Object) error {
		u, ok := item.(*unstructured.Unstructured)
		// checking if the item isnt Unstructured, the decoder always gives that so anything else is a terminal error
		if !ok {
			return fmt.Errorf("unexpected list item type %T", item)
		}
		// checking if the item has no apiVersion, same as for a single object
		if u.GetAPIVersion() == "" {
			return errors.New("list item has no apiVersion")
		}
		// invoking checkMetadata, same as for a single object
		if err := checkMetadata(u); err != nil {
			return fmt.Errorf("list item: %w", err)
		}
		out = append(out, newObject(u))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// checkMetadata refuses an object whose name, namespace, labels or annotations aren't the strings the API server requires
// a cluster never holds one, and kustomize panics on labels or annotations that arent a map when it builds the export
// the error names the field, never its value
func checkMetadata(o *unstructured.Unstructured) error {
	// checking name and namespace are strings, when set
	for _, f := range []string{"name", "namespace"} {
		if _, _, err := unstructured.NestedString(o.Object, "metadata", f); err != nil {
			return fmt.Errorf("metadata.%s is not a string", f)
		}
	}
	// checking labels and annotations are maps of strings, when set
	for _, f := range []string{"labels", "annotations"} {
		m, _, err := unstructured.NestedStringMap(o.Object, "metadata", f)
		if err != nil {
			return fmt.Errorf("metadata.%s is not a map of strings", f)
		}
		// invoking keysSurviveKustomize to check kustomize keeps every key a string, its defined below
		if !keysSurviveKustomize(f, m) {
			return fmt.Errorf("metadata.%s has a key kustomize would read as a number or true or false, so the export wouldn't build", f)
		}
	}
	return nil
}

// keysSurviveKustomize takes labels or annotations, by which of the two they are, and tells if kustomize keeps every key a string when it sets them
// kustomize writes a key like "9" back without its quotes, reads it as a number, then fails the whole build with json: unsupported type
// the check sets the map the way kustomize does on an empty object and reads it back
func keysSurviveKustomize(field string, m map[string]string) bool {
	// checking if its empty, if so theres no key to lose
	if len(m) == 0 {
		return true
	}
	node := kyaml.NewMapRNode(nil)
	var err error
	// checking which of the two its for, invoking SetLabels or SetAnnotations, defined in sigs.k8s.io/kustomize/kyaml/yaml
	if field == "labels" {
		err = node.SetLabels(m)
	} else {
		err = node.SetAnnotations(m)
	}
	if err != nil {
		return false
	}
	// invoking Map to decode the node the way kustomize does before it marshals to json, defined in sigs.k8s.io/kustomize/kyaml/yaml
	back, err := node.Map()
	if err != nil {
		return false
	}
	meta, _ := back["metadata"].(map[string]any)
	_, ok := meta[field].(map[string]any)
	return ok
}

// readerError describes an error from the yaml reader that splits a file into documents without the content
// a read error of the file itself is kept, but the reader's own errors quote the file, a bad separator line comes back whole, so theyre left out
func readerError(err error) error {
	var pathErr *fs.PathError
	// checking if its the file's own read error, if so it names only the file and is kept
	if errors.As(err, &pathErr) {
		return err
	}
	return errors.New("yaml doesn't split into documents (content left out of this error, as it may hold secrets)")
}

// yamlLine finds the line number a yaml syntax error starts with
var yamlLine = regexp.MustCompile(`^yaml: line (\d+):`)

// syntaxError describes a yaml error without the document, keeping only the line number when the error starts with one
// the parser's own text can quote the content, a complex map key prints the whole key, a Secret's value too
func syntaxError(err error) error {
	// checking if the error starts with its line, if so the line goes with it
	if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
		return fmt.Errorf("yaml doesn't parse at line %s (content left out of this error, as it may hold secrets)", m[1])
	}
	return errors.New("yaml doesn't parse (content left out of this error, as it may hold secrets)")
}

// decodeError describes a decode error without the document, since the content may hold secrets
func decodeError(err error) error {
	// checking which part was missing, kind or apiVersion, anything else is not a kubernetes object
	switch {
	case runtime.IsMissingKind(err):
		return errors.New("object has no kind")
	case runtime.IsMissingVersion(err):
		return errors.New("object has no apiVersion")
	default:
		return errors.New("not a Kubernetes object (content left out of this error, as it may hold secrets)")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
