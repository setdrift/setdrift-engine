// checks for verify that this cluster enforces the network policies the source enforced
// a NetworkPolicy applies on any cluster, but only takes effect where an engine enforces it
// when the source enforced the export's policies and this cluster doesnt, or verify cant tell, verify fails loudly
// the user can accept that on purpose, with accept-unenforced in a translation's decisions or --accept-unenforced-network-policies

package main

import (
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

// targetNetworkPolicy takes the dynamic client and reads this cluster's system DaemonSets and the VPC CNI's ConfigMap, to name the engine enforcing policies
// it gives back netpolicy.Unknown and why when it cant read them, like a CI identity limited to its own namespaces
// idle names the engines installed but running on no nodes yet, like GKE's calico-node before its nodes are recreated
func targetNetworkPolicy(ctx context.Context, dyn dynamic.Interface) (engine, unknownWhy, idle string) {
	var objs []*unstructured.Unstructured
	// listing the DaemonSets in each namespace an engine runs in
	for _, ns := range netpolicy.Namespaces() {
		l, err := dyn.Resource(daemonSetsGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
		// checking if the list was refused or failed, if so the engine is unknown and why is said
		// a namespace that doesnt exist is skipped
		switch {
		case apierrors.IsForbidden(err):
			return netpolicy.Unknown, fmt.Sprintf("these credentials can't list DaemonSets in %s (verify needs list on daemonsets.apps there to see the network policy engine)", ns), ""
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return netpolicy.Unknown, fmt.Sprintf("listing DaemonSets in %s failed: %v", ns, err), ""
		}
		for i := range l.Items {
			objs = append(objs, &l.Items[i])
		}
	}
	// reading the VPC CNI's ConfigMap, where EKS turns its network policy agent on
	cm, err := dyn.Resource(configMapsGVR).Namespace("kube-system").Get(ctx, netpolicy.VPCCNIConfigMap, metav1.GetOptions{})
	// checking if it was read, refused, missing or failed
	switch {
	case err == nil:
		objs = append(objs, cm)
	case apierrors.IsForbidden(err):
		// checking if a DaemonSet already shows an engine, if so the ConfigMap doesnt matter
		if e := netpolicy.Detect(objs); netpolicy.Enforced(e) {
			return e, "", ""
		}
		return netpolicy.Unknown, fmt.Sprintf("these credentials can't read the ConfigMap kube-system/%s (verify needs get on it to see EKS's network policy setting)", netpolicy.VPCCNIConfigMap), ""
	case !apierrors.IsNotFound(err):
		return netpolicy.Unknown, fmt.Sprintf("reading the ConfigMap kube-system/%s failed: %v", netpolicy.VPCCNIConfigMap, err), ""
	}
	// invoking netpolicy.Detect for the engine and netpolicy.Idle for the engines installed but not running yet, theyre defined in pkg/netpolicy/netpolicy.go
	return netpolicy.Detect(objs), "", strings.Join(netpolicy.Idle(objs), ", ")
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

// checkPolicyKind takes one policy kind with its count and what was found, and weighs it like checkNetworkPolicies does NetworkPolicies, only its own engines enforce it
// the caller has already skipped a kind the source ran no engine for
func checkPolicyKind(row *capability.PolicyKind, n int, source, target, unknownWhy, idle, accepted string) *networkPolicyCheck {
	c := &networkPolicyCheck{Kind: row.Key(), Policies: n, Source: source, Target: target, TargetUnknown: unknownWhy}
	objs := text.Plural(n, row.Key()+" object", row.Key()+" objects")
	// checking if one of its engines runs here, if so the check passes
	// checking if the source's engine is unknown, if so its a warning
	switch {
	case row.EnforcedHere(target):
		c.Message = fmt.Sprintf("%s enforced here by %s.", objs, target)
		return c
	case source == netpolicy.Unknown:
		// an export from an earlier version doesnt say what the source ran, so its a warning, not a failure
		c.Warning = true
		c.Message = fmt.Sprintf("The export doesn't record the source's network policy engine (export again with this version to record it), and %s. Only %s enforces %s.", kindTargetState(target, unknownWhy, idle, row), row.Engines(), objs)
		return c
	}
	// invoking kindTargetState to say what was found here, its defined below
	c.Message = fmt.Sprintf("The source enforced its %s with %s, and %s, so here they apply but aren't enforced. To enforce them, run %s.", objs, source, kindTargetState(target, unknownWhy, idle, row), row.Engines())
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

// kindTargetState takes this cluster's engine, why its unknown, any idle engine and the kind, and says what verify found about this cluster's engines for it
func kindTargetState(target, unknownWhy, idle string, row *capability.PolicyKind) string {
	// checking if the engine is unknown, idle or missing, if so the sentence says which
	switch {
	case target == netpolicy.Unknown:
		return "verify can't tell which engine this cluster runs: " + unknownWhy
	case idle != "":
		return "this cluster doesn't enforce them yet: " + idle + " is installed but runs on no nodes"
	case target == netpolicy.None:
		return "this cluster runs no network policy engine"
	}
	return "this cluster runs " + target + ", which doesn't enforce them"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
