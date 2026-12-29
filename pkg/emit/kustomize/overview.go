// sums up what an export found, who manages what, what was applied by hand, what was held back and what could be cleaned up
// the cli prints it after an export and README.md has it as a section

package kustomize

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/finding"
	"setdrift.io/setdrift-engine/pkg/lifecycle"
	"setdrift.io/setdrift-engine/pkg/portability"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// CleanupCodes are the findings shown as cleanup suggestions, in order
var CleanupCodes = []string{"DELETION_STUCK", "TERMINATED_PODS_TO_CLEANUP", "JOBS_WITHOUT_TTL", "JOB_TTL_LONG", "CRONJOB_HISTORY_LIMIT", "DEPLOYMENT_HISTORY_LIMIT"}

// platformShownCodes are the findings still shown on an object the export leaves out as the platform's, the ones about something a person did or must clear
// PLATFORM_OBJECT_CHANGED says someone edited the platform's object, DELETION_STUCK that its deletion waits on a finalizer someone may have to remove
// the rest, like SECRET_IN_MANIFEST on a GKE DaemonSet or BARE_POD on a balloon Pod, are about how the platform builds its own objects, nothing anyone can change
var platformShownCodes = map[string]bool{"PLATFORM_OBJECT_CHANGED": true, "DELETION_STUCK": true}

// ShownFindings takes a resource and gives back the findings an export shows and counts for it, all of them but those on the platform's own objects that no one can act on
// the snapshot keeps every finding, this only decides what the summary and README.md show
// invoking Platform to tell the platform's objects, its defined in kustomize.go
func ShownFindings(r *snapshotv1alpha1.Resource) []*snapshotv1alpha1.Finding {
	// checking if r is the platform's, if not every finding is shown
	if !Platform(r) {
		return r.GetFindings()
	}
	var shown []*snapshotv1alpha1.Finding
	// going through r's findings to keep those about something a person did or must clear
	for _, f := range r.GetFindings() {
		// checking if its one of those codes
		if platformShownCodes[f.GetCode()] {
			shown = append(shown, f)
		}
	}
	return shown
}

// builtinNamespaces are created by kubernetes in every cluster, nobody applied them so theyre not listed as applied by hand
var builtinNamespaces = map[string]bool{"default": true, "kube-system": true, "kube-public": true, "kube-node-lease": true}

// Overview is what an export found, who manages what, what no tool manages, and what was held back
// the cli prints it and README.md has it
type Overview struct {
	// BySource counts every resource read, by who manages it
	BySource map[snapshotv1alpha1.Source]int
	// ByHand are the written resources no gitops tool, helm or operator manages, by namespace ("" for cluster-scoped), each as "<Kind> <name>"
	ByHand map[string][]string
	// HeldBack are the written resources other than Secrets that hold secret values in their manifest, so theyre in redacted/ instead of the kustomization
	// each is "<Kind> <namespace>/<name>" and where the values are
	HeldBack []Held
	// Secrets is how many Secrets need their values supplied
	Secrets int
	// Cleanup are the cleanup suggestions, e.g. Jobs without a ttl
	Cleanup []string
	// Hooks are the lifecycle stage's HOOKS_SKIPPED findings, one per namespace, the Helm and Argo CD hooks that run and arent written
	Hooks []string
	// RegionBound are the values in the written manifests bound to this cluster's region or account, once each, as "`value`: kind, bound to ..."
	RegionBound []string
	// NodeRoles are the node roles the export left out of kube-system's aws-auth, from its AWS_AUTH_NODE_ROLES_DROPPED finding, RESTORE.md says how to map the new cluster's
	NodeRoles []string
	// AWSAuthLeftOut tells if aws-auth held only those mappings, so the export leaves it out
	AWSAuthLeftOut bool
	// AWSAuthUnread tells if kube-system's aws-auth has the AWS_AUTH_ROLES_UNREAD finding, its mapRoles couldnt be read, so it was kept as written and may still map the source's node roles
	AWSAuthUnread bool
	// Incomplete are the findings that mean the export lacks what the source holds, each as "<message> (<CODE>)", for README.md, see finding.Incomplete
	// a message ending with an error a cluster gave is written as finding.Safe gives it, without the error's text
	// export exits 3 for them unless --allow-incomplete is given
	Incomplete []string
	// Warnings are the findings shown as warnings, each as "<message> (<CODE>)", with the resource first for one on a resource, for README.md, see finding.Warning
	Warnings []string
}

// Held is a resource written to redacted/ for a secret value in its manifest
type Held struct {
	// the resource, as "<Kind> <namespace>/<name>"
	Resource string
	// the paths of the secret values in its manifest
	Fields []string
}

// NewOverview sums up s, with unmanagedOnly only the unmanaged resources were written so only they count as written
func NewOverview(s *snapshotv1alpha1.Snapshot, unmanagedOnly bool) Overview {
	o := Overview{BySource: map[snapshotv1alpha1.Source]int{}, ByHand: map[string][]string{}}
	// the findings by code, each as a line naming its resource
	cleanup := map[string][]string{}
	// going through the snapshot's own findings first, the per-namespace ones like TERMINATED_PODS_TO_CLEANUP and JOBS_WITHOUT_TTL name their namespace themselves
	for _, f := range s.GetFindings() {
		cleanup[f.GetCode()] = append(cleanup[f.GetCode()], f.GetMessage())
		// invoking listed to keep it when its incomplete or a warning, its defined below
		o.listed(f, "")
	}
	// going through every resource the snapshot read
	for _, r := range s.GetResources() {
		// invoking MadeByExport to tell if the export made r from a workload's values, its defined in movesecrets.go
		made := MadeByExport(r)
		// checking if r was read from the cluster, if so its counted by who manages it
		if !made {
			o.BySource[r.GetProvenance().GetSource()]++
		}
		// going through r's shown findings to keep each as a possible cleanup suggestion, invoking ShownFindings to leave out the platform's own, its defined above
		for _, f := range ShownFindings(r) {
			// invoking qualified to name r, its defined below
			cleanup[f.GetCode()] = append(cleanup[f.GetCode()], fmt.Sprintf("%s %s: %s", r.Kind, qualified(r), f.GetMessage()))
			// invoking listed to keep it when its incomplete or a warning, naming r, its defined below
			o.listed(f, r.Kind+" "+qualified(r))
			// checking if its the node roles left out of aws-auth, if so theyre named, and invoking EmptyAWSAuth to tell if aws-auth was left out too, its defined in kustomize.go
			if f.GetCode() == awsAuthNodeRolesDropped {
				o.NodeRoles = append(o.NodeRoles, f.GetNames()...)
				o.AWSAuthLeftOut = EmptyAWSAuth(r)
			}
			// checking if aws-auth's mapRoles couldnt be read, if so the README says to check it by hand
			if f.GetCode() == awsAuthRolesUnread {
				o.AWSAuthUnread = true
			}
		}
		// invoking NotWritten and Unmanaged, both defined in kustomize.go, to skip what the export didnt write
		if NotWritten(r) || (unmanagedOnly && !Unmanaged(r)) {
			continue
		}
		isSecret := r.Kind == "Secret" && r.ApiVersion == "v1"
		// invoking NeedsValues to tell if someone must supply values for r, its defined in kustomize.go
		if NeedsValues(r) {
			// checking if r is a Secret, if so its counted, any other resource is listed as held back with where its values are
			if isSecret {
				o.Secrets++
			} else {
				h := Held{Resource: r.Kind + " " + qualified(r)}
				// one Labeler for the resource, so two secret-looking keys in it dont look the same, its defined in pkg/redact/label.go
				var labels redact.Labeler
				// going through r's redactions to collect the paths of its secret values
				for _, red := range r.GetRedactions() {
					// invoking needsValue to check if this one was taken out as a secret value or not read, its defined in kustomize.go
					if needsValue(red) {
						// invoking Path so a key that looks like a secret isnt shown in the README
						h.Fields = append(h.Fields, labels.Path(red.GetPath()))
					}
				}
				o.HeldBack = append(o.HeldBack, h)
			}
		}
		// checking if its neither a Secret nor a CRD, whose schemas show example values, if so regionBound lists its values bound to a region or account, its defined below
		if !isSecret && r.Kind != "CustomResourceDefinition" {
			o.regionBound(r)
		}
		// checking if no tool manages r and its not a built-in Namespace, if so it was applied by hand
		if Unmanaged(r) && !made && !(r.Kind == "Namespace" && builtinNamespaces[r.Name]) {
			o.ByHand[r.Namespace] = append(o.ByHand[r.Namespace], r.Kind+" "+r.Name)
		}
	}
	// keeping the hooks left out, their findings are already one per namespace in order
	o.Hooks = cleanup[lifecycle.HooksSkipped]
	// keeping the findings that are cleanup suggestions, in the order of CleanupCodes
	for _, code := range CleanupCodes {
		o.Cleanup = append(o.Cleanup, cleanup[code]...)
	}
	// sorting the applied-by-hand list of each namespace
	for ns := range o.ByHand {
		sort.Strings(o.ByHand[ns])
	}
	// sorting the held back resources by name
	sort.Slice(o.HeldBack, func(i, j int) bool { return o.HeldBack[i].Resource < o.HeldBack[j].Resource })
	return o
}

// listed takes a finding and the resource its on, empty for one about the read itself, and keeps it in Incomplete or Warnings by its class
// invoking finding.Of for the class, its defined in pkg/finding/finding.go, a code without one is a warning
// the line, on the terminal and in README.md alike, has finding.Safe's wording, so a message ending with an error a cluster gave has the reason class in place of the error's text
// invoking shownText on the wording too, its defined below, for a credential a message quotes some other way
func (o *Overview) listed(f *snapshotv1alpha1.Finding, on string) {
	l := shownText(finding.Safe(f.GetCode(), f.GetMessage())) + " (" + f.GetCode() + ")"
	// checking if its about a resource, if so the resource goes first
	if on != "" {
		l = on + ": " + l
	}
	// checking the finding's class, the others are shown by a section of their own or stay in the snapshot
	switch finding.Of(f.GetCode()).Class {
	case finding.Incomplete:
		o.Incomplete = append(o.Incomplete, l)
	case finding.Warning:
		o.Warnings = append(o.Warnings, l)
	}
}

// credentialKey matches a key that holds a credential, like password, token or authorization, and what parts it from its value, = or :, quoted or not
// with an auth scheme after it, like Bearer, so the value after the scheme is the one taken, as in Authorization: Bearer x
// the key can end a longer name, like db_password, apiToken or data.key, which a Secret's data or a flag can hold
var credentialKey = regexp.MustCompile(`(?i)((?:password|passwd|token|secret|api[_-]?key|authorization|bearer|credentials?|\bkey)["']?\s*[:=]\s*["']?(?:(?:bearer|basic|token)\s+)?)([^\s"',;}\]]+)`)

// credentialWord matches a flag or the Bearer scheme followed by its value after a space, as --password x and Bearer x, a flag starting a word
var credentialWord = regexp.MustCompile(`(?i)((?:(?:^|[\s"'(=])--?[\w-]*(?:password|passwd|token|secret|api-?key)|\bbearer)\s+)([^\s"',;}\]-][^\s"',;}\]]*)`)

// shownText takes a finding's wording and gives it back with each credential replaced by redact.Placeholder, the summary cuts each line to two terminal lines
// the value after a key like password, token or authorization goes, credentialKey and credentialWord are defined above
// then each word that reads as a credential on its own, invoking redact.HasCredential, its defined in pkg/redact/embedded.go
func shownText(msg string) string {
	msg = credentialKey.ReplaceAllString(msg, "${1}"+redact.Placeholder)
	msg = credentialWord.ReplaceAllString(msg, "${1}"+redact.Placeholder)
	words := strings.Fields(msg)
	// going through each word, without the punctuation around it
	for i, w := range words {
		if redact.HasCredential(strings.Trim(w, `"',;:()[]{}`)) {
			words[i] = redact.Placeholder
		}
	}
	return strings.Join(words, " ")
}

// incompleteMarkdown builds README.md's section on what the export lacks, empty when it lacks nothing
func (o Overview) incompleteMarkdown() string {
	// checking if the export is complete, if so theres no section
	if len(o.Incomplete) == 0 {
		return ""
	}
	var b strings.Builder
	// invoking text.Plural for the count, its defined in internal/text/text.go
	fmt.Fprintf(&b, "\n## Incomplete export\n\n"+
		"SetDrift couldn't read everything (%s), so applying this export\n"+
		"leaves out what it lacks. Fix each one and export again:\n\n", text.Plural(len(o.Incomplete), "finding", "findings"))
	// adding a line for each, invoking prose so no name in a message starts markup, its defined in manifest.go
	for _, l := range o.Incomplete {
		fmt.Fprintf(&b, "- %s\n", prose(l))
	}
	return b.String()
}

// regionBound adds the values in r's manifest bound to one region or account, each once
func (o *Overview) regionBound(r *snapshotv1alpha1.Resource) {
	var m map[string]any
	// checking if the manifest reads as JSON, if not its skipped
	if json.Unmarshal([]byte(r.GetManifestJson()), &m) != nil {
		return
	}
	// invoking portability.Scan for the values, its defined in pkg/portability/portability.go
	for _, f := range portability.Scan(r.Kind+" "+qualified(r), m) {
		// invoking code and prose so a value read from the cluster cant end its code span or start a link, both defined in manifest.go
		line := fmt.Sprintf("%s: %s, bound to %s", code(f.Value), prose(f.Kind), prose(f.Bound))
		// checking if its listed already, if not its added
		if !slices.Contains(o.RegionBound, line) {
			o.RegionBound = append(o.RegionBound, line)
		}
	}
}

// qualified gives r's name, with its namespace in front when it has one
func qualified(r *snapshotv1alpha1.Resource) string {
	// checking if r is cluster-scoped, if so its name alone
	if r.Namespace == "" {
		return r.Name
	}
	return r.Namespace + "/" + r.Name
}

// ByHandCount gives how many resources ByHand lists
func (o Overview) ByHandCount() int {
	n := 0
	// adding up the list of each namespace
	for _, l := range o.ByHand {
		n += len(l)
	}
	return n
}

// Namespaces gives ByHand's namespaces sorted, cluster-scoped ("") first
func (o Overview) Namespaces() []string {
	// invoking sortedMapKeys to sort them, its defined in restore.go
	return sortedMapKeys(o.ByHand)
}

// Grouped joins "<Kind> <name>" entries by kind, each kind as "Kind a, b", the kinds separated by semicolons in the order they first show up
func Grouped(entries []string) string {
	var kinds []string
	names := map[string][]string{}
	// going through the entries to collect the names of each kind
	for _, e := range entries {
		k, n, _ := strings.Cut(e, " ")
		// checking if this kind is new, if so it goes on the list of kinds
		if names[k] == nil {
			kinds = append(kinds, k)
		}
		names[k] = append(names[k], n)
	}
	parts := make([]string, len(kinds))
	// joining each kind with its names
	for i, k := range kinds {
		parts[i] = k + " " + strings.Join(names[k], ", ")
	}
	return strings.Join(parts, "; ")
}

// markdown builds the overview's section of README.md, empty when the overview found no item to list
func (o Overview) markdown() string {
	// invoking ByHandCount, its defined above, and checking if every list is empty, if so theres no section
	if o.ByHandCount() == 0 && len(o.HeldBack) == 0 && o.Secrets == 0 && len(o.Cleanup) == 0 && len(o.RegionBound) == 0 && len(o.Hooks) == 0 && len(o.NodeRoles) == 0 && !o.AWSAuthUnread && len(o.Warnings) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## What SetDrift found\n\n")
	// checking if anything was applied by hand, if so a table lists it by namespace
	// invoking text.Plural for the count, its defined in internal/text/text.go
	if n := o.ByHandCount(); n > 0 {
		fmt.Fprintf(&b, "**Applied by hand: %s.** No GitOps tool, Helm or operator manages these,\n"+
			"so this export is the only record of them. Adopt them into Git (export with\n"+
			"`--unmanaged-only` to write just these):\n\n", text.Plural(n, "resource", "resources"))
		b.WriteString("| Namespace | Resources |\n|---|---|\n")
		// invoking Namespaces and Grouped, both defined above, for a row per namespace, and prose so no name ends a cell or starts a link
		for _, ns := range o.Namespaces() {
			fmt.Fprintf(&b, "| %s | %s |\n", cmp.Or(prose(ns), "(cluster-scoped)"), prose(Grouped(o.ByHand[ns])))
		}
		b.WriteString("\n")
	}
	// checking if any resource was held back, if so each is listed with where its secret values are
	if len(o.HeldBack) > 0 {
		fmt.Fprintf(&b, "**Held back: %s with secret values in the manifest.** They are in\n"+
			"redacted/, not in the kustomization, so applying this export leaves them out.\n"+
			"Move the values into Secrets and reference them, and the next export\n"+
			"includes them:\n\n", text.Plural(len(o.HeldBack), "resource", "resources"))
		// adding a line for each held back resource
		for _, h := range o.HeldBack {
			fields := make([]string, len(h.Fields))
			// putting each path in its own code span
			for i, f := range h.Fields {
				fields[i] = code(f)
			}
			fmt.Fprintf(&b, "- %s: %s\n", prose(h.Resource), strings.Join(fields, ", "))
		}
		b.WriteString("\n")
	}
	// checking if any Secret needs its values, if so the section points at RESTORE.md
	if o.Secrets > 0 {
		fmt.Fprintf(&b, "**Secrets: %s whose values were left out.** RESTORE.md's secrets step\n"+
			"says how to supply them.\n\n", text.Plural(o.Secrets, "Secret", "Secrets"))
	}
	// checking if any hook was left out, if so each namespace's count gets a line, so the export doesnt look like it lost them
	if len(o.Hooks) > 0 {
		b.WriteString("**Hooks left out.** Helm and Argo CD hooks that run (Jobs, Pods and\n" +
			"Workflows) aren't written, since applying them would run them again. The\n" +
			"chart or app that owns them creates them on each install or sync.\n\n")
		// adding a line for each namespace
		for _, h := range o.Hooks {
			fmt.Fprintf(&b, "- %s\n", prose(h))
		}
		b.WriteString("\n")
	}
	// checking if node roles were left out of aws-auth, if so theyre named, so the README says what the new cluster needs mapped
	if len(o.NodeRoles) > 0 {
		// invoking nodeRoleWords and andList to name and join them, theyre defined in restore_awsauth.go
		fmt.Fprintf(&b, "**Node roles left out: %s.** The export took the source cluster's\n"+
			"node role mappings out of ConfigMap kube-system/aws-auth, so the source's nodes\n"+
			"can't join the new cluster. RESTORE.md's apply step says how to map the new\n"+
			"cluster's nodes.", andList(nodeRoleWords(o.NodeRoles)))
		// checking if aws-auth was left out, if so the README says why its not in the export
		if o.AWSAuthLeftOut {
			b.WriteString(" The ConfigMap held only these mappings, so the export leaves it out.")
		}
		b.WriteString("\n\n")
	}
	// checking if aws-auth's mapRoles couldnt be read, if so the README says it was kept as written and needs checking by hand
	if o.AWSAuthUnread {
		b.WriteString("**Node roles not checked.** The export couldn't read `mapRoles` in ConfigMap\n" +
			"kube-system/aws-auth, so it kept the ConfigMap as written. It may still map the\n" +
			"source cluster's node roles, so check each `mapRoles` item by hand before\n" +
			"applying. RESTORE.md's apply step says what to look for.\n\n")
	}
	// checking if any value is bound to this cluster's region or account, if so each is listed, since a rebuild elsewhere needs its own
	if len(o.RegionBound) > 0 {
		fmt.Fprintf(&b, "**Bound to one region or account: %s.** They work here and break in\n"+
			"another region, account or cloud. RESTORE.md lists where each one is:\n\n", text.Plural(len(o.RegionBound), "value", "values"))
		// adding a line for each value
		for _, v := range o.RegionBound {
			fmt.Fprintf(&b, "- %s\n", v)
		}
		b.WriteString("\n")
	}
	// checking if there are warnings, if so each gets a line
	if len(o.Warnings) > 0 {
		b.WriteString("**Warnings:**\n\n")
		// adding a line for each warning, invoking prose so no name in a message starts markup, its defined in manifest.go
		for _, w := range o.Warnings {
			fmt.Fprintf(&b, "- %s\n", prose(w))
		}
		b.WriteString("\n")
	}
	// checking if there are cleanup suggestions, if so each gets a line
	if len(o.Cleanup) > 0 {
		b.WriteString("**Cleanup suggestions** (SetDrift doesn't change the cluster):\n\n")
		// adding a line for each suggestion
		for _, c := range o.Cleanup {
			fmt.Fprintf(&b, "- %s\n", prose(c))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
