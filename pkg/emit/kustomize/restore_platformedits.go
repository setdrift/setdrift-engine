// writes RESTORE.md's notes on changes made to the platform's own objects
// the export carries such a change alone, normalize left out the platform's fields, so applying it sets those fields on the new cluster's own object
// on EKS an add-on's objects are better changed through the add-on's configuration values, and a change too recent to know it lasts isnt carried, it's asked about

package kustomize

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/normalize"
	"setdrift.io/setdrift-engine/pkg/provenance"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// eksAddonManager is the field manager EKS's managed add-ons write with, https://docs.aws.amazon.com/eks/latest/userguide/kubernetes-field-management.html
const eksAddonManager = "eks"

// editFields gives back the paths of the fields r's PLATFORM_EDIT_ONLY finding names, nil when r isnt a platform's object exported as its change
func editFields(r *snapshotv1alpha1.Resource) ([]string, bool) {
	for _, f := range r.GetFindings() {
		if f.GetCode() == normalize.PlatformEditOnly {
			return f.GetNames(), true
		}
	}
	return nil, false
}

// editLine writes one list item naming r and the fields its change sets, each a code span since they come from the snapshot
func editLine(r *snapshotv1alpha1.Resource, fields []string) string {
	ref := r.GetKind() + " " + r.GetName()
	if r.GetNamespace() != "" {
		ref = r.GetKind() + " " + r.GetNamespace() + "/" + r.GetName()
	}
	named := make([]string, len(fields))
	for i, f := range fields {
		named[i] = inlineCode(f)
	}
	// checking if no field is left, like a change normalize took out whole, if so the item says so
	if len(named) == 0 {
		return "- " + inlineCode(ref) + ": no field left to set\n"
	}
	return "- " + inlineCode(ref) + ": " + strings.Join(named, ", ") + "\n"
}

// platformEdits writes the apply step's note on the platform's objects exported as their change, and on the Istio add-on's mesh configuration, which is named for the source's revision
func (d *restoreData) platformEdits(p *playbook) {
	var lines []string
	// going through the written files for the platform's objects exported as their change
	for _, w := range d.written {
		if fields, ok := editFields(w.resource); ok && !w.referenceOnly {
			lines = append(lines, editLine(w.resource, fields))
		}
	}
	if len(lines) > 0 {
		p.printf("**Changes to the platform's own objects.** %s that the platform makes in every cluster %s changed on the source. "+
			"The export carries only the changed fields, not the objects, so `apply --server-side` sets them on the new cluster's own %s and leaves the rest as its platform made %s:\n\n",
			text.Plural(len(lines), "object", "objects"), text.Choose(len(lines) == 1, "was", "were"),
			text.Choose(len(lines) == 1, "copy", "copies"), text.Choose(len(lines) == 1, "it", "them"))
		for _, l := range lines {
			p.printf("%s", l)
		}
		p.printf("\nIf `apply` stops on a conflict over one of these fields, the new cluster's platform sets it too. " +
			"Keep its value, or rerun with `--force-conflicts` to set yours; the platform may put its own back.\n\n")
	}
	// invoking istioSharedConfigMaps to note the Istio add-on's mesh configuration, its defined below
	d.istioSharedConfigMaps(p)
}

// istioSharedConfigMapPrefix starts the name of the AKS Istio add-on's mesh configuration ConfigMap, the rest of it is the revision it applies to, like asm-1-24
// https://learn.microsoft.com/azure/aks/istio-meshconfig
const istioSharedConfigMapPrefix = "istio-shared-configmap-"

// istioSharedConfigMaps writes a note for each written mesh configuration of the AKS Istio add-on, the add-on reads it only under its revision's name, so on a target with another revision it's renamed
func (d *restoreData) istioSharedConfigMaps(p *playbook) {
	for _, w := range d.written {
		r := w.resource
		rev, ok := strings.CutPrefix(r.GetName(), istioSharedConfigMapPrefix)
		if w.referenceOnly || r.GetApiVersion() != "v1" || r.GetKind() != "ConfigMap" || r.GetNamespace() != "aks-istio-system" || !ok || rev == "" {
			continue
		}
		bucket := path.Dir(path.Dir(w.path))
		p.printf("**ConfigMap %s is the Istio add-on's mesh configuration for revision %s.** "+
			"The add-on reads it only under the name of a revision it runs, `%s<revision>`. "+
			"See which revision the new cluster runs, from its istiod Deployments, named `istiod-<revision>`; "+
			"if it isn't %s, change `metadata.name` in `%s/%s` to `%s<revision>` before applying. "+
			"Before a canary upgrade, copy it for the new revision too: "+
			"https://learn.microsoft.com/azure/aks/istio-meshconfig#mesh-configuration-and-upgrades\n\n",
			inlineCode("aks-istio-system/"+r.GetName()), inlineCode(rev), istioSharedConfigMapPrefix,
			inlineCode(rev), bucket, strings.TrimPrefix(w.path, bucket+"/"), istioSharedConfigMapPrefix)
		p.code(`kubectl --context "$DST" -n aks-istio-system get deployments`)
	}
}

// heldEdits writes the note on changes to the platform's objects the export didnt carry, too recent to know they last, fought over with the platform,
// or that cant be told from the platform's own write, each one an ask to keep or leave out, and the objects exported whole with a recent change in them, to check before applying
func (d *restoreData) heldEdits(p *playbook) {
	var recent, whole, conflict, unknown []string
	// going over every resource, a change held back can be on one exported with its other changes, or on the platform's own
	for _, r := range d.s.GetResources() {
		ref := r.GetKind() + " " + r.GetName()
		if r.GetNamespace() != "" {
			ref = r.GetKind() + " " + r.GetNamespace() + "/" + r.GetName()
		}
		// exportedWhole tells if the resource is a changed platform object exported whole, its change wasnt split out by normalize
		has := func(code string) bool {
			return slices.ContainsFunc(r.GetFindings(), func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == code })
		}
		exportedWhole := has("PLATFORM_OBJECT_CHANGED") && !has(normalize.PlatformEditOnly)
		for _, f := range r.GetFindings() {
			// the finding's words name field managers from the cluster, so textCell keeps them from reading as markdown, its defined in internal/shellmd
			line := fmt.Sprintf("- %s %s.\n", inlineCode(ref), strings.TrimSuffix(textCell(f.GetMessage()), "."))
			switch {
			case f.GetCode() == provenance.PlatformEditRecent && exportedWhole:
				whole = append(whole, line)
			case f.GetCode() == provenance.PlatformEditRecent:
				recent = append(recent, line)
			case f.GetCode() == provenance.PlatformEditConflict:
				conflict = append(conflict, line)
			case f.GetCode() == provenance.PlatformEditUnknown:
				unknown = append(unknown, line)
			}
		}
	}
	// section writes one group of lines under its heading words
	section := func(lines []string, format string, args ...any) {
		if len(lines) == 0 {
			return
		}
		p.printf(format, args...)
		for _, l := range lines {
			p.printf("%s", l)
		}
		p.printf("\n")
	}
	section(recent, "**Changes too recent to keep yet.** The export left out %s to the platform's own objects made less than %s before the snapshot, "+
		"a platform can put a change back in that time. Keep or leave out each:\n\n", text.Choose(len(recent) == 1, "a change", "changes"), editWindowWords)
	section(whole, "**Exported whole with a recent change.** %s can't be split by who changed %s, so %s exported with a change made less than %s before the snapshot. "+
		"Check it before you apply:\n\n", text.Plural(len(whole), "object", "objects"), text.Choose(len(whole) == 1, "it", "them"),
		text.Choose(len(whole) == 1, "it is", "they are"), editWindowWords)
	section(conflict, "**Changes the platform may be putting back.** On %s, the platform and someone else both wrote the object recently, the change after the platform's own write. "+
		"Something may be re-applying a change the platform reverts, so the export left it out for now:\n\n", text.Plural(len(conflict), "object", "objects"))
	section(unknown, "**Changes SetDrift can't tell from the platform's own.** The export left out %s the cluster doesn't show as yours or the platform's. Keep or leave out each:\n\n",
		text.Choose(len(unknown) == 1, "a change", "changes"))
}

// editWindowWords words provenance.EditWindow for RESTORE.md, invoking provenance.EditWindowWords, its defined in pkg/provenance/lasting.go
var editWindowWords = provenance.EditWindowWords()

// eksAddonEdits writes the EKS playbook's note on add-on objects exported as their change, EKS's docs say to change an add-on through its configuration values,
// a hand edit makes the add-on's next update stop on a conflict, or with OVERWRITE put the field back
// the note names the fields, never their values, which can hold secrets
func (d *restoreData) eksAddonEdits(q *playbook) {
	var lines []string
	for _, w := range d.written {
		r := w.resource
		fields, ok := editFields(r)
		// checking if its an object EKS's add-ons wrote, from its field managers, and exported as its change
		if !ok || w.referenceOnly || !slices.ContainsFunc(r.GetFieldManagers(), func(m *snapshotv1alpha1.FieldManager) bool { return m.GetManager() == eksAddonManager }) {
			continue
		}
		lines = append(lines, editLine(r, fields))
	}
	if len(lines) == 0 {
		return
	}
	q.printf("**Changes to add-on objects.** EKS add-ons own %s, and the export carries the change of each, the fields below. "+
		"A change applied by hand makes the add-on's next update stop on a conflict, or with `OVERWRITE` put it back "+
		"(https://docs.aws.amazon.com/eks/latest/userguide/kubernetes-field-management.html). "+
		"Set the same fields in the add-on's configuration values instead, and take the %s out of the export's kustomization.yaml:\n\n",
		text.Plural(len(lines), "object", "objects"), text.Choose(len(lines) == 1, "file", "files"))
	for _, l := range lines {
		q.printf("%s", l)
	}
	var names []string
	// listing the source's add-ons, when the export read them, so the add-on that owns each object can be picked
	for _, a := range d.s.GetInventory().GetAws().GetAddons() {
		names = append(names, inlineCode(a.GetName()))
	}
	q.printf("\n")
	if len(names) > 0 {
		q.printf("The source's add-ons are %s. ", andList(names))
	}
	q.printf("Find the keys an add-on takes, write the values into a file, and update it:\n\n")
	q.code(`aws eks describe-addon-configuration --region "$REGION" --addon-name '<add-on>' --addon-version '<version>' --query configurationSchema --output text`,
		`aws eks update-addon --region "$REGION" --cluster-name "$DST_CLUSTER" --addon-name '<add-on>' --configuration-values 'file://<add-on>-values.json' --resolve-conflicts PRESERVE`)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
