// compares through a translation for diff --translation-dir, reading the translation, the export it came from and the export's snapshot
// works out which side is the translation's target by the setdrift.io/translation annotation its objects carry, and sorts the differences through it

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/internal/untrusted"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/lifecycle"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
	"setdrift.io/setdrift-engine/pkg/translate"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// translationInput holds a translation read for diff, with the export it came from, so diff can sort the differences through it
type translationInput struct {
	// where the translation is, and the cluster directory it belongs to
	dir folder
	// the translation's stamp, its code, id and platforms
	stamp *translate.Stamp
	// the export's snapshot, what the source was when it was translated
	exported *snapshotv1alpha1.Snapshot
	// the objects the translation's overlay builds
	built []*unstructured.Unstructured
	// says why an object names the source platform on purpose, from the decisions file
	explain func(*unstructured.Unstructured) string
	// says when a ServiceAccount keeps its cloud identity by decision
	kept func(*unstructured.Unstructured) string
	// something the user should know, like a translation older than its export, empty when theres none
	note string
}

// loadTranslation takes a directory and reads the translation there for diff, with the export snapshot and decisions it needs
// it refuses anything but a translation and says what to give instead, so a wrong directory fails before either side is read
func loadTranslation(dir string) (*translationInput, error) {
	// invoking folderKind to tell what kind of folder dir is, its defined in folders.go
	f := folderKind(dir)
	// checking what kind of folder dir is, only a translation goes on
	switch f.kind {
	case folderTranslation:
	case folderExport:
		return nil, fmt.Errorf("--translation-dir %s is an export, not a translation: give one of its translations%s", dir, translationsOf(dir))
	case folderPlatformSet:
		return nil, fmt.Errorf("--translation-dir %s is the export's own platform set (%s), not a translation: give one of the export's translations%s", dir, f.rel, translationsOf(f.root))
	default:
		return nil, fmt.Errorf("--translation-dir %s isn't a translation (it has no %s): give the directory setdrift translate wrote, like <path-to-export>/clusters/<cluster>/translations/te2g", dir, translate.StampFile)
	}
	// checking if the stamp has a code, without one diff cant match the annotations
	if f.stamp.Code == "" {
		return nil, errNoTranslationCode
	}
	in := &translationInput{dir: f, stamp: f.stamp}
	// invoking kustomize.ReadExportInfo to read when the export was taken, its defined in pkg/emit/kustomize/exportinfo.go
	info, err := kustomize.ReadExportInfo(f.root)
	if err != nil {
		return nil, err
	}
	// invoking exportSnapshot to find the snapshot the export took, the source as it was translated, its defined below
	snapPath, err := exportSnapshot(f.root, info)
	if err != nil {
		return nil, err
	}
	// reading the snapshot file
	raw, err := os.ReadFile(snapPath) //#nosec G304 -- inside the export the user named
	if err != nil {
		return nil, readError(snapPath, err)
	}
	// invoking snapshot.Parse to decode it, its defined in pkg/snapshot/snapshot.go
	if in.exported, err = snapshot.Parse(raw); err != nil {
		return nil, fmt.Errorf("%s: %w", snapPath, err)
	}
	// invoking redactFile to put every value in it through the redactor, as an older version may have written the export, its defined in internal/untrusted/untrusted.go
	if err := untrusted.Snapshot(context.Background(), in.exported); err != nil {
		return nil, fmt.Errorf("%s: %w", snapPath, err)
	}
	// invoking kustomize.MoveEnvSecrets for the objects as export wrote them, workloads reading their redacted values from a new Secret, its defined in pkg/emit/kustomize/movesecrets.go
	in.exported = kustomize.MoveEnvSecrets(in.exported)
	dirAbs := filepath.Join(f.root, filepath.FromSlash(f.rel))
	// invoking verify.Build to build the translation as kubectl apply -k would, its defined in pkg/verify/dryrun.go
	if in.built, err = verify.Build(f.root, dirAbs); err != nil {
		return nil, err
	}
	// invoking redactBuilt to put each built object through the redactor too, the translation's files came from the export, its defined in internal/untrusted/untrusted.go
	if err := untrusted.Objects(context.Background(), in.built); err != nil {
		return nil, fmt.Errorf("%s: %w", dirAbs, err)
	}
	// invoking translate.ReadDecisions to read the choices made for the translation, its defined in pkg/translate/write.go
	ds, err := translate.ReadDecisions(dirAbs)
	if err != nil {
		return nil, err
	}
	// invoking translate.Explainer and translate.IdentityKept to turn the decisions into lookups, theyre defined in pkg/translate/write.go
	in.explain, in.kept = translate.Explainer(ds), translate.IdentityKept(ds)
	// checking if the export was taken again after the translation, if so the translation may be behind it
	if info != nil && f.stamp != nil {
		// reading both times, an unreadable one leaves the note out
		ex, e1 := time.Parse(time.RFC3339, info.ExportedAt)
		tr, e2 := time.Parse(time.RFC3339, f.stamp.TranslatedAt)
		// checking if both times read and the export is the newer one
		if e1 == nil && e2 == nil && ex.After(tr) {
			in.note = fmt.Sprintf("Note: the export was taken again (%s) after this translation (%s): run setdrift translate %s --to %s to bring it in step.", info.ExportedAt, f.stamp.TranslatedAt, exportRootOf(f.root), f.stamp.To)
		}
	}
	return in, nil
}

// translationsOf takes an export or cluster directory and lists its translations for an error message, or says translate writes them when it has none
func translationsOf(dir string) string {
	roots := []string{dir}
	// checking if dir is an export's root, if so each of its clusters is searched
	// the error is dropped, filepath.Glob only fails on a malformed pattern and this one is fixed
	if m, _ := filepath.Glob(filepath.Join(dir, "clusters", "*")); len(m) > 0 {
		roots = m
	}
	var found []string
	// going through each root for the translations under it
	for _, r := range roots {
		// the error is dropped, filepath.Glob only fails on a malformed pattern and this one is fixed
		m, _ := filepath.Glob(filepath.Join(r, capability.TranslationsDir, "*", translate.StampFile))
		// keeping each translation directory, the one holding the stamp
		for _, s := range m {
			found = append(found, filepath.Dir(s))
		}
	}
	// checking if any were found, if not the message says translate writes them
	if len(found) == 0 {
		return " (it has none yet: setdrift translate writes them)"
	}
	sort.Strings(found)
	return ", like " + strings.Join(found, " or ")
}

// exportSnapshot takes a cluster directory and its export info and gives back the path of the snapshot the export took when it was written
// its the one .setdrift-export names in snapshots/, since that snapshot is the source as it was translated
func exportSnapshot(clusterRoot string, info *kustomize.ExportInfo) (string, error) {
	// invoking exportRootOf to find the export root above the cluster directory, its defined in folders.go
	root := exportRootOf(clusterRoot)
	// checking if .setdrift-export doesnt record when the export was taken, if so the snapshot cant be found and thats a terminal error
	if info == nil || info.ExportedAt == "" {
		return "", fmt.Errorf("%s doesn't record when it was exported, so diff can't find the snapshot the translation came from: export again", clusterRoot)
	}
	// invoking kustomize.ExportSnapshot to find the export's own snapshot, by the name and id the export recorded, its defined in pkg/emit/kustomize/exportinfo.go
	path, _ := kustomize.ExportSnapshot(root, info)
	// checking if the snapshot is there, export --no-snapshot leaves it out
	if path == "" {
		return "", fmt.Errorf("the export at %s has no snapshot from when it was taken (%s) in %s/, which diff compares through the translation: export again without --no-snapshot", root, info.ExportedAt, snapshotsDir)
	}
	return path, nil
}

// direction takes both sides and tells if theyre the other way around, the target given first, by the translation's annotation on their objects, else by their platforms
// it gives back why when it swaps, and an error when neither side is the translation's target
func (in *translationInput) direction(sa, sb *snapshotv1alpha1.Snapshot) (swap bool, why string, err error) {
	code := in.stamp.Code
	// invoking tattooed to count each side's annotated objects, its defined below
	ta, tb := tattooed(sa, code), tattooed(sb, code)
	// checking which side carries the translation's annotation, if only one does its the target
	switch {
	case tb > 0 && ta == 0:
		return false, "", nil
	case ta > 0 && tb == 0:
		return true, fmt.Sprintf("the first side's objects carry this translation's annotation (setdrift.io/translation: %s), so it's the target, and the sides are compared the other way around", code), nil
	}
	// invoking distribution to read each side's platform, its defined below
	da, db := distribution(sa), distribution(sb)
	to, from := platform.Distribution(in.stamp.To), platform.Distribution(in.stamp.From)
	// checking which side runs on the target platform, if only one does its the target
	switch {
	case db == to && da != to:
		return false, "", nil
	case da == to && db != to:
		return true, fmt.Sprintf("the first side is %s, the translation's target, and the second isn't, so they're compared the other way around", to.Name()), nil
	}
	// neither side is the target, which is a terminal error
	return false, "", fmt.Errorf("neither side is this translation's target: it's %s, and its objects carry setdrift.io/translation: %s once applied. Compare the %s cluster it was applied to with its source (%s)",
		in.describeDirection(), code, to.Name(), from.Name())
}

// describeDirection names the translation for a message, its folder's describe is defined in folders.go
func (in *translationInput) describeDirection() string { return in.dir.describe() }

// tattooed takes a snapshot and a translation code and counts the objects that carry the annotation with this code, of any run of it, so direction can tell the target
func tattooed(s *snapshotv1alpha1.Snapshot, code string) int {
	return len(tattoos(s, code))
}

// tattoos takes a snapshot and a translation code and gives back the annotation value on each object that carries this code, code-id, or the code alone from before ids
// it reads the manifest json as text, which avoids decoding every object
func tattoos(s *snapshotv1alpha1.Snapshot, code string) []string {
	var out []string
	// the annotation as it appears in the manifest json, its value follows
	key := `"` + capability.TranslationAnnotation + `":"`
	// going through the objects for the annotation
	for _, r := range s.GetResources() {
		m := r.GetManifestJson()
		i := strings.Index(m, key)
		// checking if the object carries the annotation at all
		if i < 0 {
			continue
		}
		// cutting the value out, up to its closing quote
		v := m[i+len(key):]
		v = v[:strings.IndexByte(v, '"')]
		// checking if the value is this translation's, code-id or the code alone
		if v == code || strings.HasPrefix(v, code+"-") {
			out = append(out, v)
		}
	}
	return out
}

// olderApply takes the target side and says when its objects were applied from another run of the translation than this one, empty when theyre all from this one
// a stale apply shows up as differences, so the note tells the user to apply the current translation
func (in *translationInput) olderApply(target *snapshotv1alpha1.Snapshot) string {
	// the value this run of the translation writes
	want := in.stamp.Code + "-" + in.stamp.ID
	// checking if the stamp has an id, a translation from before ids cant tell its runs apart
	if in.stamp.ID == "" {
		return ""
	}
	// counting the objects from each other run
	others := map[string]int{}
	for _, v := range tattoos(target, in.stamp.Code) {
		// checking if the object came from another run
		if v != want {
			others[v]++
		}
	}
	// checking if any came from another run, if not theres no note
	if len(others) == 0 {
		return ""
	}
	var parts []string
	// naming each other run with its count
	for v, n := range others {
		parts = append(parts, fmt.Sprintf("%d from %s", n, v))
	}
	sort.Strings(parts)
	return fmt.Sprintf("Note: some of the target's objects were applied from another run of this translation (%s), not this one (%s): apply the current translation, kubectl apply --server-side -k %s",
		strings.Join(parts, ", "), want, filepath.Join(in.dir.root, filepath.FromSlash(in.dir.rel)))
}

// distribution takes a snapshot and gives back its platform as the export classified it, Unknown when it didnt
func distribution(s *snapshotv1alpha1.Snapshot) platform.Distribution {
	c := s.GetCluster().GetClassification()
	// checking if the export classified the cluster, if not its platform is unknown
	if c == nil {
		return platform.Unknown
	}
	// invoking platform.FromProto to read the classification, its defined in pkg/platform/probe.go
	return platform.FromProto(c).Distribution
}

// forDiff gives back the translation in the shape diff sorts by, the exported and translated objects keyed the way diff keys them, with what was left out on purpose and why
func (in *translationInput) forDiff() (diff.Translation, error) {
	t := diff.Translation{Code: in.stamp.Code, Exported: map[diff.Key]any{}, Translated: map[diff.Key]any{}}
	// invoking capability.Load for the capability map heldBack needs, its defined in pkg/capability/capability.go
	capMap, err := capability.Load()
	if err != nil {
		return t, err
	}
	// why each object the export left out on purpose wasnt moved
	notMoved := map[diff.Key]string{}
	// going through the exported objects, keying each the way diff does
	for _, r := range in.exported.GetResources() {
		// checking if its a platform object, those arent part of the generic set the translation came from
		// invoking kustomize.Platform, its defined in pkg/emit/kustomize/kustomize.go
		if kustomize.Platform(r) {
			continue
		}
		var m any
		// decoding the object from its manifest json
		if err := json.Unmarshal([]byte(r.GetManifestJson()), &m); err != nil {
			return t, fmt.Errorf("the export's snapshot, %s %s/%s: %w", r.GetKind(), r.GetNamespace(), r.GetName(), err)
		}
		k := diff.Key{Group: kube.Group(r.GetApiVersion()), Kind: r.GetKind(), Namespace: r.GetNamespace(), Name: r.GetName()}
		t.Exported[k] = m
		// checking if the export left the object out on purpose, if so diff gets the reason
		switch {
		case kustomize.ReferenceOnly(r):
			notMoved[k] = "holds secret values, which SetDrift never moves: supply them as RESTORE.md's secrets step says"
		case kustomize.RanOnce(r):
			notMoved[k] = "ran once, so the export leaves it out"
		case kustomize.EmptyAWSAuth(r):
			notMoved[k] = "held only the source cluster's node role mappings, so the export leaves it out"
		case lifecycle.Deleting(r):
			notMoved[k] = "being deleted on the source, so the export leaves it out and the target doesn't get it"
		case heldBack(capMap, r):
			notMoved[k] = "manages a real cloud resource, held back in cloud-resources/: RESTORE.md moves it on purpose"
		}
	}
	// going through the objects the translation builds, keying each the way diff does
	for _, o := range in.built {
		// invoking diff.Plain to put the object in the same plain shape as the exported ones, its defined in pkg/diff/translation.go
		m, err := diff.Plain(o.Object)
		if err != nil {
			return t, err
		}
		gvk := o.GroupVersionKind()
		t.Translated[diff.Key{Group: gvk.Group, Kind: gvk.Kind, Namespace: o.GetNamespace(), Name: o.GetName()}] = m
	}
	// handing diff the lookups, why an object wasnt moved, why it names the source platform, and whether it keeps its cloud identity
	t.NotMoved = func(k diff.Key) string { return notMoved[k] }
	t.Explain = func(m any) string {
		obj, ok := m.(map[string]any)
		// checking if its not an object, if so theres no explanation
		if !ok {
			return ""
		}
		return in.explain(&unstructured.Unstructured{Object: obj})
	}
	t.Kept = func(m any) string {
		obj, ok := m.(map[string]any)
		// checking if its not an object, if so it keeps no identity
		if !ok {
			return ""
		}
		return in.kept(&unstructured.Unstructured{Object: obj})
	}
	return t, nil
}

// heldBack takes the capability map and a resource and tells if export held it back in cloud-resources/, as an object of an operator that creates cloud resources
func heldBack(m *capability.Map, r *snapshotv1alpha1.Resource) bool {
	// invoking CloudResourceOperator to find an operator for the resource api group, its defined in pkg/capability/capability.go
	op, _ := m.CloudResourceOperator(kube.Group(r.GetApiVersion()), r.GetKind())
	return op != nil && !kustomize.ReferenceOnly(r)
}

// errNoTranslationCode is the terminal error for a stamp written before codes, which diff cant match annotations to
var errNoTranslationCode = errors.New("this translation was written before translations had codes: run setdrift translate again")

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
