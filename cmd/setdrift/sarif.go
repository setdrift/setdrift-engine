// writes verify's and diff's findings as SARIF 2.1.0, so GitHub code scanning and other tools that read SARIF can show them
// each kind of finding is a rule with a stable id, and a finding points at the manifest file it came from when theres one

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/version"
	"setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// the SARIF schema and version written, and the base the relative file paths are under
const (
	sarifSchema  = "https://json.schemastore.org/sarif-2.1.0.json"
	sarifVersion = "2.1.0"
	sarifSrcRoot = "%SRCROOT%"
)

// the levels a result can have, error fails the run, warning needs a look, note is for information
const (
	sarifError   = "error"
	sarifWarning = "warning"
	sarifNote    = "note"
)

// sarifLog is the top of a SARIF file, one run of one tool
type sarifLog struct {
	// the schema the file follows, so editors can check it
	Schema string `json:"$schema"`
	// the SARIF version, always 2.1.0
	Version string `json:"version"`
	// one run, this command
	Runs []sarifRun `json:"runs"`
}

// sarifRun is the tool and what it found
type sarifRun struct {
	// setdrift and its rules
	Tool sarifTool `json:"tool"`
	// the findings, an empty list when there are none
	Results []sarifResult `json:"results"`
}

// sarifTool names the tool, SARIF puts the rules under its driver
type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

// sarifDriver is setdrift itself, with its version and every rule it can report
type sarifDriver struct {
	// always setdrift
	Name string `json:"name"`
	// the build version, like v0.5.0
	Version string `json:"version,omitempty"`
	// where to read about setdrift
	InformationURI string `json:"informationUri"`
	// every rule the command can report, whether this run found it or not
	Rules []sarifRule `json:"rules"`
}

// sarifRule is one kind of finding, its id stays the same across releases so code scanning can track an alert
type sarifRule struct {
	// the stable id, like verify/changed
	ID string `json:"id"`
	// what the rule finds, in a sentence
	ShortDescription sarifText `json:"shortDescription"`
	// the level its results usually have
	DefaultConfiguration sarifRuleConf `json:"defaultConfiguration"`
}

// sarifRuleConf holds the level a rule's results have unless a result says otherwise
type sarifRuleConf struct {
	Level string `json:"level"`
}

// sarifText is a SARIF message, plain text only
type sarifText struct {
	Text string `json:"text"`
}

// sarifResult is one finding, the rule it falls under, how serious it is, what it says and where it is
type sarifResult struct {
	// the rule it falls under
	RuleID string `json:"ruleId"`
	// error, warning or note
	Level string `json:"level"`
	// what it found, in one line, field values left out
	Message sarifText `json:"message"`
	// where it is, one location
	Locations []sarifLocation `json:"locations,omitempty"`
	// the rule and the resource, so code scanning matches the alert from run to run even when the file moves
	PartialFingerprints map[string]string `json:"partialFingerprints,omitempty"`
}

// sarifLocation is where a finding is, a file when its in one, the resource it names either way
type sarifLocation struct {
	// the manifest file, nil when theres none
	PhysicalLocation *sarifPhysical `json:"physicalLocation,omitempty"`
	// the resource by kind, namespace and name
	LogicalLocations []sarifLogical `json:"logicalLocations,omitempty"`
}

// sarifPhysical points at a file
type sarifPhysical struct {
	ArtifactLocation sarifArtifact `json:"artifactLocation"`
}

// sarifArtifact is a file's uri, relative to uriBaseId when that is set
type sarifArtifact struct {
	// the path, relative to the source root, or a file uri when its outside it
	URI string `json:"uri"`
	// %SRCROOT% for a relative path
	URIBaseID string `json:"uriBaseId,omitempty"`
}

// sarifLogical names a resource, kind, namespace and name, for a finding with no file
type sarifLogical struct {
	// the resource name
	Name string `json:"name"`
	// kind/namespace/name, like apps/Deployment/shop/web
	FullyQualifiedName string `json:"fullyQualifiedName"`
	// always resource
	Kind string `json:"kind"`
}

// fingerprintKey names the partialFingerprints entry, the rule and the resource, which stay the same from run to run
const fingerprintKey = "setdriftFinding/v1"

// newSARIF takes a command's rules and results and puts them in a SARIF log for one run of setdrift
func newSARIF(rules []sarifRule, results []sarifResult) sarifLog {
	// checking if there are no results, if so its an empty list, SARIF doesnt allow null
	if results == nil {
		results = []sarifResult{}
	}
	return sarifLog{Schema: sarifSchema, Version: sarifVersion, Runs: []sarifRun{{
		Tool:    sarifTool{Driver: sarifDriver{Name: "setdrift", Version: version.Version, InformationURI: "https://setdrift.io", Rules: rules}},
		Results: results,
	}}}
}

// writeSARIF takes a SARIF log and writes it indented to w, with html characters left as they are
func writeSARIF(w io.Writer, log sarifLog) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(log)
}

// verifyRules are the rules verify reports, one per kind of difference, plus the threshold and the policy checks
var verifyRules = []sarifRule{
	rule("verify/"+string(verify.KindWontWork), "The resource names another platform's features, so it won't work on this cluster", sarifError),
	rule("verify/"+string(verify.KindChanged), "Applying the export would change fields of the live object", sarifError),
	rule("verify/"+string(verify.KindNotInCluster), "The resource isn't in the cluster, applying the export would create it", sarifError),
	rule("verify/"+string(verify.KindNotServed), "The cluster doesn't serve the resource's type, its CustomResourceDefinition is missing", sarifError),
	rule("verify/"+string(verify.KindLost), "The live object has spec or data the export lost", sarifError),
	rule("verify/"+string(verify.KindRejected), "The cluster rejected the dry-run apply", sarifError),
	rule("verify/"+string(verify.KindNotChecked), "The credentials may not get or patch the resource, so it wasn't checked", sarifError),
	rule("verify/"+string(verify.KindOutsideCluster), "The resource needs a step outside the cluster to work", sarifWarning),
	rule("verify/"+string(verify.KindAlreadyThere), "The resource names what this platform lacks, and the live object already carries it unchanged", sarifNote),
	rule("verify/below-threshold", "Fewer resources would stay unchanged than the threshold requires", sarifError),
	rule("verify/policy-not-enforced", "Policies the source enforced may not be enforced on this cluster", sarifError),
}

// diffRules are the rules diff reports, one per kind of difference it counts
var diffRules = []sarifRule{
	rule("diff/wont-work-here", "The resource names another platform's features than its side's, so it won't work there", sarifError),
	rule("diff/no-counterpart", "A feature one side runs has no counterpart on the other side's cloud", sarifError),
	rule("diff/changed", "The resource is on both sides and differs beyond each cluster's own values", sarifWarning),
	rule("diff/only-in-a", "The resource is only on the first side", sarifWarning),
	rule("diff/only-in-b", "The resource is only on the second side", sarifWarning),
}

// rule takes an id, a description and a default level and gives back a sarifRule
func rule(id, desc, level string) sarifRule {
	return sarifRule{ID: id, ShortDescription: sarifText{Text: desc}, DefaultConfiguration: sarifRuleConf{Level: level}}
}

// verifySARIF takes a verify run and the export's directories and gives back its findings as SARIF
// root is the cluster's directory, target the set that was checked inside it, findings point at the files there
//
//revive:disable-next-line:cognitive-complexity,function-length one loop per part of the report, in the order the text output has them
func verifySARIF(d verifyDocument, root, target string) sarifLog {
	// invoking indexManifests to find the file each resource comes from, its defined below
	files := indexManifests(root, target)
	kustomization := filepath.Join(target, "kustomization.yaml")
	var results []sarifResult
	// going through every difference, unexplained ones fail the run and explained ones are warnings
	for _, diff := range append(append([]verify.Diff(nil), d.Report.Diffs...), d.Report.NotChecked...) {
		level := sarifWarning
		// checking if its unexplained or couldnt be checked, if so it fails the run
		if diff.Explanation == "" || diff.Kind == verify.KindNotChecked {
			level = sarifError
		}
		results = append(results, resourceResult("verify/"+string(diff.Kind), level, verifyMessage(diff), diff.Ref, diff.Ref, files[diff.Ref]))
	}
	// going through the resources that need a step outside the cluster
	for _, diff := range d.Report.OutsideCluster {
		results = append(results, resourceResult("verify/"+string(diff.Kind), sarifWarning, diff.Ref+": "+diff.Explanation, diff.Ref, diff.Ref, files[diff.Ref]))
	}
	// going through the resources already on the cluster unchanged
	for _, diff := range d.Report.AlreadyThere {
		results = append(results, resourceResult("verify/"+string(diff.Kind), sarifNote, diff.Ref+": "+strings.Join(diff.Paths, "; "), diff.Ref, diff.Ref, files[diff.Ref]))
	}
	// checking if too few resources would stay unchanged, if so the run fails on the set as a whole, so the finding points at its kustomization
	if !d.Report.MeetsThreshold() {
		msg := fmt.Sprintf("%.1f%% of resources would not change, %d%% required", d.Report.CleanPercent(), d.Report.RequiredPercent())
		results = append(results, fileResult("verify/below-threshold", sarifError, msg, kustomization))
	}
	// going through the policy checks, a failed one fails the run and a warned one is a warning
	for _, c := range append([]*networkPolicyCheck{d.NetworkPolicy}, d.PolicyKinds...) {
		// checking if theres a check and it has something to say
		if c == nil || (!c.Failed && !c.Warning) {
			continue
		}
		level := sarifWarning
		// checking if it failed the run
		if c.Failed {
			level = sarifError
		}
		results = append(results, fileResult("verify/policy-not-enforced", level, c.Message, kustomization))
	}
	return newSARIF(verifyRules, results)
}

// verifyMessage takes a difference and words it in one line, the resource, its explanation and the fields or what went wrong
// field values are left out, the report has them
func verifyMessage(d verify.Diff) string {
	msg := d.Ref
	var what []string
	// collecting the fields that differ, or the paths that say what went wrong
	for _, f := range d.Fields {
		what = append(what, f.Path)
	}
	// checking if there were no fields, if so the paths say it
	if len(what) == 0 {
		what = d.Paths
	}
	// checking if the credentials were refused, if so it says which verb
	if d.Kind == verify.KindNotChecked {
		what = []string{"may not " + d.Refused}
	}
	// checking if theres something to add after the name
	if len(what) > 0 {
		msg += ": " + strings.Join(what, "; ")
	}
	// checking if theres a known explanation, if so it goes last
	if d.Explanation != "" {
		msg += " (explained: " + d.Explanation + ")"
	}
	// checking if theres a hint for explaining it, if so it goes after
	if d.Hint != "" {
		msg += " (hint: " + d.Hint + ")"
	}
	return msg
}

// diffSARIF takes a diff result and the directories each side was read from, empty for a context or a snapshot, and gives back its counted differences as SARIF
// differences only in each cluster's own values, or sorted out through a translation, arent counted, so theyre left out
func diffSARIF(r diff.Result, dirA, dirB string) sarifLog {
	// invoking indexManifests for each side read from a directory, its defined below
	filesA, filesB := indexManifests(dirA, dirA), indexManifests(dirB, dirB)
	var results []sarifResult
	// going through the resources that wont work on their side
	for _, w := range r.WontWork {
		files := filesA
		// checking if its on the second side, if so the file is there
		if w.Side == r.B.Label {
			files = filesB
		}
		ref := objectRef(w.Object)
		results = append(results, resourceResult("diff/wont-work-here", sarifError, ref+" in "+w.Side+": "+strings.Join(w.Reasons, "; "), ref, w.Side+" "+ref, files[ref]))
	}
	// going through the features without a counterpart on the other side, named by the feature since no file holds one
	for _, g := range r.NoCounterpart {
		msg := g.Feature + " in " + g.Side + " has no counterpart in " + g.Other + " (" + g.Platform + ")"
		loc := sarifLocation{LogicalLocations: []sarifLogical{{Name: g.Feature, FullyQualifiedName: "feature/" + g.Feature, Kind: "module"}}}
		results = append(results, sarifResult{RuleID: "diff/no-counterpart", Level: sarifError, Message: sarifText{Text: msg}, Locations: []sarifLocation{loc},
			PartialFingerprints: map[string]string{fingerprintKey: "diff/no-counterpart:" + g.Side + " " + g.Feature}})
	}
	// going through the changed resources, those differing only in each cluster's own values arent counted
	for _, c := range r.Changed {
		// checking if it differs only in those values
		if c.EnvOnly() {
			continue
		}
		paths := make([]string, 0, len(c.Fields))
		// collecting the paths that differ, values are left out
		for _, f := range c.Fields {
			paths = append(paths, f.Path)
		}
		refA, refB := objectRef(c.A), objectRef(c.B)
		file := filesA[refA]
		// checking if the first side has no file for it, if so the second sides file is used
		if file == "" {
			file = filesB[refB]
		}
		msg := refA + " differs between " + r.A.Label + " and " + r.B.Label + ": " + strings.Join(paths, "; ")
		results = append(results, resourceResult("diff/changed", sarifWarning, msg, refA, refA, file))
	}
	// going through the resources only one side has
	for _, only := range []struct {
		id, label string
		objs      []diff.Object
		files     map[string]string
	}{{"diff/only-in-a", r.A.Label, r.OnlyA, filesA}, {"diff/only-in-b", r.B.Label, r.OnlyB, filesB}} {
		for _, o := range only.objs {
			ref := objectRef(o)
			results = append(results, resourceResult(only.id, sarifWarning, ref+" is only in "+only.label+" ("+o.Manager+")", ref, ref, only.files[ref]))
		}
	}
	return newSARIF(diffRules, results)
}

// objectRef takes a diff object and names it the way verify.Ref does, [group/]Kind [namespace/]name, with the namespace it has on its own side
func objectRef(o diff.Object) string {
	gk := o.Key.Kind
	// checking if the kind has a group, the core group has none
	if o.Key.Group != "" {
		gk = o.Key.Group + "/" + gk
	}
	// checking if its namespaced, if so the namespace goes before the name
	if o.Namespace != "" {
		return gk + " " + o.Namespace + "/" + o.Key.Name
	}
	return gk + " " + o.Key.Name
}

// resourceResult takes a finding about a resource and gives back its result, pointing at its file when theres one and naming the resource either way
// key is what the fingerprint is built from with the rule, the resource's ref, with its side in front for diff
func resourceResult(ruleID, level, msg, ref, key, file string) sarifResult {
	// invoking logical to name the resource, its defined below
	loc := sarifLocation{LogicalLocations: []sarifLogical{logical(ref)}}
	// checking if the resource has a file, if so the location points at it
	if file != "" {
		loc.PhysicalLocation = physical(file)
	}
	return sarifResult{RuleID: ruleID, Level: level, Message: sarifText{Text: msg}, Locations: []sarifLocation{loc},
		PartialFingerprints: map[string]string{fingerprintKey: ruleID + ":" + key}}
}

// fileResult takes a finding about a file as a whole, like the set checked, and gives back its result pointing at the file
func fileResult(ruleID, level, msg, file string) sarifResult {
	return sarifResult{RuleID: ruleID, Level: level, Message: sarifText{Text: msg},
		Locations:           []sarifLocation{{PhysicalLocation: physical(file)}},
		PartialFingerprints: map[string]string{fingerprintKey: ruleID + ":" + filepath.ToSlash(file)}}
}

// logical takes a ref like "apps/Deployment shop/web" and gives back the logical location naming it, kind/namespace/name
func logical(ref string) sarifLogical {
	gk, nn, _ := strings.Cut(ref, " ")
	name := nn
	// checking if its namespaced, if so the name is after the slash
	if _, n, ok := strings.Cut(nn, "/"); ok {
		name = n
	}
	return sarifLogical{Name: name, FullyQualifiedName: gk + "/" + nn, Kind: "resource"}
}

// physical takes a file path and gives back the location pointing at it, relative to the source root when the file is under the working directory, else as a file uri
func physical(path string) *sarifPhysical {
	abs, err := filepath.Abs(path)
	// checking if the path cant be made absolute, if so its used as given
	if err != nil {
		return &sarifPhysical{ArtifactLocation: sarifArtifact{URI: (&url.URL{Path: filepath.ToSlash(path)}).String(), URIBaseID: sarifSrcRoot}}
	}
	// checking if its under the working directory, where a CI job runs setdrift from the repository, if so the uri is relative to it
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return &sarifPhysical{ArtifactLocation: sarifArtifact{URI: (&url.URL{Path: filepath.ToSlash(rel)}).String(), URIBaseID: sarifSrcRoot}}
		}
	}
	p := filepath.ToSlash(abs)
	// checking if its a windows path like C:/x, if so a slash goes in front for the file uri
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return &sarifPhysical{ArtifactLocation: sarifArtifact{URI: (&url.URL{Scheme: "file", Path: p}).String()}}
}

// maxIndexedFile caps the size of a file indexManifests reads, larger ones arent manifests worth pointing at
const maxIndexedFile = 8 << 20

// indexManifests takes a directory and a preferred directory inside it, and gives back the file each resource is in, by its ref
// a resource in several files, like a set's copy, gets the one under prefer with the fewest directories, so the generic set wins over a platform set unless the platform set was checked
// its best effort, a file that cant be read or parsed is skipped, and its finding names the resource without a file
func indexManifests(dir, prefer string) map[string]string {
	out := map[string]string{}
	// checking if theres no directory, a context or a snapshot file has no manifests to point at
	if dir == "" {
		return out
	}
	// rank tells if a path is under prefer and how many directories deep it is there
	rank := func(path string) (bool, int) {
		rel, err := filepath.Rel(prefer, path)
		under := err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
		return under, strings.Count(filepath.ToSlash(rel), "/")
	}
	// better tells if path is a better fit than the file already chosen
	better := func(path, than string) bool {
		u1, d1 := rank(path)
		u2, d2 := rank(than)
		// checking which is under prefer, then which is shallower, then which sorts first
		switch {
		case u1 != u2:
			return u1
		case d1 != d2:
			return d1 < d2
		}
		return path < than
	}
	// walking the tree, errors only skip what couldnt be read
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		// checking if the entry couldnt be read, if so its skipped
		if err != nil {
			return nil
		}
		// checking if its a dot-directory or an export's own records, if so its skipped, they hold no manifests
		if d.IsDir() && path != dir && (strings.HasPrefix(d.Name(), ".") || exportRecords[d.Name()]) {
			return fs.SkipDir
		}
		// checking if its a regular yaml file, anything else is skipped
		if !d.Type().IsRegular() || (filepath.Ext(path) != ".yaml" && filepath.Ext(path) != ".yml") {
			return nil
		}
		// invoking manifestRefs to read the refs in the file, its defined below
		for _, ref := range manifestRefs(path) {
			// checking if no file has it yet, or this one is a better fit
			if cur, ok := out[ref]; !ok || better(path, cur) {
				out[ref] = path
			}
		}
		return nil
	})
	return out
}

// exportRecords are the directories beside an export's clusters/ that hold records and not manifests
var exportRecords = map[string]bool{"snapshots": true, "verify": true}

// manifestRefs takes a yaml file and gives back the ref of each object in it, as verify.Ref names them, none when it cant be read
func manifestRefs(path string) []string {
	fi, err := os.Stat(path)
	// checking if its too big to be worth reading
	if err != nil || fi.Size() > maxIndexedFile {
		return nil
	}
	b, err := os.ReadFile(path) //#nosec G304 -- a file in the directory the user named
	if err != nil {
		return nil
	}
	var refs []string
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(b)))
	// reading one document at a time
	for {
		doc, err := reader.Read()
		// checking if the documents ran out or one cant be split, if so whats read so far is it
		if err != nil {
			return refs
		}
		var m struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Metadata   struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
		}
		// checking if the document reads as an object with a kind and a name, if not its skipped
		if yaml.Unmarshal(doc, &m) != nil || m.Kind == "" || m.Metadata.Name == "" {
			continue
		}
		gv, err := schema.ParseGroupVersion(m.APIVersion)
		if err != nil {
			continue
		}
		gk := m.Kind
		// checking if the kind has a group, the core group has none
		if gv.Group != "" {
			gk = gv.Group + "/" + gk
		}
		ref := gk + " " + m.Metadata.Name
		// checking if its namespaced, if so the namespace goes before the name
		if m.Metadata.Namespace != "" {
			ref = gk + " " + m.Metadata.Namespace + "/" + m.Metadata.Name
		}
		// checking if the file already named it, a patch and its base in one file count once
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
