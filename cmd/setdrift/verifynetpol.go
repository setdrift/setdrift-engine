// checks for verify that this cluster enforces the network policies the source enforced
// a NetworkPolicy applies on any cluster, but only takes effect where an engine enforces it
// when the source enforced the export's policies and this cluster doesnt, or verify cant tell, verify fails loudly
// the user can accept that on purpose, with accept-unenforced in a translation's decisions or --accept-unenforced-network-policies

package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/netpolicy"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/translate"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// networkPolicyCheck holds what one policy check found, for the printed result and the report
type networkPolicyCheck struct {
	// Kind is the policy kind checked, as kind.group, empty for NetworkPolicy, whose check came first
	Kind string `json:"kind,omitempty"`
	// Policies counts the export's objects of the kind that were checked
	Policies int `json:"policies"`
	// Source is the engine that enforced them on the source, netpolicy.None when none did, empty when unknown
	Source string `json:"source,omitempty"`
	// Target is the engine enforcing them on this cluster, netpolicy.None when none does, empty when unknown
	Target string `json:"target,omitempty"`
	// TargetUnknown says why this cluster's enforcement couldnt be read
	TargetUnknown string `json:"targetUnknown,omitempty"`
	// SourceVersion is the version of the source's engine that decided the check, when a kind needs one and the export recorded it
	SourceVersion string `json:"sourceVersion,omitempty"`
	// TargetVersion is the version of this cluster's engine that decided the check, when a kind needs one and it was read
	TargetVersion string `json:"targetVersion,omitempty"`
	// Accepted says how unenforced policies were accepted, empty when they werent
	Accepted string `json:"accepted,omitempty"`
	// Failed makes the run fail
	Failed bool `json:"failed"`
	// Warning has the result said loudly without failing the run
	Warning bool `json:"warning,omitempty"`
	// Message is the sentence printed and written to the report
	Message string `json:"message"`
	// unknownKind marks a kind SetDrift doesnt know an engine for, which is only warned about
	unknownKind bool
}

// the system workloads and settings the check reads, to tell if this cluster enforces policies
var (
	daemonSetsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}
	configMapsGVR = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
)

// engineVersions holds each engine's version and the image it was read from, keyed by engine, as netpolicy.Versions gives them, and the settings the policy table reads, as netpolicy.Settings gives them
type engineVersions struct {
	// versions are each engine's version, empty for one that couldnt be read
	versions map[string]string
	// images are where each version was read from, an image or the GKE version, for a message about one that couldnt be read
	images map[string]string
	// settings are each engine's settings, keyed by engine and then key, an engine missing when its ConfigMap couldnt be read
	settings map[string]map[string]string
	// settingsWhy says why an engine's settings ConfigMap couldnt be read, keyed by engine
	settingsWhy map[string]string
}

// facts gives back the versions and settings for capability's EnforcedAt
func (ev engineVersions) facts() capability.EngineFacts {
	return capability.EngineFacts{Versions: ev.versions, Settings: ev.settings}
}

// engineSettings takes the dynamic client and the DaemonSets read, and reads the settings of each engine they show that has some, from its settings ConfigMap, like Cilium's cilium-config, and for OVN-Kubernetes ovnkube-node's flags too
// a ConfigMap that cant be read leaves its engine out, with why, so a kind that needs the setting reads as unknown
func engineSettings(ctx context.Context, dyn dynamic.Interface, objs []*unstructured.Unstructured) (settings map[string]map[string]string, why map[string]string) {
	why = map[string]string{}
	read := slices.Clone(objs)
	// going over the engines the DaemonSets show, invoking netpolicy.Detect and netpolicy.Engines for them, theyre defined in pkg/netpolicy/netpolicy.go
	for _, e := range netpolicy.Engines(netpolicy.Detect(objs)) {
		// invoking netpolicy.SettingsConfigMapFor for the ConfigMap to read, its defined in pkg/netpolicy/netpolicy.go
		ns, name := netpolicy.SettingsConfigMapFor(e, objs)
		// checking if SetDrift reads no ConfigMap for it, if so its skipped
		if name == "" {
			continue
		}
		cm, err := dyn.Resource(configMapsGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		// checking if it was read, refused, missing or failed
		switch {
		case err == nil:
			read = append(read, cm)
		case apierrors.IsForbidden(err):
			why[e] = fmt.Sprintf("these credentials can't read the ConfigMap %s/%s (verify needs get on it to see %s's settings)", ns, name, e)
		case apierrors.IsNotFound(err):
			why[e] = fmt.Sprintf("the ConfigMap %s/%s isn't there", ns, name)
		default:
			why[e] = fmt.Sprintf("reading the ConfigMap %s/%s failed: %s", ns, name, redact.ErrorText(err))
		}
	}
	// invoking netpolicy.Settings for the keys the table reads, its defined in pkg/netpolicy/netpolicy.go
	return netpolicy.Settings(read), why
}

// targetNetworkPolicy takes the dynamic client and the API server's gitVersion and reads this cluster's system DaemonSets and the VPC CNI's ConfigMap, to name the engine enforcing policies and its version
// it gives back netpolicy.Unknown and why when it cant read them, like a CI identity limited to its own namespaces
// idle names the engines installed but running on no nodes yet, like GKE's calico-node before its nodes are recreated
func targetNetworkPolicy(ctx context.Context, dyn dynamic.Interface, serverVersion string) (engine, unknownWhy, idle string, ev engineVersions) {
	var objs []*unstructured.Unstructured
	var refused []string
	// listing the DaemonSets in each namespace an engine runs in
	for _, ns := range netpolicy.Namespaces() {
		l, err := dyn.Resource(daemonSetsGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
		// checking if the list was refused or failed, if so the engine is unknown and why is said
		// a namespace that doesnt exist is skipped, and so is one read only for OVN-Kubernetes that was refused, unless no engine is found elsewhere
		switch {
		case apierrors.IsForbidden(err) && netpolicy.Optional(ns):
			refused = append(refused, ns)
			continue
		case apierrors.IsForbidden(err):
			return netpolicy.Unknown, fmt.Sprintf("these credentials can't list DaemonSets in %s (verify needs list on daemonsets.apps there to see the network policy engine)", ns), "", ev
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return netpolicy.Unknown, fmt.Sprintf("listing DaemonSets in %s failed: %s", ns, redact.ErrorText(err)), "", ev
		}
		for i := range l.Items {
			objs = append(objs, &l.Items[i])
		}
	}
	// invoking netpolicy.Versions for each engine's version, from its image or the server's, its defined in pkg/netpolicy/netpolicy.go
	ev.versions, ev.images = netpolicy.Versions(objs, serverVersion)
	// invoking engineSettings for the settings the policy table reads, its defined above
	ev.settings, ev.settingsWhy = engineSettings(ctx, dyn, objs)
	// reading the VPC CNI's ConfigMap, where EKS turns its network policy agent on
	cm, err := dyn.Resource(configMapsGVR).Namespace("kube-system").Get(ctx, netpolicy.VPCCNIConfigMap, metav1.GetOptions{})
	// checking if it was read, refused, missing or failed
	switch {
	case err == nil:
		objs = append(objs, cm)
	case apierrors.IsForbidden(err):
		// checking if a DaemonSet already shows an engine, if so the ConfigMap doesnt matter
		if e := netpolicy.Detect(objs); netpolicy.Enforced(e) {
			return e, "", "", ev
		}
		return netpolicy.Unknown, fmt.Sprintf("these credentials can't read the ConfigMap kube-system/%s (verify needs get on it to see EKS's network policy setting)", netpolicy.VPCCNIConfigMap), "", ev
	case !apierrors.IsNotFound(err):
		return netpolicy.Unknown, fmt.Sprintf("reading the ConfigMap kube-system/%s failed: %s", netpolicy.VPCCNIConfigMap, redact.ErrorText(err)), "", ev
	}
	e := netpolicy.Detect(objs)
	// checking if no engine was found and an OVN-Kubernetes namespace was refused, if so OVN-Kubernetes could be the one, so its unknown
	if !netpolicy.Enforced(e) && len(refused) > 0 {
		return netpolicy.Unknown, fmt.Sprintf("these credentials can't list DaemonSets in %s (verify needs list on daemonsets.apps there to see OVN-Kubernetes)", strings.Join(refused, " or ")), "", ev
	}
	// invoking netpolicy.Idle for the engines installed but not running yet, its defined in pkg/netpolicy/netpolicy.go
	return e, "", strings.Join(netpolicy.Idle(objs), ", "), ev
}

// checkNetworkPolicies weighs the source's enforcement, this cluster's and how many policies the export has, and gives back nil when they work the same on any cluster
// accepted names how unenforced policies were accepted, empty when they werent
// distribution is this cluster's, for how to turn enforcement on
// idle names an engine installed here but running on no nodes yet
func checkNetworkPolicies(policies int, source, target, unknownWhy, idle, accepted, distribution string) *networkPolicyCheck {
	// checking if the export has no NetworkPolicies, or the source didnt enforce them, if so they work the same on any cluster
	if policies == 0 || source == netpolicy.None {
		return nil
	}
	c := &networkPolicyCheck{Policies: policies, Source: source, Target: target, TargetUnknown: unknownWhy}
	n := text.Plural(policies, "NetworkPolicy", "NetworkPolicies")
	how := "run a network policy engine, like Calico or Cilium"
	// invoking capability.Load for how this cluster's platform switches enforcement on, its defined in pkg/capability/capability.go
	// a map that doesnt load leaves the general advice above
	if m, err := capability.Load(); err == nil {
		how = m.HowToEnforce(distribution)
	}
	// checking if this cluster enforces them, if so the check passes
	// checking if the source's enforcement is unknown, if so its a warning
	switch {
	case netpolicy.Enforced(target):
		c.Message = fmt.Sprintf("%s enforced here by %s.", n, target)
		return c
	case source == netpolicy.Unknown:
		// an export from an earlier version, or of some namespaces, doesnt say, so its a warning, not a failure
		c.Warning = true
		c.Message = fmt.Sprintf("The export doesn't record whether the source enforced its %s (export again with this version to record it), and %s. If the source enforced them, they aren't enforced here: %s.", n, targetState(target, unknownWhy, idle), how)
		return c
	}
	// invoking targetState to say what was found here, its defined below
	c.Message = fmt.Sprintf("The source enforced its %s with %s, and %s, so here they apply but aren't enforced. To enforce them, %s.", n, source, targetState(target, unknownWhy, idle), how)
	// checking if the user accepted unenforced policies, if so its a warning instead of a failure
	if accepted != "" {
		c.Accepted, c.Warning = accepted, true
		c.Message += " Accepted unenforced (" + accepted + ")."
		return c
	}
	c.Failed = true
	c.Message += fmt.Sprintf(" To pass without enforcement, on purpose, choose %s for %s in the translation's %s, or pass --accept-unenforced-network-policies.", translate.AcceptUnenforced, translate.NetworkPolicyFeature, translate.DecisionsFile)
	return c
}

// targetState takes this cluster's engine, why its unknown and any idle engine, and says what verify found about this cluster's enforcement
func targetState(target, unknownWhy, idle string) string {
	// checking if the engine is unknown, or installed and idle, if so the sentence says so
	switch {
	case target == netpolicy.Unknown:
		return "verify can't tell if this cluster enforces them: " + unknownWhy
	case idle != "":
		return "this cluster doesn't enforce them yet: " + idle + " is installed but runs on no nodes"
	}
	return "this cluster doesn't enforce them"
}

// countNetworkPolicies takes the objects verify checks and the namespaces it was limited to, if any, and counts the NetworkPolicies among them
func countNetworkPolicies(objs []*unstructured.Unstructured, namespaces []string) int {
	n := 0
	for _, o := range objs {
		// checking if its a NetworkPolicy in a namespace verify checks, if so its counted
		if o.GroupVersionKind().Group == "networking.k8s.io" && o.GetKind() == "NetworkPolicy" &&
			(len(namespaces) == 0 || slices.Contains(namespaces, o.GetNamespace())) {
			n++
		}
	}
	return n
}

// the types the served check lists
var (
	csiDriversGVR     = schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "csidrivers"}
	ingressClassesGVR = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingressclasses"}
)

// served takes the dynamic client and reads the names of this cluster's CSI drivers and IngressClasses, for verify's check that what objects name is there
// a list that cant be read is left nil, which skips that part of the check rather than flag what it couldnt see
func served(ctx context.Context, dyn dynamic.Interface) *verify.Served {
	// names lists one type and gives back the set of its object names
	names := func(gvr schema.GroupVersionResource) map[string]bool {
		l, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
		// checking if the list failed, if so nil skips this part of the check
		if err != nil {
			return nil
		}
		out := map[string]bool{}
		for _, o := range l.Items {
			out[o.GetName()] = true
		}
		return out
	}
	return &verify.Served{CSIDrivers: names(csiDriversGVR), IngressClasses: names(ingressClassesGVR)}
}

// acceptSingular takes a flag name and reads --accept-unenforced-network-policy as --accept-unenforced-network-policies, so either spelling works and the help shows one
func acceptSingular(_ *pflag.FlagSet, name string) pflag.NormalizedName {
	// checking if its the singular spelling, if so its read as the plural
	if name == "accept-unenforced-network-policy" {
		name = "accept-unenforced-network-policies"
	}
	return pflag.NormalizedName(name)
}

// printNetworkPolicy takes a check and prints it, loudly when it fails or was accepted
func printNetworkPolicy(w io.Writer, c *networkPolicyCheck) {
	// checking if theres no check, if so no line is printed
	if c == nil {
		return
	}
	// checking if it failed or warns, if so the line starts in capitals
	switch {
	case c.Failed:
		fmt.Fprintf(w, "\nNETWORK POLICIES NOT ENFORCED: %s\n", c.Message)
	case c.Warning:
		fmt.Fprintf(w, "\nWARNING, network policies: %s\n", c.Message)
	default:
		fmt.Fprintf(w, "Network policies: %s\n", c.Message)
	}
}

// policyKindCount holds how many objects of one policy kind verify checks
type policyKindCount struct {
	// the kind's row of the policy table, naming its engines
	row *capability.PolicyKind
	// how many of its objects verify checks
	n int
}

// unknownKindCount holds how many objects of a kind that looks like a network policy the table doesnt know
type unknownKindCount struct {
	// the kind as kind.group
	key string
	// how many of its objects verify checks
	n int
}

// countPolicyKinds takes the policy table, the objects verify checks and its namespaces, and counts the objects of each policy kind besides NetworkPolicy, and of kinds that look like policies the table doesnt know, in the namespaces verify was limited to, if any
// both come back sorted by kind.group, so the result reads the same every run
func countPolicyKinds(m *capability.Map, objs []*unstructured.Unstructured, namespaces []string) ([]policyKindCount, []unknownKindCount) {
	known, unknown := map[string]*policyKindCount{}, map[string]int{}
	for _, o := range objs {
		// checking if verify was limited to some namespaces, if so a namespaced object outside them isnt counted
		if len(namespaces) > 0 && o.GetNamespace() != "" && !slices.Contains(namespaces, o.GetNamespace()) {
			continue
		}
		gvk := o.GroupVersionKind()
		row := m.PolicyKind(gvk.Group, gvk.Kind)
		// checking if its a kind that looks like a policy and the table doesnt know, if so its counted to warn about
		switch {
		case row == nil && m.UnknownPolicy(gvk.Group, gvk.Kind):
			unknown[gvk.Kind+"."+gvk.Group]++
		// checking if its NetworkPolicy, or not a policy, if so its skipped here, the NetworkPolicy check counts its own
		case row == nil || row.AnyEngine:
		default:
			// checking if its the first object of its kind, if so its count starts here
			if known[row.Key()] == nil {
				known[row.Key()] = &policyKindCount{row: row}
			}
			known[row.Key()].n++
		}
	}
	// sorting both by kind.group
	var ks []policyKindCount
	for _, k := range slices.Sorted(maps.Keys(known)) {
		ks = append(ks, *known[k])
	}
	var us []unknownKindCount
	for _, k := range slices.Sorted(maps.Keys(unknown)) {
		us = append(us, unknownKindCount{key: k, n: unknown[k]})
	}
	return ks, us
}

// kindVersions holds what a kind's check needs to weigh engine versions
type kindVersions struct {
	// source is the source's engine that decided whether the kind was enforced there, empty when it wasnt read
	source capability.Enforcement
	// target is this cluster's engines' versions and the images they were read from
	target engineVersions
	// strict makes a version verify cant read a failure, for --strict-network-policy-versions
	strict bool
}

// strictVersionsFlag is the flag that turns a version verify cant read into a failure, for CI
const strictVersionsFlag = "--strict-network-policy-versions"

// checkPolicyKind takes one policy kind with its count and what was found, and weighs it like checkNetworkPolicies does NetworkPolicies, only its own engines enforce it, some only in some versions
// the caller has already skipped a kind the source ran no engine for, or ran one at a version that didnt enforce it
//
//revive:disable-next-line:function-length the version unknown case sits beside the others so the order they win in reads in one place
func checkPolicyKind(row *capability.PolicyKind, n int, source, target, unknownWhy, idle, accepted string, kv kindVersions) *networkPolicyCheck {
	c := &networkPolicyCheck{Kind: row.Key(), Policies: n, Source: source, Target: target, TargetUnknown: unknownWhy, SourceVersion: kv.source.Version}
	objs := text.Plural(n, row.Key()+" object", row.Key()+" objects")
	// invoking row.EnforcedAt to weigh this cluster's engines at their versions, its defined in pkg/capability/policies.go
	at := row.EnforcedAt(target, kv.target.facts())
	c.TargetVersion = at.Version
	// checking if one of its engines runs here at a version that enforces it, if so the check passes
	// checking if one runs but its version cant be read, if so its a loud warning, or a failure with the strict flag
	// checking if the source's engine is unknown, if so its a warning
	switch {
	case at.State == capability.Enforced:
		by := target
		// checking if the kind needs a version, if so the engine and its version are named
		if at.Range.Ranged() {
			by = capability.EngineLabel(at.Engine, at.Version)
		}
		c.Message = fmt.Sprintf("%s enforced here by %s.", objs, by)
		return c
	case at.State == capability.VersionUnknown && at.SettingUnknown:
		// invoking settingUnread to say why, its defined below
		why := cmp.Or(kv.target.settingsWhy[at.Engine], settingUnread(at, kv.target.settings))
		c.Message = fmt.Sprintf("Verify can't tell if %s has %s turned on here (%s), and only %s enforces %s. Check the setting on this cluster.", at.Engine, at.Range.Setting, why, at.Range.Describe(), objs)
		c.unknownOutcome(accepted, kv.strict)
		return c
	case at.State == capability.VersionUnknown:
		img := kv.target.images[at.Engine]
		// checking if theres no image to name, if so it says so
		if img == "" {
			img = "nothing verify could read"
		}
		c.Message = fmt.Sprintf("Verify can't read %s's version here (from %s), and only %s enforces %s. Check the version on this cluster.", at.Engine, img, at.Range.Describe(), objs)
		// invoking unknownOutcome to warn, fail or accept, its defined below
		c.unknownOutcome(accepted, kv.strict)
		return c
	case source == netpolicy.Unknown:
		// an export from an earlier version doesnt say what the source ran, so its a warning, not a failure
		c.Warning = true
		c.Message = fmt.Sprintf("The export doesn't record the source's network policy engine (export again with this version to record it), and %s. Only %s enforces %s.", kindTargetState(target, unknownWhy, idle, at.Reason), row.Engines(), objs)
		return c
	}
	from := source
	// checking if the source's engine needed a version and the export recorded it, if so its named
	if kv.source.State == capability.Enforced && kv.source.Range.Ranged() {
		from = capability.EngineLabel(kv.source.Engine, kv.source.Version)
	}
	// invoking kindTargetState to say what was found here, its defined below
	c.Message = fmt.Sprintf("The source enforced its %s with %s, and %s, so here they apply but aren't enforced. To enforce them, run %s.", objs, from, kindTargetState(target, unknownWhy, idle, at.Reason), row.Engines())
	// checking if the user accepted it unenforced, if so its a warning instead of a failure
	if accepted != "" {
		c.Accepted, c.Warning = accepted, true
		c.Message += " Accepted unenforced (" + accepted + ")."
		return c
	}
	c.Failed = true
	c.Message += fmt.Sprintf(" To pass without enforcement, on purpose, choose %s (or %s) for %s in the translation's %s, or pass --accept-unenforced-network-policies.",
		translate.AcceptUnenforced, translate.LeaveOut, translate.PolicyKindFeature(row.Key()), translate.DecisionsFile)
	return c
}

// settingUnread takes what EnforcedAt found and this cluster's settings, and says why the setting couldnt be told from a ConfigMap that was read
func settingUnread(at capability.Enforcement, settings map[string]map[string]string) string {
	cm := "the ConfigMap " + netpolicy.SettingsNamespace(at.Engine) + "/" + netpolicy.SettingsConfigMap(at.Engine)
	s, read := settings[at.Engine]
	val, has := s[at.Range.Setting]
	// checking if the ConfigMap's data couldnt be read, the key is missing, left to Antrea's AllAlpha, or set to something else, if so its said which
	switch {
	case !read:
		return cm + " doesn't hold values verify can read"
	case !has:
		return fmt.Sprintf("%s doesn't set %s, and SetDrift doesn't know its default in %s", cm, at.Range.Setting, capability.VersionLabel(at.Engine, at.Version))
	case val == netpolicy.OVNEnvFrom:
		return fmt.Sprintf("ovnkube-node takes %s from another object", at.Range.Setting)
	case val == netpolicy.AntreaAllAlpha:
		return fmt.Sprintf("%s doesn't set %s and turns AllAlpha on", cm, at.Range.Setting)
	}
	return fmt.Sprintf("%s sets %s to %q, not true or false", cm, at.Range.Setting, val)
}

// unknownOutcome takes how the kind was accepted, if it was, and whether the strict flag was given, and makes a check verify couldnt tell a warning, a failure or accepted
func (c *networkPolicyCheck) unknownOutcome(accepted string, strict bool) {
	// checking if they were accepted unenforced, then if the strict flag is given, if so its a warning or a failure
	switch {
	case accepted != "":
		c.Accepted, c.Warning = accepted, true
		c.Message += " Accepted unenforced (" + accepted + ")."
	case strict:
		c.Failed = true
		c.Message += " It fails because " + strictVersionsFlag + " was given."
	default:
		c.Warning = true
		c.Message += " To fail on this instead, as in CI, pass " + strictVersionsFlag + "."
	}
}

// kindTargetState takes this cluster's engine, why its unknown, any idle engine, and why an engine that runs here doesnt enforce the kind at its version, and says what verify found about this cluster's engines for it
func kindTargetState(target, unknownWhy, idle, outside string) string {
	// checking if the engine is unknown, idle or missing, if so the sentence says which
	switch {
	case target == netpolicy.Unknown:
		return "verify can't tell which engine this cluster runs: " + unknownWhy
	case idle != "":
		return "this cluster doesn't enforce them yet: " + idle + " is installed but runs on no nodes"
	case target == netpolicy.None:
		return "this cluster runs no network policy engine"
	case outside != "":
		return "this cluster runs " + outside
	}
	return "this cluster runs " + target + ", which doesn't enforce them"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
