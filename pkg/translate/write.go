// writes a translation to disk, the overlay, its kustomization, README.md, RESTORE.md and the decisions file
// also reads the decisions file back and tells verify and diff why an object names the source platform on purpose

package translate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/identity"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// the files a translation writes in its platform directory
const (
	// DecisionsFile holds the decisions for features with no 1:1 equivalent, the user edits it and runs translate again
	DecisionsFile = "translate-decisions.yaml"
	// StampFile records that the directory is a translation, from which platform to which, so verify can say so
	StampFile = "translation.yaml"
	// equivalentsDir holds the target's equivalents chosen for cloud resources, inside the overlay
	equivalentsDir = "equivalents"
)

// Stamp is what StampFile holds
type Stamp struct {
	// Code names the translation, like te2g for EKS to GKE, the same as its directory's name
	Code string `json:"code,omitempty"`
	// ID is a short hash of what the overlay applies, the annotation on the target's objects is code-id, so an older apply is told apart
	ID string `json:"id,omitempty"`
	// From is the source platform
	From string `json:"from"`
	// To is the target platform
	To string `json:"to"`
	// TranslatedAt is when the translation was written, in UTC
	TranslatedAt string `json:"translatedAt"`
	// SetDrift is the version of setdrift that wrote it
	SetDrift string `json:"setdriftVersion,omitempty"`
	// Profile names the target profile the translation was made with, and its hash, empty when there was none
	Profile *StampProfile `json:"targetProfile,omitempty"`
	// Mode is the mode the translation was made in, like match
	Mode string `json:"mode,omitempty"`
	// Ranges are the source's ranges and what the target is created with, for verify's old to new, nil when the export knew none
	Ranges *StampRanges `json:"ranges,omitempty"`
}

// StampRanges is the source cluster's ranges and the target's plan, keep or assign
type StampRanges struct {
	Choice         string   `json:"choice"`
	SourcePods     []string `json:"sourcePods,omitempty"`
	SourceServices []string `json:"sourceServices,omitempty"`
	SourceNodes    []string `json:"sourceNodes,omitempty"`
	// Pods and Services are what the target is created with, empty when it assigns its own
	Pods     string `json:"pods,omitempty"`
	Services string `json:"services,omitempty"`
}

// StampProfile is the target profile a translation was made with, copied beside the stamp as target-profile.yaml
type StampProfile struct {
	// Name is the profile's metadata.name, SHA256 the hash of the file as read
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// ReadDecisions takes a directory and reads the decisions file in it, none when it doesnt exist yet
func ReadDecisions(dir string) ([]Decision, error) {
	b, err := os.ReadFile(filepath.Join(dir, DecisionsFile)) //#nosec G304 -- the export directory the user named
	// checking if the decisions file is missing, if so its the first run and there are no decisions yet
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ds []Decision
	// invoking yaml.UnmarshalStrict so a misspelled key fails instead of passing as undecided
	if err := yaml.UnmarshalStrict(b, &ds); err != nil {
		// invoking plainYAMLError to say whats wrong without the library's wording, its defined below
		return nil, fmt.Errorf("%s isn't valid: %s. Fix it, or delete it to start over", filepath.Join(dir, DecisionsFile), plainYAMLError(err))
	}
	// going through the entries to check each names its feature
	for _, d := range ds {
		// checking if the entry names no feature, without one the choice cant be matched to an object
		if d.Feature == "" {
			return nil, fmt.Errorf("%s: an entry has no feature. Fix it, or delete the file to start over", filepath.Join(dir, DecisionsFile))
		}
	}
	// going through the entries to check each choice, against the entry's own options where it has them, and always against the choices translate knows
	for _, d := range ds {
		// checking if the choice isnt one the decision offers or translate knows, a typo must not pass as undecided
		if d.Choose != "" && (!slices.Contains(choices, d.Choose) || (len(d.Options) > 0 && !slices.Contains(d.Options, d.Choose))) {
			opts := d.Options
			// checking if the entry lost its options, if so every choice is named
			if len(opts) == 0 {
				opts = choices
			}
			return nil, fmt.Errorf("%s: %s: choose must be %s, not %q", DecisionsFile, d.Feature, strings.Join(opts, ", "), d.Choose)
		}
	}
	return ds, nil
}

// Explainer takes the decisions and gives back a function telling verify why an object of the translation names the source platform on purpose, the user's or the default choice for it
func Explainer(ds []Decision) func(*unstructured.Unstructured) string {
	byFeature := map[string]Decision{}
	// indexing the decisions by feature
	for _, d := range ds {
		byFeature[d.Feature] = d
	}
	return func(o *unstructured.Unstructured) string {
		// invoking qualified for the object's namespace/name, its defined in translate.go
		q := qualified(o)
		// going through each feature an object of this kind could be decided under
		for _, f := range []string{"identity/" + q, "secret-store/" + q, "object/" + o.GetKind() + "/" + q, "cloud-resource/" + o.GetKind() + "/" + q, "storage/" + q} {
			// checking if theres a decision for it with a choice, if so it explains the object
			// a decision waiting for the user to choose again, since the source changed under it, gives no explanation
			if d, ok := byFeature[f]; ok && d.choice() != "" && !d.Waiting() {
				how := "as chosen"
				// checking if the user left choose empty, if so the choice came from the default
				if d.Choose == "" {
					how = "the default"
				}
				return fmt.Sprintf("decided in %s: %s is %s (%s)", DecisionsFile, f, d.choice(), how)
			}
		}
		return ""
	}
}

// TrustStep is RESTORE.md's step that trusts the new cluster for the identities kept, verify and diff point at it
const TrustStep = "Trust the new cluster for the identities kept"

// IdentityKept takes the decisions and gives back a function telling verify and diff that a ServiceAccount keeps its cloud identity by the translation's decision, empty when it doesnt
// its Pods already carry the token and settings, whats left is the cloud trusting the new cluster, a step outside the cluster
func IdentityKept(ds []Decision) func(*unstructured.Unstructured) string {
	byFeature := map[string]Decision{}
	// indexing the decisions by feature
	for _, d := range ds {
		byFeature[d.Feature] = d
	}
	return func(o *unstructured.Unstructured) string {
		// checking if its a ServiceAccount, only one carries an identity
		if o.GetAPIVersion() != "v1" || o.GetKind() != "ServiceAccount" {
			return ""
		}
		f := "identity/" + qualified(o)
		d, ok := byFeature[f]
		// checking if its decided keep-source, a decision waiting for the user to choose again gives no explanation
		if !ok || d.choice() != KeepSource || d.Waiting() {
			return ""
		}
		return fmt.Sprintf("keeps its cloud identity (%s is %s in %s), and its Pods carry the token and settings to use it: it works once the cloud trusts this cluster, RESTORE.md's step %q", f, KeepSource, DecisionsFile, TrustStep)
	}
}

// plainYAMLError takes an error from the yaml library and rewords it, since the library speaks of JSON as it converts YAML to JSON first
func plainYAMLError(err error) string {
	msg := redact.Scrub(err)
	// checking if its a key the file shouldnt have, if so it names the key and the ones it may have
	// only an error that starts with it counts, a key holding the same words in another error is never shown
	if rest, ok := strings.CutPrefix(msg, `error unmarshaling JSON: while decoding JSON: json: unknown field "`); ok {
		key := strings.SplitN(rest, `"`, 2)[0]
		return fmt.Sprintf("it has an unknown key %q (an entry has feature, what, options, default, previous, choose and basis)", key)
	}
	// invoking redact.ParseLine to say where, never the library's text, which can quote a value, its defined in pkg/redact/parse.go
	if line := redact.ParseLine(err); line > 0 {
		return fmt.Sprintf("it isn't readable YAML at line %d (content left out of this error, as it may hold secrets)", line)
	}
	return "it isn't readable YAML (content left out of this error, as it may hold secrets)"
}

// WriteDecisions takes a directory and the decisions and writes the decisions file in it, with a header saying how to use it
func WriteDecisions(dir string, ds []Decision) error {
	// invoking noLinkedDir to refuse a link where the translation goes, its defined below
	if err := noLinkedDir(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	// written by hand so each entry reads in the order a person uses it, what it is, the options, then the choice
	var b []byte
	// writing each decision as one list item
	for _, d := range ds {
		// the entry's keys in the order theyre written
		entry := []struct {
			k string
			v any
		}{{"feature", d.Feature}, {"what", d.What}, {"options", d.Options}, {"default", d.Default}, {"previous", d.Previous}, {"choose", d.Choose}, {"basis", d.Basis}}
		// going through the keys, each written as its own YAML
		for i, kv := range entry {
			// checking if its an optional key with no value, if so its left out of the entry
			if (kv.k == "default" && d.Default == "") || (kv.k == "previous" && d.Previous == "") || (kv.k == "basis" && d.Basis == "") {
				continue
			}
			vb, err := yaml.Marshal(map[string]any{kv.k: kv.v})
			if err != nil {
				return err
			}
			lines := strings.Split(strings.TrimRight(string(vb), "\n"), "\n")
			// indenting each line under the list item
			for j, l := range lines {
				prefix := "  "
				// checking if its the entry's first line, if so it starts the list item
				if i == 0 && j == 0 {
					prefix = "- "
				}
				b = append(b, []byte(prefix+l+"\n")...)
			}
		}
	}
	head := "# Written by setdrift translate: what has no 1:1 equivalent on the target.\n" +
		"# For each, set choose to one of the options it lists,\n" +
		"# then run setdrift translate again. An empty choose takes the default where there\n" +
		"# is one; with no default, translate stops until you choose. basis records what\n" +
		"# each was decided on: when the source changes under your choice, translate asks\n" +
		"# again, with your earlier choice in previous.\n"
	return writeFile(filepath.Join(dir, DecisionsFile), append([]byte(head), b...))
}

// noLinkedDir takes the translation's directory and refuses it, or translations/ above it, as a link
// a shared export could hold either as a link to a directory outside it, which translate would write into
func noLinkedDir(dir string) error {
	// checking the translation's directory, then translations/
	for _, d := range []string{dir, filepath.Dir(dir)} {
		// checking if its a link, if so its refused, one that doesnt exist yet is made as a directory
		if fi, err := os.Lstat(d); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s isn't a directory: a translation is written only into directories in the export, so a link here isn't followed", d)
		}
	}
	return nil
}

// the start and end of the name of the new file writeFile renames into place, short whatever the file's own name, so any name that can be written still can
const (
	tempPrefix = ".setdrift-"
	tempSuffix = ".tmp"
)

// isTemp tells if a directory's entry is a new file writeFile made, one still there was left by a run that stopped before renaming it
func isTemp(e os.DirEntry) bool {
	return e.Type().IsRegular() && strings.HasPrefix(e.Name(), tempPrefix) && strings.HasSuffix(e.Name(), tempSuffix)
}

// writeFile takes a path in the translation and its contents, and writes it, refusing what's there if it isnt a regular file
// a shared export could hold a link in the translation, to a file outside it, which writing would overwrite
// the contents go to a new file in the same directory, renamed into place, so a hardlink planted there, a regular file sharing its data with one outside, is replaced and never written through
// a file that's replaced keeps its permissions, and one that can't be written is refused
func writeFile(path string, b []byte) (err error) {
	// checking if something that isnt a regular file is there, if so its refused rather than written through
	old, statErr := os.Lstat(path)
	if statErr == nil {
		if !old.Mode().IsRegular() {
			return fmt.Errorf("%s isn't a regular file: a translation holds only files translate wrote, so a link here isn't followed", path)
		}
		// opening it for writing, without changing it, a rename would replace a read-only file
		f, err := os.OpenFile(path, os.O_WRONLY, 0) //#nosec G304 -- a file of the translation in the export the user named
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	// CreateTemp makes a new file only, readable by its owner alone
	tmp, err := os.CreateTemp(filepath.Dir(path), tempPrefix+"*"+tempSuffix)
	if err != nil {
		return err
	}
	// removing the new file if anything below fails, so no part-written file is left
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// checking if it replaces a file, if so the new one takes its permissions
	if statErr == nil {
		if err := os.Chmod(tmp.Name(), old.Mode().Perm()); err != nil {
			return err
		}
	}
	return os.Rename(tmp.Name(), path)
}

// writeEquivalents takes the overlay's equivalents directory and the equivalents chosen for cloud resources, and writes each to its own file there
// it gives back each file's path relative to the overlay, for its resources, and refuses a name that would write outside the overlay
func writeEquivalents(eqDir string, added []*unstructured.Unstructured) ([]string, error) {
	var res []string
	// writing each equivalent to its own file
	for _, a := range added {
		name := strings.ToLower(a.GetKind()) + "-" + a.GetName() + ".yaml"
		// checking if its namespaced, if so the namespace goes in front of the file name
		if a.GetNamespace() != "" {
			name = a.GetNamespace() + "-" + name
		}
		// checking if the name is a bare file name, an export read from disk isnt held to Kubernetes' naming rules, so a name like ../x must not write outside the overlay
		if name != filepath.Base(name) || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
			return nil, fmt.Errorf("%s %s/%s: its name isn't a valid Kubernetes name, so translate won't write a file for it", a.GetKind(), a.GetNamespace(), a.GetName())
		}
		b, err := yaml.Marshal(a.Object)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(eqDir, 0o750); err != nil {
			return nil, err
		}
		if err := writeFile(filepath.Join(eqDir, name), b); err != nil {
			return nil, err
		}
		res = append(res, equivalentsDir+"/"+name)
	}
	return res, nil
}

// Write takes the export's root, the result, the generic set's directories, the setdrift version and the restore info, and writes the translation's overlay into root at r.Dir
// resources are the generic set's directories, as the cluster's kustomization.yaml lists them, the overlay names them relative to itself
// it refuses a directory that isnt a translation, like the export's own platform set
func Write(root string, r *Result, resources []string, version string, ri RestoreInfo) error {
	dir := filepath.Join(root, filepath.FromSlash(r.Dir))
	// invoking noLinkedDir to refuse a link where the translation goes, its defined above
	if err := noLinkedDir(dir); err != nil {
		return err
	}
	// checking if the directory exists without a stamp, if so translate didnt write it and leaves it as it is
	// unless it holds only the decisions file, which a translation that stopped for decisions wrote
	// new files a stopped run left arent counted
	if entries, err := os.ReadDir(dir); err == nil {
		rest := slices.DeleteFunc(slices.Clone(entries), isTemp)
		onlyDecisions := len(rest) == 1 && rest[0].Name() == DecisionsFile
		onlyTemps := len(rest) == 0 && len(entries) > 0
		// checking for the stamp, a directory without one that holds more than the decisions file isnt ours
		if _, err := os.Stat(filepath.Join(dir, StampFile)); err != nil && !onlyDecisions && !onlyTemps {
			return fmt.Errorf("%s exists and wasn't written by setdrift translate (it has no %s): move it aside and run translate again", dir, StampFile)
		}
		// removing the files a stopped run left, the directory is a translation's
		for _, e := range entries {
			if isTemp(e) {
				if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
					return err
				}
			}
		}
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("translate writes into the export and couldn't: %w", err)
	}
	// the overlay is r.Dir deep, so the generic set is that many directories up
	up := strings.Repeat("../", strings.Count(r.Dir, "/")+1)
	k := map[string]any{"apiVersion": "kustomize.config.k8s.io/v1beta1", "kind": "Kustomization"}
	var res []string
	// listing each generic set directory relative to the overlay
	for _, rsc := range resources {
		res = append(res, up+rsc)
	}
	// the equivalents chosen for cloud resources, each in its own file under equivalents/, written fresh each run
	eqDir := filepath.Join(dir, equivalentsDir)
	if err := os.RemoveAll(eqDir); err != nil {
		return err
	}
	// invoking writeEquivalents to write each equivalent to its own file, its defined below
	eqs, err := writeEquivalents(eqDir, r.Added)
	if err != nil {
		return err
	}
	res = append(res, eqs...)
	// invoking writeIdentities for the target's equivalent of each identity's permissions, its defined below
	if err := writeIdentities(dir, r.Equivalents); err != nil {
		return err
	}
	k["resources"] = res
	// checking if the target profile names a registry for images that need copying, if so the overlay points the Pods at the copies, RESTORE.md copies them
	// invoking imageEntries for kustomize's images entries, its defined in profile.go
	if entries := imageEntries(r.Images, profileRegistry(r)); len(entries) > 0 {
		k["images"] = entries
	}
	// the translation's id, a short hash of what the overlay applies, the same for the same translation and new for a changed one
	var added []any
	// collecting the equivalents' objects for the id
	for _, a := range r.Added {
		added = append(added, a.Object)
	}
	what := []any{res, r.Patches, added}
	// checking if the overlay points images at the profile's registry, if so that's part of what it applies, and a translation without it keeps its id
	if imgs, ok := k["images"]; ok {
		what = append(what, imgs)
	}
	r.ID = Fingerprint(what)[:8]
	// every object the overlay applies, and its Pod template, carries the translation's code and id, so the target cluster's objects say which translation they came from
	k["commonAnnotations"] = map[string]string{capability.TranslationAnnotation: r.Code + "-" + r.ID}
	var patches []map[string]any
	// writing each patch as a kustomize patches entry
	for _, p := range r.Patches {
		// invoking patchEntry to write one patch as kustomize reads it, its defined below
		e, err := patchEntry(p)
		if err != nil {
			return err
		}
		patches = append(patches, e)
	}
	// checking if there are any patches, if not the kustomization gets no patches key
	if len(patches) > 0 {
		k["patches"] = patches
	}
	kb, err := yaml.Marshal(k)
	if err != nil {
		return err
	}
	from := r.From.Name()
	// checking if the export didnt record its platform, if so the header says so instead of naming none
	if from == "" {
		from = "a cluster on no known cloud"
	}
	kHead := fmt.Sprintf("# Written by setdrift translate: this export's generic set, translated from %s for %s.\n# Apply it with kubectl apply --server-side -k %s; README.md says what changed.\n", from, r.To.Name(), r.Dir)
	if err := writeFile(filepath.Join(dir, "kustomization.yaml"), append([]byte(kHead), kb...)); err != nil {
		return err
	}
	st := Stamp{Code: r.Code, ID: r.ID, From: string(r.From), To: string(r.To), TranslatedAt: time.Now().UTC().Format(time.RFC3339), SetDrift: version, Mode: r.Mode}
	// checking if the translation planned the target's ranges, if so theyre recorded with the source's, for verify
	if rp := r.Ranges; rp != nil {
		st.Ranges = &StampRanges{Choice: rp.Choice, SourcePods: rp.Source.Pods, SourceServices: rp.Source.Services, SourceNodes: rp.Source.Nodes, Pods: rp.Pods, Services: rp.Services}
	}
	// checking if a target profile was given, if so its copied into the translation exactly as read and the stamp names its hash
	// a translation without one has no copy, so an old one from an earlier run is removed
	if r.Profile != nil {
		st.Profile = &StampProfile{Name: r.Profile.Metadata.Name, SHA256: r.Profile.Hash}
		// invoking writeFile to copy the profile beside the stamp exactly as read, its defined above
		if err := writeFile(filepath.Join(dir, targetprofile.FileName), r.Profile.Raw); err != nil {
			return err
		}
	} else if err := os.Remove(filepath.Join(dir, targetprofile.FileName)); err != nil && !os.IsNotExist(err) {
		return err
	}
	sb, err := yaml.Marshal(st)
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, StampFile), sb); err != nil {
		return err
	}
	// invoking readme to write what the translation changed and what to do, its defined below
	if err := writeFile(filepath.Join(dir, "README.md"), []byte(readme(r))); err != nil {
		return err
	}
	// invoking restore to write the cross-cloud RESTORE.md, its defined in restore.go
	if err := writeFile(filepath.Join(dir, "RESTORE.md"), []byte(restore(r, ri))); err != nil {
		return err
	}
	return WriteDecisions(dir, r.Decisions)
}

// patchEntry takes a patch and writes it as a kustomize patches entry, a JSON patch on its target, or a strategic merge patch deleting it
func patchEntry(p Patch) (map[string]any, error) {
	target := map[string]any{"version": p.Version, "kind": p.Kind, "name": p.Name}
	// checking if the object has an API group, the core group is left out of the target
	if p.Group != "" {
		target["group"] = p.Group
	}
	// checking if its namespaced, a cluster-scoped object has no namespace in the target
	if p.Namespace != "" {
		target["namespace"] = p.Namespace
	}
	// checking if the patch deletes the object, if so its a strategic merge patch with $patch set to delete
	if p.Delete {
		apiVersion := p.Version
		// checking if the object has an API group, if so apiVersion is group/version
		if p.Group != "" {
			apiVersion = p.Group + "/" + p.Version
		}
		md := map[string]any{"name": p.Name}
		// checking if its namespaced, if so the patch names the namespace too
		if p.Namespace != "" {
			md["namespace"] = p.Namespace
		}
		b, err := yaml.Marshal(map[string]any{"$patch": "delete", "apiVersion": apiVersion, "kind": p.Kind, "metadata": md})
		if err != nil {
			return nil, err
		}
		return map[string]any{"patch": string(b)}, nil
	}
	b, err := yaml.Marshal(p.Ops)
	if err != nil {
		return nil, err
	}
	return map[string]any{"target": target, "patch": string(b)}, nil
}

// readme takes the result and writes the overlay's README, what changed for each object, what to know, and the decisions
func readme(r *Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Translated for %s\n\n", r.To.Name())
	from := r.From.Name()
	// checking if the source platform is unknown, if so the README says so
	if from == "" {
		from = "a cluster on no known cloud"
	}
	fmt.Fprintf(&b, "Written by `setdrift translate`: this export's generic set, from %s, with what %s reads differently rewritten. The generic set itself is unchanged. Apply this directory on %s with `kubectl apply --server-side -k .`, and check it with `setdrift verify`.\n\n", from, r.To.Name(), r.To.Name())
	// checking if anything was patched, if so the README lists each object and why
	if len(r.Patches) > 0 {
		b.WriteString("## What changed\n\n")
		// listing each patched object with its reasons
		for _, p := range r.Patches {
			// each value from the export goes in as text, never a link or HTML, shellmd is defined in internal/shellmd
			fmt.Fprintf(&b, "- **%s %s**\n", shellmd.TextCell(p.Kind), shellmd.TextCell(qualifiedName(&p)))
			for _, w := range p.Why {
				// invoking shellmd.Prose for the reason, which names export values beside code spans of its own
				fmt.Fprintf(&b, "  - %s\n", shellmd.Prose(w))
			}
		}
		b.WriteString("\n")
	}
	var eqs []*unstructured.Unstructured
	// collecting the cloud resources' equivalents, a StorageClass, IngressClass or NetworkPolicy written beside them is told in the notes
	for _, a := range r.Added {
		if !slices.Contains([]string{"StorageClass", "IngressClass", "IngressClassParams", "NetworkPolicy"}, a.GetKind()) {
			eqs = append(eqs, a)
		}
	}
	// checking if any equivalents were written, if so the README lists them
	if len(eqs) > 0 {
		fmt.Fprintf(&b, "## Equivalents written\n\nChosen with equivalent in %s, in %s/. Each is new and empty: the source's resource and its data stay where they are.\n\n", DecisionsFile, equivalentsDir)
		// listing each equivalent
		for _, a := range eqs {
			fmt.Fprintf(&b, "- %s %s (%s)\n", shellmd.TextCell(a.GetKind()), shellmd.TextCell(qualified(a)), shellmd.TextCell(a.GetAPIVersion()))
		}
		b.WriteString("\n")
	}
	// invoking identitiesSection for what each identity may do on the target, its defined below
	identitiesSection(&b, r)
	// invoking defaultsSection for what the target does on its own for what the translation doesnt set, its defined below
	defaultsSection(&b, r)
	// invoking rangesSection for the target's ranges and the addresses written out in the source's, its defined below
	rangesSection(&b, r)
	// checking if there are notes, if so the README lists what to know before applying
	if len(r.Notes) > 0 {
		b.WriteString("## Before you apply\n\n")
		for _, n := range r.Notes {
			// invoking shellmd.Prose for the note, so a ref from the export renders as text and the note's own code spans stay
			fmt.Fprintf(&b, "- %s\n", shellmd.Prose(n))
		}
		b.WriteString("\n")
	}
	// checking if there are decisions, if so the README lists each with its choice
	if len(r.Decisions) > 0 {
		fmt.Fprintf(&b, "## Decisions\n\n%s has the features with no 1:1 equivalent on %s and the choice for each.\n\n", DecisionsFile, r.To.Name())
		// listing each decision with its choice
		for _, d := range r.Decisions {
			c := d.choice()
			// checking if its undecided, if so it says so
			// otherwise checking if the default decided it, if so it says that
			if c == "" {
				c = "not decided yet"
			} else if d.Choose == "" {
				c += " (the default)"
			}
			// the feature names an object from the export, so its code span is one nothing in it can end
			fmt.Fprintf(&b, "- %s: %s\n", shellmd.InlineCode(d.Feature), shellmd.Prose(c))
		}
	}
	return b.String()
}

// defaultsSection takes the README and the result, and writes what the target cluster does on its own, from the platform's YAML,
// for what the translation doesnt set: the target profile and decisions set what the overlay applies, not the cluster's own defaults
func defaultsSection(b *strings.Builder, r *Result) {
	pl := r.m.For(r.To)
	if pl == nil {
		return
	}
	tr := pl.Translate
	type row struct{ setting, value string }
	var rows []row
	// the class a new cluster marks default, which a claim naming none lands on unless the translation gives it one
	switch dc := tr.DefaultClass; {
	case r.Variant != nil && r.Variant.NoDefaultClass:
		rows = append(rows, row{"Default StorageClass", "none, " + pl.Name + " clusters mark no class default"})
	case dc != nil && dc.Marked != "":
		rows = append(rows, row{"Default StorageClass", fmt.Sprintf("`%s`, %s, the same disks as `%s`", dc.Marked, dc.Tier, dc.Name)})
	case dc != nil && dc.Name != "":
		rows = append(rows, row{"Default StorageClass", fmt.Sprintf("`%s`, %s", dc.Name, dc.Tier)})
	}
	// a load balancer's and an Ingress's exposure, for one that doesnt say, the translation writes it on each it translates
	lbDefault, cls := tr.LoadBalancer.Default, tr.LoadBalancer.Class
	// checking if the variant has its own load balancer class, like EKS standard's, if so its default is the one
	if r.Variant != nil && r.Variant.LoadBalancerClass != "" {
		cls = r.Variant.LoadBalancerClass
	}
	if d, ok := tr.LoadBalancer.ClassDefaults[cls]; ok && cls != "" {
		lbDefault = d + ", with its class `" + cls + "`"
	}
	if lbDefault != "" {
		rows = append(rows, row{"Load balancer exposure, for a Service that doesn't say", lbDefault})
	}
	if tr.Ingress.Default != "" {
		rows = append(rows, row{"Ingress exposure, for one that doesn't say", tr.Ingress.Default})
	}
	// NetworkPolicy enforcement, which no translation can switch on
	if r.Variant != nil && r.Variant.EnforcesNetworkPolicies {
		rows = append(rows, row{"NetworkPolicy enforcement", "on"})
	} else if how := tr.NetworkPolicy.HowToEnforce; how != "" {
		rows = append(rows, row{"NetworkPolicy enforcement", "off until you " + how})
	}
	// the ranges the target chooses when the translation doesnt keep the source's
	net := tr.Network
	if rp := r.Ranges; rp == nil || rp.Pods == "" {
		if net.PodsFromNodes {
			rows = append(rows, row{"Pod addresses", "from the node network"})
		} else if net.PodDefault != "" {
			rows = append(rows, row{"Pod range", net.PodDefault})
		}
	}
	if rp := r.Ranges; (rp == nil || rp.Services == "") && net.ServiceDefault != "" {
		rows = append(rows, row{"Service range", net.ServiceDefault})
	}
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(b, "## Defaults you inherit\n\nWhat a new %s cluster does on its own, for anything this translation doesn't set and for what you add later.\n\n| Setting | On %s |\n|---|---|\n", pl.Name, pl.Name)
	for _, rw := range rows {
		fmt.Fprintf(b, "| %s | %s |\n", rw.setting, rw.value)
	}
	b.WriteString("\n")
}

// rangesSection takes the README and the result, and writes the target's ranges, the create flags for them, the addresses written out in the source's, and what outside the cluster names them
func rangesSection(b *strings.Builder, r *Result) {
	rp := r.Ranges
	if rp == nil {
		return
	}
	lim := r.m.For(r.To).Translate.Network
	b.WriteString("## Network ranges\n\n")
	src := r.m.For(r.From)
	b.WriteString(describeRanges(rp.Source, src != nil && src.Translate.Network.PodsFromNodes))
	// checking if the nodes addresses are known, if so theyre named too
	if len(rp.Source.Nodes) > 0 {
		fmt.Fprintf(b, " Its nodes are in %s.", strings.Join(rp.Source.Nodes, ", "))
	}
	fmt.Fprintf(b, " The choice is **%s**.\n\n", rp.Choice)
	b.WriteString("| Range | The target is created with | Flag |\n|---|---|---|\n")
	row := func(what, v, flag, def string) {
		if v == "" {
			v = "its own, " + def
		}
		if flag == "" {
			flag = "none"
		} else {
			flag = "`" + flag + "`"
		}
		fmt.Fprintf(b, "| %s | %s | %s |\n", what, v, flag)
	}
	if lim.PodsFromNodes {
		fmt.Fprintf(b, "| Pods | addresses from the node network | none |\n")
	} else {
		row("Pods", rp.Pods, lim.PodFlag, lim.PodDefault)
	}
	row("Services", rp.Services, lim.ServiceFlag, lim.ServiceDefault)
	b.WriteString("\n")
	if len(rp.Written) > 0 {
		b.WriteString("Addresses the export names inside the source's ranges, to change once the target exists (`setdrift verify` shows its ranges):\n\n")
		for _, w := range rp.Written {
			fmt.Fprintf(b, "- %s, %s: %s, in the source's %s range\n", shellmd.TextCell(w.Object), shellmd.InlineCode(w.Field), shellmd.TextCell(w.Address), w.Range)
		}
		b.WriteString("\n")
	}
	b.WriteString("### Outside the cluster\n\nThese name the source's ranges and don't move with the cluster. Check each:\n\n")
	for _, s := range []string{
		"Firewall rules and security groups that allow the node, pod or Service ranges",
		"Network peering, VPN and private links to other networks, whose routes name the ranges",
		"Allowlists in databases, APIs and SaaS services that name the cluster's outbound addresses",
		"DNS records and monitoring that point at node or load balancer addresses",
	} {
		fmt.Fprintf(b, "- %s\n", s)
	}
	b.WriteString("\n")
}

// identitiesDir holds the target's equivalents of each identity's permissions, reference templates outside the overlay's resources
const identitiesDir = "identities"

// writeIdentities takes the overlay's directory and the identity equivalents and writes each as the target cloud's own template in identities/, written fresh each run
func writeIdentities(dir string, eqs []identity.Equivalent) error {
	idDir := filepath.Join(dir, identitiesDir)
	// removing the templates of the last run first
	if err := os.RemoveAll(idDir); err != nil {
		return err
	}
	// going through each identity equivalent
	for _, e := range eqs {
		// checking if it carries no grant over, if so its only in the README
		if len(e.Grants) == 0 {
			continue
		}
		name := e.Source.File()
		// checking if the name is a bare file name, a report read from disk could name anything
		if name != filepath.Base(name) || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
			return fmt.Errorf("identity report for %s: its ServiceAccount isn't namespace/name, so translate won't write a file for it", e.Source.ServiceAccount)
		}
		// invoking Template for the target cloud's template, its defined in pkg/identity/equivalent.go
		b, err := e.Template()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(idDir, 0o750); err != nil {
			return err
		}
		if err := writeFile(filepath.Join(idDir, name), b); err != nil {
			return err
		}
	}
	return nil
}

// identitiesSection takes the result and writes the README's section on what each identity may do on the target, what came over into its template and what didnt
func identitiesSection(b *strings.Builder, r *Result) {
	// checking if there are no identity equivalents, if so the README gets no section
	if len(r.Equivalents) == 0 {
		return
	}
	fmt.Fprintf(b, "## Identity equivalents\n\n"+
		"For an identity that moves to %s instead of keeping its source cloud's (see Decisions), %s/ has a template per identity "+
		"with %s's equivalent of what it may do on the source, only the permissions SetDrift maps, and a placeholder for each resource. "+
		"It never grants more than the source. SetDrift assigns no IAM, so create and grant it yourself. What didn't come over:\n\n",
		r.To.Name(), identitiesDir, r.To.Name())
	// listing each identity, what came over and what didnt
	for _, e := range r.Equivalents {
		var got []string
		// collecting what each grant allows
		for _, g := range e.Grants {
			got = append(got, g.What)
		}
		line := "no permission SetDrift maps"
		// checking if any grant came over, if so the line names them and the template
		if len(got) > 0 {
			line = strings.Join(got, ", ") + " in " + identitiesDir + "/" + e.Source.File()
		}
		fmt.Fprintf(b, "- **%s** (%s): %s\n", shellmd.TextCell(e.Source.ServiceAccount), shellmd.TextCell(e.Source.Identity), shellmd.Prose(line))
		// listing each action that didnt come over, with why
		for _, u := range e.Unmapped {
			fmt.Fprintf(b, "  - not %s, %s\n", shellmd.TextCell(u.Action), shellmd.Prose(u.Why))
		}
	}
	b.WriteString("\n")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
