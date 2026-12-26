// prints and writes what setdrift verify found, the differences grouped by cause with their values and who changed them, the likely cause overall, and the report files

package main

import (
	"bytes"
	"encoding/json"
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
	"time"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// verifyDocument is one verify run as the report files hold it, the printed result reads from it too
type verifyDocument struct {
	// when the run started, in RFC3339
	VerifiedAt string `json:"verifiedAt"`
	// the kubeconfig context verify ran against
	Context string `json:"context"`
	// the cluster's name, from that context
	Cluster string `json:"cluster"`
	// the directory that was checked, the cluster's or its platform set's
	Directory string `json:"directory"`
	// Set says which set was checked, and why
	Set string `json:"set"`
	// the cluster the export came from, as the export recorded it
	ExportCluster string `json:"exportCluster,omitempty"`
	// when the export was taken, as the export recorded it
	ExportedAt string `json:"exportedAt,omitempty"`
	// SameCluster tells if this is the cluster the export came from, its absent when unknown
	SameCluster *bool `json:"sameCluster,omitempty"`
	// Identity is who the cluster says the credentials are, when a resource could not be checked
	Identity string `json:"identity,omitempty"`
	// whether the run passed, after the network policy checks
	Passed bool `json:"passed"`
	// which part of the test a failed run missed, from failReason in verify.go
	FailReason string `json:"failReason,omitempty"`
	// what most likely explains the differences, from likelyCause below
	LikelyCause string `json:"likelyCause,omitempty"`
	// the dry-run results themselves
	Report verify.Report `json:"report"`
	// the summary of the differences that likelyCause reads
	Analysis verify.Analysis `json:"analysis"`
	// NetworkPolicy is the network policy check, absent when the export's NetworkPolicies work the same on any cluster
	NetworkPolicy *networkPolicyCheck `json:"networkPolicy,omitempty"`
	// PolicyKinds are the checks of the other policy kinds, like CiliumNetworkPolicy, one each
	PolicyKinds []*networkPolicyCheck `json:"policyKinds,omitempty"`
	// Ranges is the source's network ranges against this cluster's, absent when the translation recorded none
	Ranges *rangesCheck `json:"ranges,omitempty"`
}

// causes are the groups the differences print in, by Diff.Kind, in this order, with the heading each group gets
var causes = []struct {
	// the Diff.Kind the group holds
	kind verify.Kind
	// the heading the group prints under
	title string
}{
	{verify.KindWontWork, "Won't work on this platform (they name another platform's features)"},
	{verify.KindChanged, "Fields differ"},
	{verify.KindNotInCluster, "Not in the cluster (applying would create them)"},
	{verify.KindNotServed, "Type not served by the cluster (its CRD is missing)"},
	{verify.KindLost, "Spec or data missing from the export"},
	{verify.KindRejected, "Rejected by the cluster"},
	{verify.KindNotChecked, "Not checked: no permission (not counted)"},
}

// likelyCause takes a run and says what most likely explains its differences, or "" for a clean run
// the first cause that fits wins, missing permissions, then a different cluster, changes since the export, one common field, missing resources, missing CRDs
func likelyCause(d verifyDocument) string {
	a, r := d.Analysis, d.Report
	n := len(r.Diffs)
	// resources naming another platform's features are the cause to fix first, since the rest may follow from them
	// one a translation's decision explains is no cause, its decided
	wont, explained := 0, 0
	// counting the explained differences and the unexplained ones that wont work here
	for _, df := range r.Diffs {
		// checking if its explained, if not whether it names another platform's features
		switch {
		case df.Explanation != "":
			explained++
		case df.Kind == verify.KindWontWork:
			wont++
		}
	}
	// checking if every difference is explained and every resource was checked, if so theres no cause to name
	if n > 0 && explained == n && len(r.NotChecked) == 0 {
		return ""
	}
	// checking if any resource names another platform's features, if so thats the cause
	if wont > 0 {
		return fmt.Sprintf("%s would apply here but not work: %s another platform's features, like its load balancer class, storage provisioner or identity annotation. Each one below says what it names.", text.Plural(wont, "resource", "resources"), text.Word(wont, "it names", "they name"))
	}
	// checking if at least as many resources couldnt be checked as differ, if so missing permissions are the likely cause
	if nc := len(r.NotChecked); nc > 0 && nc >= n {
		who := "These credentials"
		// checking if we know who the credentials belong to, if so the cause names them
		if d.Identity != "" {
			who += " (" + d.Identity + ")"
		}
		// invoking refusals to say what was refused and how to fix it, its defined in verify.go
		return fmt.Sprintf("%s could not check %s, which are not counted: %s.", who, text.Plural(nc, "resource", "resources"), refusals(r.NotChecked, d.Identity))
	}
	// checking each cause in turn, the first that fits is the answer
	// most of them need at least half of the differences to share the cause
	switch {
	// no resource differs, so the cause is empty
	case n == 0:
		return ""
	// this isnt the export's cluster and some of the export isnt in it, so its not applied here yet, or not all of it
	case d.SameCluster != nil && !*d.SameCluster && a.ByKind[verify.KindNotInCluster]+a.ByKind[verify.KindNotServed] > 0:
		return notAppliedCause(r, a)
	// this isnt the export's cluster, so differences are expected
	case d.SameCluster != nil && !*d.SameCluster:
		return fmt.Sprintf("This is a different cluster than the export came from (%s), so differences are expected: "+
			"to see how the two clusters differ, run setdrift diff on them.", d.ExportCluster)
	// at least half were written after the export
	case a.ChangedAfterExport*2 >= n:
		when := ""
		// checking if the export recorded when it was taken, if so the cause says when, an export without the time leaves it out
		if d.ExportedAt != "" {
			when = " (" + d.ExportedAt + ")"
		}
		// invoking writers to list who wrote them, its defined below
		return fmt.Sprintf("The cluster changed after the export%s: %d of the %d resources were written since, by %s. "+
			"The export is not wrong: export again to include the changes, or review them as drift.",
			when, a.ChangedAfterExport, n, writers(a.Writers))
	// one field differs on most changed resources, the Analysis found it
	case a.CommonField != "":
		return fmt.Sprintf("One field differs on %d of the changed resources: %s. Something in the cluster sets it on each "+
			"(a mutating webhook, a service mesh, a controller), or the export should leave it out; if the export should, "+
			"please report it: https://github.com/setdrift/setdrift-engine/issues", a.CommonCount, a.CommonField)
	// at least half are missing from the cluster
	case a.ByKind[verify.KindNotInCluster]*2 >= n:
		return fmt.Sprintf("%d of the %d are not in the cluster: deleted after the export, or the export comes from another cluster "+
			"(check --context).", a.ByKind[verify.KindNotInCluster], n)
	// at least half are types the cluster doesnt serve, their CRDs are missing
	case a.ByKind[verify.KindNotServed]*2 >= n:
		return "Most are custom resources whose CustomResourceDefinitions the cluster lacks: create the CRDs first (see above), then verify again."
	}
	return ""
}

// notAppliedCause takes the report of another cluster missing some of the export and says its not applied there yet, with what applying it would overwrite
func notAppliedCause(r verify.Report, a verify.Analysis) string {
	n := a.ByKind[verify.KindNotInCluster] + a.ByKind[verify.KindNotServed]
	msg := fmt.Sprintf("The export isn't applied to this cluster yet, or not all of it: %s here.", text.Plural(n, "resource isn't", "resources aren't"))
	// counting what applying would overwrite, the objects already here with other contents
	changes := 0
	for _, c := range r.Collisions {
		// checking if applying would change it, if so its counted
		if c.Changes {
			changes++
		}
	}
	// checking if some would be overwritten, if so the cause says so before saying to apply
	if changes > 0 {
		// invoking unreadSuffix to add what couldnt be read, so the count above isnt taken as all of it, its defined below
		return msg + fmt.Sprintf(" Applying it would change %s already here, listed under \"Already in this cluster\". Decide on each first.", text.Plural(changes, "object", "objects")) + unreadSuffix(r) + partlyCause(r)
	}
	// checking if some are listed without a change, a namespace already there or a refused dry-run, if so the cause points to them
	if len(r.Collisions) > 0 {
		msg += fmt.Sprintf(" %s already here, listed under \"Already in this cluster\". Check %s first.", text.Plural(len(r.Collisions), "object is", "objects are"), text.Choose(len(r.Collisions) == 1, "it", "them"))
		// checking if some are namespaces whose contents couldnt be listed, if so the cause names the permission
		if n, _ := unlisted(r); n > 0 {
			msg += fmt.Sprintf(" For %s, verify couldn't list what %s, which needs the list permission.", text.Plural(n, "namespace", "namespaces"), text.Choose(n == 1, "it holds", "they hold"))
		}
		// checking if listing some failed for another reason, if so the cause says to run it again
		if _, n := unlisted(r); n > 0 {
			msg += fmt.Sprintf(" Listing what %s failed, so run verify again.", text.Plural(n, "namespace holds", "namespaces hold"))
		}
		return msg + unreadSuffix(r) + partlyCause(r)
	}
	// checking if some couldnt be read, if so the cause doesnt say to apply as if nothing collides
	if r.UnreadOnTarget > 0 {
		return msg + " " + unreadNote(r) + partlyCause(r)
	}
	// checking if a namespace was only partly read, if so the cause doesnt say to apply as if nothing collides
	if p := partlyCause(r); p != "" {
		return msg + p
	}
	return msg + " Apply it as RESTORE.md says, then run verify again."
}

// unreadSuffix takes the report and gives unreadNote with a space before it, for the end of a cause, empty when every resource was read
func unreadSuffix(r verify.Report) string {
	// checking if every one was read, if so theres nothing to add
	if r.UnreadOnTarget == 0 {
		return ""
	}
	// invoking unreadNote for the sentence, its defined below
	return " " + unreadNote(r)
}

// writers takes the count of resources each field manager wrote and renders it like "kubectl-edit (4), helm (2)", the busiest first
func writers(m map[string]int) string {
	names := make([]string, 0, len(m))
	// collecting the manager names
	for k := range m {
		names = append(names, k)
	}
	// sorting by count, most first, and by name when counts tie, so the output is stable
	sort.Slice(names, func(i, j int) bool {
		// checking if the counts differ, if so the bigger count goes first
		if m[names[i]] != m[names[j]] {
			return m[names[i]] > m[names[j]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, 0, len(names))
	// putting each manager next to its count
	for _, n := range names {
		parts = append(parts, fmt.Sprintf("%s (%d)", n, m[n]))
	}
	// checking if no manager was recorded, if so the text says so instead of being empty
	if len(parts) == 0 {
		return "unknown field managers"
	}
	return strings.Join(parts, ", ")
}

// printVerify takes a run and prints it for the terminal, the result line first, then the skips, the missing CRDs, the differences by cause and the likely cause
// root and contextName go into the kubectl commands that create the missing CRDs
func printVerify(w io.Writer, d verifyDocument, root, contextName string) {
	r := d.Report
	result := "PASSED"
	// checking if the run failed, if so the result line says so
	if !d.Passed {
		result = "FAILED"
	}
	// invoking text.Plural for the resource count, its defined in internal/text/text.go
	// invoking CleanPercent and RequiredPercent for the figures, theyre defined in pkg/verify/verify.go
	fmt.Fprintf(w, "\n%s: %d of %s would not change (%.1f%%; %d%% required)", result, r.Clean, text.Plural(r.Total, "resource", "resources"),
		r.CleanPercent(), r.RequiredPercent())
	// invoking Unexplained and checking if any difference has no known explanation, if so the result line counts them, its defined in pkg/verify/verify.go
	if u := r.Unexplained(); u > 0 {
		fmt.Fprintf(w, "; %s", text.Plural(u, "difference unexplained", "differences unexplained"))
	}
	// checking if some resources couldnt be checked, if so the result line counts them too
	if n := len(r.NotChecked); n > 0 {
		fmt.Fprintf(w, "; %d not checked (no permission)", n)
	}
	fmt.Fprintln(w)
	// printing each kind of skip, sorted so the output is stable
	for _, k := range slices.Sorted(maps.Keys(r.Skipped)) {
		fmt.Fprintf(w, "Skipped %d: %s\n", r.Skipped[k], k)
	}
	// invoking printCollisions to say what this cluster already has of an export not applied to it yet, its defined below
	printCollisions(w, r)
	// invoking targetLines to say which CRDs this cluster serves at other versions and which of its namespaces the export doesnt have, its defined below
	for _, line := range targetLines(r) {
		fmt.Fprintln(w, line)
	}
	// checking if some resources need a step outside the cluster, if so each is listed with it, theyre clean so they dont count against the run
	if n := len(r.OutsideCluster); n > 0 {
		fmt.Fprintf(w, "Needs a step outside the cluster (%d, counted as would not change):\n", n)
		// printing each with the step it needs
		for _, d := range r.OutsideCluster {
			fmt.Fprintf(w, "  %s\n      %s\n", d.Ref, d.Explanation)
		}
	}
	// checking if some resources name what this platform lacks but the live object already carries it unchanged, if so each is listed, applying changes nothing so they dont count against the run
	if n := len(r.AlreadyThere); n > 0 {
		fmt.Fprintf(w, "Already on the cluster, unchanged (%d, counted as would not change):\n", n)
		// printing each with what it names
		for _, d := range r.AlreadyThere {
			fmt.Fprintf(w, "  %s\n      %s\n", d.Ref, strings.Join(d.Paths, "\n      "))
		}
	}
	// checking if the export has CRDs the cluster lacks, if so we print the commands that create them from the export's crds directory
	if n := len(r.MissingCRDs); n > 0 {
		crds := filepath.Join(root, "crds")
		// invoking text.Choose to pick is or are, its defined in internal/text/text.go
		fmt.Fprintf(w, "%s in the export %s not in this cluster: %s.\n"+
			"Their custom resources show below as types the cluster does not serve. Create them first:\n"+
			"    kubectl --context %s apply --server-side -k %s\n"+
			"    kubectl --context %s wait --for condition=established --timeout=60s -k %s\n",
			text.Plural(n, "CustomResourceDefinition", "CustomResourceDefinitions"), text.Choose(n == 1, "is", "are"),
			strings.Join(r.MissingCRDs, ", "), contextName, crds, contextName, crds)
	}
	// checking if no resource differs and every one was checked, if so the result ends here
	if len(r.Diffs)+len(r.NotChecked) == 0 {
		return
	}
	// checking if some resources couldnt be checked, if so the heading counts them next to the differences
	if len(r.NotChecked) > 0 {
		fmt.Fprintf(w, "\nWould change (%d), and not checked (%d):\n", len(r.Diffs), len(r.NotChecked))
	} else {
		fmt.Fprintf(w, "\nWould change (%d):\n", len(r.Diffs))
	}
	// invoking byCause to group the differences and the unchecked resources by cause, its defined below
	groups := byCause(r)
	// printing the groups in the order causes lists them
	for _, c := range causes {
		group := groups[c.kind]
		// checking if this cause has no resources, if so it gets no heading
		if len(group) == 0 {
			continue
		}
		fmt.Fprintf(w, "  %s (%d):\n", c.title, len(group))
		// checking if these are the unchecked resources, if so they print by namespace and what was refused, each resource is in the report
		if c.kind == verify.KindNotChecked {
			// invoking notCheckedLines for those lines, its defined below
			for _, line := range notCheckedLines(group) {
				fmt.Fprintf(w, "    %s\n", line)
			}
			continue
		}
		// checking if these are resources missing from the cluster, if so their names fit on one line, the names are all there is to say
		if c.kind == verify.KindNotInCluster {
			var refs []string
			// collecting their names
			for _, diff := range group {
				refs = append(refs, diff.Ref)
			}
			// invoking truncate to keep the line from running too long, its defined in summary.go
			fmt.Fprintf(w, "    %s\n", truncate(strings.Join(refs, ", "), 400))
			continue
		}
		// printing every other difference in full
		for _, diff := range group {
			// invoking printVerifyDiff to print one, its defined below
			printVerifyDiff(w, diff)
		}
	}
	// checking if a likely cause was found, if so it goes last
	if d.LikelyCause != "" {
		fmt.Fprintf(w, "\nLikely cause: %s\n", d.LikelyCause)
	}
}

// collisionTitles are the headings of the groups of Collision, as the result and the report list them
var collisionTitles = map[verify.CollisionGroup]string{
	verify.CollisionNamespace:    "Namespaces",
	verify.CollisionCRD:          "CustomResourceDefinitions",
	verify.CollisionWebhook:      "Webhooks",
	verify.CollisionStorageClass: "StorageClasses",
	verify.CollisionObject:       "Other objects",
}

// collisionLines takes the collisions and gives back one line per group, with the group's heading, its count and its names
func collisionLines(cs []verify.Collision) []string {
	var lines []string
	// going through the groups in report order
	for _, g := range verify.CollisionGroups {
		var names []string
		// collecting the names in this group, a webhook keeps its kind since there are two, other objects keep their whole ref
		for _, c := range cs {
			// checking which group its in and how its named
			switch {
			case c.Group != g:
				continue
			case g == verify.CollisionObject:
				names = append(names, c.Ref)
			case g == verify.CollisionWebhook:
				names = append(names, strings.TrimPrefix(c.Ref, "admissionregistration.k8s.io/"))
			default:
				names = append(names, c.Name)
			}
			// checking if the cluster refused the dry-run, if so applying would fail on it rather than change it
			if c.Refused {
				names[len(names)-1] += " (dry-run refused)"
			}
			// checking if its a namespace whose contents couldnt be listed, if so the name says why its here
			if c.Unlisted {
				names[len(names)-1] += " (couldn't list its contents)"
			}
			// checking if listing its contents failed for another reason, if so the name says that instead
			if c.ListFailed {
				names[len(names)-1] += " (listing its contents failed)"
			}
		}
		// checking if the group has any, if so it gets a line
		if len(names) > 0 {
			// invoking truncate to keep the line from running too long, its defined in summary.go
			lines = append(lines, fmt.Sprintf("%s (%d): %s", collisionTitles[g], len(names), truncate(strings.Join(names, ", "), 400)))
		}
	}
	return lines
}

// printCollisions takes the report and says what a cluster other than the export's already has of it before its applied, or that it has none of it
func printCollisions(w io.Writer, r verify.Report) {
	// invoking unreadNote for what couldnt be read, its defined below
	unread := unreadNote(r)
	// checking if the cluster has none of the export, or none that could be read, if so theres nothing to list
	switch {
	case r.NoneInCluster:
		fmt.Fprintf(w, "None of the export's %s in this cluster yet, so applying it overwrites nothing.\n", text.Plural(r.Total, "resource is", "resources are"))
		return
	case len(r.Collisions) == 0 && unread != "":
		fmt.Fprintf(w, "None of the export's resources that verify could read are in this cluster yet. %s\n", unread)
		// invoking listNote and checking if a namespace was read only in part, if so its said too
		if note := listNote(r); note != "" {
			fmt.Fprintln(w, note)
		}
		return
	case len(r.Collisions) == 0:
		// invoking listNote and checking if a namespace was read only in part, if so its said
		if note := listNote(r); note != "" {
			fmt.Fprintln(w, note)
		}
		return
	}
	fmt.Fprintf(w, "Already in this cluster, before the export is applied (%d):\n", len(r.Collisions))
	// invoking collisionLines for a line per group, its defined above
	for _, line := range collisionLines(r.Collisions) {
		fmt.Fprintf(w, "  %s\n", line)
	}
	fmt.Fprintln(w, collisionAdvice)
	// invoking listNote and checking if some namespaces couldnt be listed or were read in part, if so its said
	if note := listNote(r); note != "" {
		fmt.Fprintln(w, note)
	}
	// checking if some couldnt be read, if so its said they may collide too
	if unread != "" {
		fmt.Fprintln(w, unread)
	}
}

// crdVersionAdvice is what a CRD at another version means for the restore, for the result and the report
const crdVersionAdvice = "RESTORE.md creates a CRD only when the cluster doesn't have it, so this cluster's stays and the export's resources of a version it doesn't serve are refused. " +
	"Update the CRD on purpose first, or leave those resources out."

// targetLines takes the report and gives back the lines about a cluster other than the export's, its CRDs serving other versions and its namespaces the export doesnt have, none when it has neither
func targetLines(r verify.Report) []string {
	var lines []string
	// checking if some CRDs serve other versions, if so each is named with both sets of versions
	if n := len(r.CRDVersions); n > 0 {
		lines = append(lines, fmt.Sprintf("CRDs here at other versions than the export's (%d):", n))
		for _, c := range r.CRDVersions {
			lines = append(lines, fmt.Sprintf("  %s serves %s here, the export %s", c.Name, versionList(c.Cluster), versionList(c.Export)))
		}
		lines = append(lines, crdVersionAdvice)
	}
	// checking if the cluster has namespaces the export doesnt, if so theyre named, applying leaves them be
	if n := len(r.Unrelated); n > 0 {
		lines = append(lines, fmt.Sprintf("Here and not in the export, so applying it leaves them as they are (%s): %s", text.Plural(n, "namespace", "namespaces"), truncate(strings.Join(r.Unrelated, ", "), 400)))
	}
	return lines
}

// versionList takes version names and joins them for a line, or says none
func versionList(vs []string) string {
	// checking if there are none, a CRD serving nothing
	if len(vs) == 0 {
		return "none"
	}
	return strings.Join(vs, ", ")
}

// collisionAdvice is what to do about the objects already in a cluster, for the result and the report
const collisionAdvice = "Applying the export changes each one that differs (each is under \"Would change\" too) and adds its objects to the namespaces beside theirs. " +
	"Decide first to stop, apply alongside, or overwrite on purpose."

// unlisted takes the report and counts the namespaces whose contents the credentials may not list, and those whose list failed for another reason
func unlisted(r verify.Report) (forbidden, failed int) {
	// counting the collisions marked either way
	for _, c := range r.Collisions {
		// checking how its list went
		switch {
		case c.Unlisted:
			forbidden++
		case c.ListFailed:
			failed++
		}
	}
	return forbidden, failed
}

// partlyCause takes the report and says, for the likely cause, which namespaces were only partly read and to check them before applying, empty when none was
func partlyCause(r verify.Report) string {
	n := len(r.PartlyListed)
	// checking if every namespace was read in full
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" %s only partly read. Check %s before applying.", text.Plural(n, "namespace was", "namespaces were"), text.Choose(n == 1, "it", "them"))
}

// listNote takes the report and says which namespaces verify couldnt list, and which it read only in part, empty when it read them all
func listNote(r verify.Report) string {
	var parts []string
	// checking if some namespaces couldnt be listed, if so the note says why theyre shown and what permission reading them needs
	if n, _ := unlisted(r); n > 0 {
		parts = append(parts, fmt.Sprintf("The contents of %s couldn't be listed, so %s shown in case %s someone else's objects. "+
			"Reading them needs the list permission on configmaps and on the export's types in %s.",
			text.Plural(n, "namespace", "namespaces"), text.Choose(n == 1, "it's", "they're"), text.Choose(n == 1, "it holds", "they hold"), text.Choose(n == 1, "that namespace", "those namespaces")))
	}
	// checking if listing some failed for another reason, if so the note says so without blaming permissions
	if _, n := unlisted(r); n > 0 {
		parts = append(parts, fmt.Sprintf("Listing the contents of %s failed, so %s shown in case %s someone else's objects. Run verify again to read %s.",
			text.Plural(n, "namespace", "namespaces"), text.Choose(n == 1, "it's", "they're"), text.Choose(n == 1, "it holds", "they hold"), text.Choose(n == 1, "it", "them")))
	}
	// checking if some were read only in part, if so the note says how far
	if p := r.PartlyListed; len(p) > 0 {
		parts = append(parts, fmt.Sprintf("Only the first %d objects in %s were read, and none of them is someone else's, so %s listed.",
			verify.NamespaceReadCap, truncate(strings.Join(p, ", "), 200), text.Choose(len(p) == 1, "it isn't", "they aren't")))
	}
	return strings.Join(parts, " ")
}

// unreadNote takes the report and says how many of the export's resources couldnt be read on a cluster its not applied to yet, empty when every one was read
func unreadNote(r verify.Report) string {
	// checking if every one was read, if so theres nothing to say
	if r.UnreadOnTarget == 0 {
		return ""
	}
	return fmt.Sprintf("%s couldn't be read (see \"Would change\"), so verify can't tell whether applying would overwrite %s.",
		text.Plural(r.UnreadOnTarget, "resource", "resources"), text.Choose(r.UnreadOnTarget == 1, "it", "them"))
}

// printVerifyDiff takes one difference and prints who wrote it since the export, its explanation, and its fields, up to fieldsShown, or what went wrong
func printVerifyDiff(w io.Writer, diff verify.Diff) {
	// invoking changedBy to add who wrote it after the export, its defined below
	fmt.Fprintf(w, "    %s%s\n", diff.Ref, changedBy(diff))
	// checking if the difference has a known explanation, if so it gets printed
	if diff.Explanation != "" {
		fmt.Fprintf(w, "        explained: %s\n", diff.Explanation)
	}
	// checking if there are no field values, if so the paths say what differs or what went wrong
	if len(diff.Fields) == 0 {
		// printing each path on its own line
		for _, p := range diff.Paths {
			fmt.Fprintf(w, "        %s\n", p)
		}
		return
	}
	// printing each field with both values and who set it in the cluster
	for i, f := range diff.Fields {
		// checking if fieldsShown are already printed, if so the rest are only counted, the report has them all
		if i == fieldsShown {
			fmt.Fprintf(w, "        ... %d more (in the report)\n", len(diff.Fields)-fieldsShown)
			break
		}
		// invoking value to render each side, its defined in diff.go, and setBy for the managers, its defined below
		fmt.Fprintf(w, "        %s: cluster %s, export %s%s\n", f.Path, value(f.Cluster), value(f.Export), setBy(f.SetBy, "  (set by ", ")"))
	}
}

// notCheckedLines takes the resources that couldnt be checked and groups them by namespace and by what was refused, one line each like "prod1: 2 resources (may not get)"
func notCheckedLines(group []verify.Diff) []string {
	// key is one namespace and refusal pair, the unit a line counts
	type key struct{ ns, refused string }
	counts := map[key]int{}
	var order []key
	// counting the resources for each pair, remembering the order pairs first show up in
	for _, d := range group {
		ns := "(cluster-scoped)"
		// checking if the ref has a space, the part after it starts with the namespace when theres one
		if _, rest, ok := strings.Cut(d.Ref, " "); ok {
			// checking if that part has a slash, if so whats before it is the namespace, otherwise the resource is cluster-scoped
			if n, _, ok := strings.Cut(rest, "/"); ok {
				ns = n
			}
		}
		refused := "may not get"
		// checking if it was patch that was refused, otherwise it was get
		if d.Refused == verify.RefusedPatch {
			refused = "may not patch, for the dry-run"
		}
		k := key{ns, refused}
		// checking if this pair is new, if so it takes its place in the order
		if counts[k] == 0 {
			order = append(order, k)
		}
		counts[k]++
	}
	// sorting by namespace, stable so get and patch keep the order they first showed up in
	sort.SliceStable(order, func(i, j int) bool { return order[i].ns < order[j].ns })
	out := make([]string, 0, len(order))
	// writing one line per pair
	for _, k := range order {
		out = append(out, fmt.Sprintf("%s: %s (%s)", k.ns, text.Plural(counts[k], "resource", "resources"), k.refused))
	}
	return out
}

// byCause takes a report and groups its differences, then the resources not checked, by their cause, so the printers can go through causes in order
// the appends start from a nil slice so the report's own Diffs backing array is never written into
func byCause(r verify.Report) map[verify.Kind][]verify.Diff {
	out := map[verify.Kind][]verify.Diff{}
	// putting each resource in the group for its kind
	for _, d := range append(append([]verify.Diff(nil), r.Diffs...), r.NotChecked...) {
		out[d.Kind] = append(out[d.Kind], d)
	}
	return out
}

// fieldsShown caps the fields printed per difference, the report has them all
const fieldsShown = 5

// setBy takes a field's owners and renders them like "kubectl via scale, helm", wrapped in before and after, or "" when theres none
// the wrapping lets the terminal add "  (set by ...)" while the markdown table cell gets the names alone
func setBy(owners []verify.Owner, before, after string) string {
	// checking if the field has no owners, if so its "", without the wrapping
	if len(owners) == 0 {
		return ""
	}
	parts := make([]string, 0, len(owners))
	// naming each owner by its field manager
	for _, o := range owners {
		p := o.Manager
		// checking if it wrote through a subresource like scale, if so thats named too
		if o.Subresource != "" {
			p += " via " + o.Subresource
		}
		parts = append(parts, p)
	}
	return before + strings.Join(parts, ", ") + after
}

// changedBy takes a difference and renders who wrote it after the export, like "  (written after the export by kubectl-edit at 2026-11-20 10:02Z)", or "" when nobody did
func changedBy(d verify.Diff) string {
	// checking if nobody wrote it after the export, if so its ""
	if len(d.ChangedAfterExport) == 0 {
		return ""
	}
	parts := make([]string, 0, len(d.ChangedAfterExport))
	// naming each writer with when it wrote
	for _, wr := range d.ChangedAfterExport {
		parts = append(parts, wr.Manager+" at "+wr.Time.Format("2006-01-02 15:04Z"))
	}
	return "  (written after the export by " + strings.Join(parts, ", ") + ")"
}

// unsafeName matches the runs of characters that dont belong in a file name
var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// fileName takes a cluster name and makes it usable in a file name, so an EKS ARN or a context with slashes still makes one name
func fileName(cluster string) string {
	// replacing every unsafe run with a dash and trimming the ends, checking if anything is left, if not the name falls back to "cluster"
	if s := strings.Trim(unsafeName.ReplaceAllString(cluster, "-"), "-"); s != "" {
		return s
	}
	return "cluster"
}

// writeVerifyReport takes a run and writes it as <dir>/<time>-<cluster>-report.md and .json, and gives back the markdown file's path
// reports show live field values, redacted as the export would be but read from the cluster, so theyre private to their owner
// with ignore, when dir is the export's own verify/, a .gitignore keeps them out of the export's git repository
func writeVerifyReport(dir string, d verifyDocument, at time.Time, ignore bool) (string, error) {
	// creating the directory readable by its owner only, since the reports hold live values
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// checking if the reports go inside the export, if so git is told to ignore them
	if ignore {
		gi := filepath.Join(dir, ".gitignore")
		// checking if theres no .gitignore yet, if so one is written, an existing one is left as the owner made it
		if _, err := os.Stat(gi); errors.Is(err, fs.ErrNotExist) {
			// writing a .gitignore that ignores everything in the directory, itself included
			if err := os.WriteFile(gi, []byte("# setdrift verify's reports: they show live cluster values, kept out of Git\n*\n"), 0o600); err != nil {
				return "", err
			}
		}
	}
	// invoking fileName to fit the cluster's name into the file name, its defined above
	base := filepath.Join(dir, at.UTC().Format("2006-01-02T150405Z")+"-"+fileName(d.Cluster)+"-report")
	// writing the json report, indented so its readable too
	js, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(base+".json", append(js, '\n'), 0o600); err != nil {
		return "", err
	}
	// invoking verifyMarkdown to render the markdown report, its defined below
	if err := os.WriteFile(base+".md", verifyMarkdown(d), 0o600); err != nil {
		return "", err
	}
	return base + ".md", nil
}

// verifyMarkdown takes a run and renders it as the markdown report, a summary table first, then every difference by cause with all its fields
func verifyMarkdown(d verifyDocument) []byte {
	var b bytes.Buffer
	// invoking summaryRows and policyRows for the summary table, sectionsOutside for the resources counted as would not change, and causeSections for the differences, theyre defined below
	summaryRows(&b, d)
	policyRows(&b, d)
	// checking if a likely cause was found, if so it goes right under the table
	if d.LikelyCause != "" {
		fmt.Fprintf(&b, "\n**Likely cause:** %s\n", d.LikelyCause)
	}
	sectionsOutside(&b, d.Report)
	causeSections(&b, d.Report)
	return b.Bytes()
}

// summaryRows writes the report's title and the summary table's rows, the result, the figures and what was checked
func summaryRows(b *bytes.Buffer, d verifyDocument) {
	r := d.Report
	result := "Passed"
	// checking if the run failed, if so the result names the reason
	if !d.Passed {
		result = "Failed: " + d.FailReason
	}
	// writing the title and the start of the summary table
	fmt.Fprintf(b, "# SetDrift verify: %s\n\n", d.Cluster)
	fmt.Fprintf(b, "| | |\n|---|---|\n")
	fmt.Fprintf(b, "| Result | **%s** |\n", result)
	// invoking CleanPercent, RequiredPercent and Unexplained for the figures, theyre defined in pkg/verify/verify.go
	fmt.Fprintf(b, "| Would not change | %d of %d (%.1f%%; %d%% required) |\n", r.Clean, r.Total, r.CleanPercent(), r.RequiredPercent())
	fmt.Fprintf(b, "| Unexplained differences | %d |\n", r.Unexplained())
	// checking if some resources couldnt be checked, if so the table counts them and names the credentials when known
	if len(r.NotChecked) > 0 {
		// invoking text.Choose to add the identity only when its known, its defined in internal/text/text.go
		fmt.Fprintf(b, "| Not checked (no permission) | %d%s |\n", len(r.NotChecked), text.Choose(d.Identity != "", ", as "+d.Identity, ""))
	}
	// checking if the run was limited to some namespaces, if so the table lists them
	if len(r.Namespaces) > 0 {
		fmt.Fprintf(b, "| Namespaces | %s (-n) |\n", strings.Join(r.Namespaces, ", "))
	}
	fmt.Fprintf(b, "| Verified | %s, against context `%s` |\n", d.VerifiedAt, d.Context)
	fmt.Fprintf(b, "| Checked | `%s`: %s |\n", d.Directory, d.Set)
	// checking if the export recorded its source, if so the table names it
	if d.ExportCluster != "" {
		fmt.Fprintf(b, "| Export | from %s, taken %s |\n", d.ExportCluster, d.ExportedAt)
	}
	// checking if its known whether this is the export's cluster, if so the table says yes or no
	if d.SameCluster != nil {
		fmt.Fprintf(b, "| Same cluster as the export | %s |\n", text.Choose(*d.SameCluster, "yes", "no"))
	}
	// adding a row for each kind of skip, sorted so the report is stable
	for _, k := range slices.Sorted(maps.Keys(r.Skipped)) {
		fmt.Fprintf(b, "| Skipped | %d: %s |\n", r.Skipped[k], k)
	}
	// checking if the export has CRDs the cluster lacks, if so the table lists them
	if len(r.MissingCRDs) > 0 {
		fmt.Fprintf(b, "| CRDs missing from the cluster | %s |\n", strings.Join(r.MissingCRDs, ", "))
	}
	// checking if some resources need a step outside the cluster, if so the table counts them, their section is below
	if n := len(r.OutsideCluster); n > 0 {
		fmt.Fprintf(b, "| Needs a step outside the cluster | %d (counted as would not change) |\n", n)
	}
	// checking if some resources name what this platform lacks but the live object already carries it, if so the table counts them, their section is below
	if n := len(r.AlreadyThere); n > 0 {
		fmt.Fprintf(b, "| Already on the cluster, unchanged | %d (counted as would not change) |\n", n)
	}
	// checking if the cluster has none of the export, or some of it before the apply, if so the table says so, the list is in its section below
	switch {
	case r.NoneInCluster:
		fmt.Fprintf(b, "| Already in this cluster | none of the export, so applying it overwrites nothing |\n")
	case len(r.Collisions) > 0:
		fmt.Fprintf(b, "| Already in this cluster | %d, before the export is applied |\n", len(r.Collisions))
	}
	// checking if some couldnt be read on such a cluster, if so the table counts them
	if n := r.UnreadOnTarget; n > 0 {
		fmt.Fprintf(b, "| Couldn't be read on this cluster | %d, so whether they collide is unknown |\n", n)
	}
}

// policyRows adds a row to the summary table for each network policy check that had something to say
func policyRows(b *bytes.Buffer, d verifyDocument) {
	for _, c := range append([]*networkPolicyCheck{d.NetworkPolicy}, d.PolicyKinds...) {
		// checking if the NetworkPolicy check is nil, if so it gets no row
		if c == nil {
			continue
		}
		label, in := "Network policies", []string{}
		// checking if its another policy kind, if so the label names it
		if c.Kind != "" {
			in = append(in, c.Kind)
		}
		// checking how the check came out, the label says it
		switch {
		case c.Failed:
			label = "Network policies not enforced"
		case c.Warning:
			in = append(in, "warning")
		}
		// checking if theres a kind or a warning to add, if so it goes in brackets after the label
		if len(in) > 0 {
			label += " (" + strings.Join(in, ", ") + ")"
		}
		// checking if it failed or warns, if so the label is bold
		if c.Failed || c.Warning {
			label = "**" + label + "**"
		}
		fmt.Fprintf(b, "| %s | %s |\n", label, c.Message)
	}
}

// sectionsOutside writes the sections for resources counted as would not change, those needing a step outside the cluster and those the live object already carries
func sectionsOutside(b *bytes.Buffer, r verify.Report) {
	// checking if the cluster already has some of an export not applied to it yet, if so that section comes first, its decided before applying
	if n := len(r.Collisions); n > 0 {
		fmt.Fprintf(b, "\n## Already in this cluster (%d)\n\nThe export isn't applied to this cluster yet, and it already has these. %s\n\n", n, collisionAdvice)
		// invoking collisionLines for a line per group, its defined above
		for _, line := range collisionLines(r.Collisions) {
			fmt.Fprintf(b, "- %s\n", line)
		}
	}
	// invoking listNote and checking if some namespaces couldnt be listed or were read in part, if so the report says so
	if note := listNote(r); note != "" {
		fmt.Fprintf(b, "\n%s\n", note)
	}
	// invoking unreadNote and checking if some couldnt be read on such a cluster, if so the report says so too
	if note := unreadNote(r); note != "" {
		fmt.Fprintf(b, "\n%s\n", note)
	}
	// invoking targetLines and checking if this cluster has CRDs at other versions or namespaces the export doesnt have, if so the report says so too, its defined below
	if lines := targetLines(r); len(lines) > 0 {
		fmt.Fprintf(b, "\n%s\n", strings.Join(lines, "\n\n"))
	}
	// checking if some resources need a step outside the cluster, if so they get a section first, its what's left to do
	if n := len(r.OutsideCluster); n > 0 {
		fmt.Fprintf(b, "\n## Needs a step outside the cluster (%d)\n", n)
		// writing each under its own heading, with the step it needs
		for _, d := range r.OutsideCluster {
			fmt.Fprintf(b, "\n### %s\n\n%s\n", d.Ref, d.Explanation)
		}
	}
	// checking if some resources name what this platform lacks but the live object already carries it unchanged, if so they get a section, applying changes nothing
	if n := len(r.AlreadyThere); n > 0 {
		fmt.Fprintf(b, "\n## Already on the cluster, unchanged (%d)\n\nThe live objects already carry these, unchanged, so applying the export leaves them as they are.\n", n)
		// writing each under its own heading, with what it names
		for _, d := range r.AlreadyThere {
			fmt.Fprintf(b, "\n### %s\n\n- %s\n", d.Ref, strings.Join(d.Paths, "\n- "))
		}
	}
}

// causeSections writes a section per cause of difference, each resource under its own heading with its fields or paths
func causeSections(b *bytes.Buffer, r verify.Report) {
	// invoking byCause to group the differences and the unchecked resources by cause, its defined above
	groups := byCause(r)
	// writing a section per cause, in the order causes lists them
	for _, c := range causes {
		group := groups[c.kind]
		// checking if this cause has no resources, if so it gets no section
		if len(group) == 0 {
			continue
		}
		fmt.Fprintf(b, "\n## %s (%d)\n", c.title, len(group))
		// writing each resource under its own heading
		for _, diff := range group {
			fmt.Fprintf(b, "\n### %s\n\n", diff.Ref)
			// checking if the difference has a known explanation, if so it gets written
			if diff.Explanation != "" {
				fmt.Fprintf(b, "Explained: %s\n\n", diff.Explanation)
			}
			// listing who wrote the resource after the export, with the operation and the time
			for _, wr := range diff.ChangedAfterExport {
				fmt.Fprintf(b, "- Written after the export by `%s` (%s) at %s\n", wr.Manager, wr.Operation, wr.Time.Format(time.RFC3339))
			}
			// checking if that list was written, if so a blank line ends it before the table
			if len(diff.ChangedAfterExport) > 0 {
				b.WriteString("\n")
			}
			// checking if there are field values, if so they go in a table, all of them unlike the terminal
			if len(diff.Fields) > 0 {
				b.WriteString("| Field | Cluster | Export | Set in the cluster by |\n|---|---|---|---|\n")
				// writing one row per field
				for _, f := range diff.Fields {
					// invoking mdCell to keep each value inside its cell, its defined below, value is defined in diff.go and setBy above
					fmt.Fprintf(b, "| `%s` | %s | %s | %s |\n", f.Path, mdCell(value(f.Cluster)), mdCell(value(f.Export)), setBy(f.SetBy, "", ""))
				}
				continue
			}
			// listing the paths instead, they say what differs or what went wrong
			for _, p := range diff.Paths {
				fmt.Fprintf(b, "- %s\n", p)
			}
		}
	}
}

// mdCell takes a value and keeps it inside one markdown table cell, escaping pipes, swapping backticks for quotes and newlines for spaces, then wrapping it as code
func mdCell(s string) string {
	return "`" + strings.NewReplacer("|", `\|`, "`", "'", "\n", " ").Replace(s) + "`"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
