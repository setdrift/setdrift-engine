// the node-provisioner decision, for Karpenter's AWS install in an export translated for another cloud

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// NodeProvisionerFeature is the decision for Karpenter's AWS install, its controller, CRDs, EC2NodeClasses and NodePools, when the target isnt EKS
const NodeProvisionerFeature = "node-provisioner"

// karpenterAWSGroup is the API group of Karpenter's AWS provider, its EC2NodeClass
const karpenterAWSGroup = "karpenter.k8s.aws"

// karpenterGroup is Karpenter's own API group, its NodePools, NodeClaims and NodeOverlays
const karpenterGroup = "karpenter.sh"

// karpenterAWSImage is the image of Karpenter's AWS controller, without its tag
const karpenterAWSImage = "public.ecr.aws/karpenter/controller"

// provisionerEquivalent is the target's own node provisioner, how to turn it on, and what to do with the NodePools left out, by platform
var provisionerEquivalent = map[platform.Distribution]struct{ turnOn, pools string }{
	platform.AKS: {
		turnOn: "AKS's equivalent is node auto-provisioning, AKS's managed Karpenter. RESTORE.md's `az aks create` command turns it on with `--node-provisioning-mode Auto`, or on an existing cluster run `az aks update --resource-group '<resource group>' --name '<cluster>' --node-provisioning-mode Auto`",
		pools:  "Write each NodePool again for it, with an AKSNodeClass in place of its EC2NodeClass",
	},
	platform.GKE: {
		turnOn: "GKE's equivalent is node auto-provisioning. Turn it on with `gcloud container clusters update '<cluster>' --enable-autoprovisioning --max-cpu '<vCPUs>' --max-memory '<GiB>'`",
		pools:  "Set its limits to at least the NodePools' own, and use compute classes for what their requirements ask for",
	},
}

// karpenterInstall finds Karpenter's AWS install in the generic set, the objects of its groups, their CRDs, the controller's Deployment and the objects of its Helm release
// it gives back nil when the set has no sign of the AWS provider, a NodePool on its own could be for another cloud's Karpenter
func karpenterInstall(objs []*unstructured.Unstructured) []*unstructured.Unstructured {
	var found, controllers []*unstructured.Unstructured
	aws := false
	// going over the objects, picking out Karpenter's
	for _, o := range objs {
		group := o.GroupVersionKind().Group
		switch {
		// checking if its an EC2NodeClass or a NodePool, NodeClaim or NodeOverlay
		case group == karpenterAWSGroup || group == karpenterGroup:
			aws = aws || group == karpenterAWSGroup
			found = append(found, o)
		// checking if its the CRD of one of those kinds
		case group == "apiextensions.k8s.io" && o.GetKind() == "CustomResourceDefinition":
			g, _, _ := unstructured.NestedString(o.Object, "spec", "group")
			if g == karpenterAWSGroup || g == karpenterGroup {
				aws = aws || g == karpenterAWSGroup
				found = append(found, o)
			}
		// invoking runsKarpenterAWS to check if its the AWS controller's Deployment, its defined below
		case runsKarpenterAWS(o):
			aws = true
			controllers = append(controllers, o)
		}
	}
	if !aws {
		return nil
	}
	// the controller's Helm release, its ServiceAccount, RBAC, Service and PodDisruptionBudget, go with it, by the release's name and instance labels
	release := map[[2]string]bool{}
	for _, c := range controllers {
		l := c.GetLabels()
		// checking if the Deployment has both labels, if so its release is known
		if l["app.kubernetes.io/name"] != "" && l["app.kubernetes.io/instance"] != "" {
			release[[2]string{l["app.kubernetes.io/name"], l["app.kubernetes.io/instance"]}] = true
		}
	}
	for _, o := range objs {
		l := o.GetLabels()
		// checking if its of the controller's release and not picked already
		if (release[[2]string{l["app.kubernetes.io/name"], l["app.kubernetes.io/instance"]}] || slices.Contains(controllers, o)) && !slices.Contains(found, o) {
			found = append(found, o)
		}
	}
	return found
}

// runsKarpenterAWS tells if an object is a Deployment running Karpenter's AWS controller
func runsKarpenterAWS(o *unstructured.Unstructured) bool {
	if o.GetKind() != "Deployment" || o.GroupVersionKind().Group != "apps" {
		return false
	}
	containers, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	for _, c := range containers {
		// a null container is skipped, reading a nil map gives no image
		cm, _ := c.(map[string]any)
		image, _ := cm["image"].(string)
		// checking if its the controller's image, with any tag or digest
		if image == karpenterAWSImage || strings.HasPrefix(image, karpenterAWSImage+":") || strings.HasPrefix(image, karpenterAWSImage+"@") {
			return true
		}
	}
	return false
}

// nodeProvisioner decides what happens to Karpenter's AWS install on a target other than EKS, where nothing would run its controller or launch its nodes
// equivalent, the default, leaves it out and says how to turn on the target's own node auto-provisioning, leave-out only leaves it out, for a target scaled another way
// it gives back the objects left out, nil while the decision waits for the user
func (t *translator) nodeProvisioner(objs []*unstructured.Unstructured) []*unstructured.Unstructured {
	if t.to == platform.EKS {
		return nil
	}
	// invoking karpenterInstall for the install's objects, its defined above
	install := karpenterInstall(objs)
	if len(install) == 0 {
		return nil
	}
	var pools []string
	for _, o := range install {
		// checking if its a NodePool, if so its named for the user to write again
		if o.GroupVersionKind().Group == karpenterGroup && o.GetKind() == "NodePool" {
			pools = append(pools, o.GetName())
		}
	}
	what := fmt.Sprintf("Karpenter's AWS install (%s) launches EC2 instances, which %s can't run. equivalent leaves it out and says how to turn on %s's own node auto-provisioning; leave-out only leaves it out, for a cluster scaled another way",
		text.Plural(len(install), "object", "objects"), t.tgt.Name, t.tgt.Name)
	c := t.decide(Decision{Feature: NodeProvisionerFeature, What: what, Options: []string{Equivalent, LeaveOut}, Default: Equivalent, Basis: Fingerprint(install)})
	t.r.NodeProvisioner = c
	if c == "" {
		return nil
	}
	why := fmt.Sprintf("left out of the translation (%s)%s, with the rest of Karpenter's AWS install, which %s can't run", c, t.decidedHow(NodeProvisionerFeature), t.tgt.Name)
	for _, o := range install {
		gvk := o.GroupVersionKind()
		t.r.Patches = append(t.r.Patches, Patch{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind, Namespace: o.GetNamespace(), Name: o.GetName(), Delete: true, Why: []string{why}})
	}
	note := fmt.Sprintf("Karpenter's AWS install is left out (%s), so nothing on %s launches nodes for pending Pods", c, t.tgt.Name)
	// checking if there were NodePools, if so theyre named
	if len(pools) > 0 {
		note += fmt.Sprintf(". Its %s %s", text.Word(len(pools), "NodePool was", "NodePools were"), strings.Join(pools, ", "))
	}
	// checking if the equivalent was chosen and the target has one SetDrift knows, if so how to turn it on follows, and what to do with the NodePools
	if eq, ok := provisionerEquivalent[t.to]; c == Equivalent && ok {
		note += ". " + eq.turnOn
		if len(pools) > 0 {
			note += ". " + eq.pools
		}
		// invoking poolRequirements for each NodePool's requirements as the target's Karpenter reads them, its defined below
		for _, o := range install {
			if o.GroupVersionKind().Group == karpenterGroup && o.GetKind() == "NodePool" {
				note += t.poolRequirements(o)
			}
		}
	}
	t.r.Notes = append(t.r.Notes, note)
	return install
}

// requirementsPath is where a NodePool's requirements are, the node labels its nodes may have
var requirementsPath = []string{"spec", "template", "spec", "requirements"}

// nodePool rewrites a NodePool's requirements for the target's Karpenter, its instance types by shape and its vCPU, memory and family labels as the target's, like an AKS NodePool's karpenter.azure.com/sku-cpu as karpenter.k8s.aws/instance-cpu on EKS
// a NodePool of Karpenter's AWS install doesnt get here on another cloud, nodeProvisioner leaves it out, and a target without Karpenter, like GKE, decides on the object instead
func (t *translator) nodePool(p *Patch, ref string, o *unstructured.Unstructured) {
	// invoking nodeClassRef to point the NodePool at the target's node class, its defined below
	t.nodeClassRef(p, ref, o)
	// checking if the target's nodes carry no shape labels, if so it runs no Karpenter SetDrift knows
	if len(t.tgt.Translate.Nodes.ShapeLabels) == 0 {
		return
	}
	reqs, _, _ := unstructured.NestedSlice(o.Object, requirementsPath...)
	// invoking requirements to rewrite them, its defined below
	if out, changed := (&placer{t: t, p: p, ref: ref}).requirements(reqs); changed {
		p.Ops = append(p.Ops, Op{Op: "replace", Path: "/" + joinPointer(requirementsPath), Value: out})
	}
}

// nodeClassRefPath is where a NodePool names its node class, the provider's object with the cloud's settings for its nodes
var nodeClassRefPath = []string{"spec", "template", "spec", "nodeClassRef"}

// targetNodeClass gives back the node class a NodePool names on the target's variant, nil when the target has no Karpenter, like GKE
func (t *translator) targetNodeClass() *capability.NodeClass {
	variant := ""
	if t.variant != nil {
		variant = t.variant.Name
	}
	ncs := t.tgt.Translate.Nodes.NodeClasses
	for i := range ncs {
		if ncs[i].Variant == "" || ncs[i].Variant == variant {
			return &ncs[i]
		}
	}
	return nil
}

// nodeClassRef points a NodePool naming another cloud's node class, like an AKSNodeClass on EKS, at the target's, its default class where the target makes one, the same name where it doesnt
// the README says what to create or check, a NodePool naming a class that isnt there launches no nodes
// within one cloud the class stays, Auto Mode and standard's labels arent rewritten for each other either
func (t *translator) nodeClassRef(p *Patch, ref string, o *unstructured.Unstructured) {
	nc := t.targetNodeClass()
	if nc == nil {
		return
	}
	src, ok, _ := unstructured.NestedMap(o.Object, nodeClassRefPath...)
	if !ok {
		return
	}
	group, _ := src["group"].(string)
	kind, _ := src["kind"].(string)
	name, _ := src["name"].(string)
	// checking if the group is only another platform's, a class of the target's own stays
	if group == nc.Group || !t.foreign(t.m.GroupOwners(group)) {
		return
	}
	to := nc.Name
	if to == "" {
		to = name
	}
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/" + joinPointer(nodeClassRefPath), Value: map[string]any{"group": nc.Group, "kind": nc.Kind, "name": to}})
	p.Why = append(p.Why, fmt.Sprintf("nodeClassRef %s %s (%s) becomes %s %s (%s), the node class NodePools name on %s", kind, name, group, nc.Kind, to, nc.Group, t.tgt.Name))
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s now names %s %s (%s) for its nodes. %s", ref, nc.Kind, to, nc.Group, nc.Check))
}

// poolRequirements takes a NodePool of Karpenter's AWS install, left out, and says its requirements as the target's Karpenter reads them, for writing it again, empty when theyre the same or the target has no Karpenter
func (t *translator) poolRequirements(o *unstructured.Unstructured) string {
	if len(t.tgt.Translate.Nodes.ShapeLabels) == 0 {
		return ""
	}
	reqs, _, _ := unstructured.NestedSlice(o.Object, requirementsPath...)
	// the rewrite's reasons go in the note, the object being left out has no README entry of its own, and its relaxed placement notes are dropped for the same reason
	notes := len(t.r.Notes)
	p := &Patch{}
	out, changed := (&placer{t: t, p: p, ref: "NodePool " + o.GetName()}).requirements(reqs)
	t.r.Notes = t.r.Notes[:notes]
	if !changed {
		return ""
	}
	var said []string
	for _, r := range out {
		rm, _ := r.(map[string]any)
		var values []string
		for _, v := range asSlice(rm["values"]) {
			values = append(values, fmt.Sprint(v))
		}
		said = append(said, strings.TrimSpace(fmt.Sprintf("%v %v %s", rm["key"], rm["operator"], strings.Join(values, ","))))
	}
	text := "none"
	if len(said) > 0 {
		text = strings.Join(said, "; ")
	}
	return fmt.Sprintf(". Written again for %s, NodePool %s's requirements are %s (%s)", t.tgt.Name, o.GetName(), text, strings.Join(p.Why, "; "))
}

// requirements takes a NodePool's requirements and rewrites each by label's rules, as a node affinity's expressions are, giving back the new ones and whether they changed
// a minValues above the values left, two types of one shape becoming one, is lowered to their count, Karpenter rejects one it cant meet
func (pl *placer) requirements(reqs []any) ([]any, bool) {
	if len(reqs) == 0 {
		return nil, false
	}
	// invoking expressions to rewrite them as one term's, its defined in placement.go
	term, _, _ := pl.expressions(map[string]any{"matchExpressions": reqs})
	out, _ := term["matchExpressions"].([]any)
	if !pl.affChanged {
		return nil, false
	}
	if out == nil {
		out = []any{}
	}
	// going through the rewritten requirements, lowering a minValues the values no longer meet
	for i, r := range out {
		rm, _ := r.(map[string]any)
		n := len(asSlice(rm["values"]))
		if mv, ok := asInt(rm["minValues"]); ok && n > 0 && mv > n {
			nr := maps.Clone(rm)
			nr["minValues"] = int64(n)
			out[i] = nr
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("minValues of %v lowered from %d to %d, the values it had now being %d on %s", rm["key"], mv, n, n, pl.t.tgt.Name))
		}
	}
	return out, true
}

// asInt takes a number as YAML or JSON reads it and gives it back as an int
func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int64:
		return int(n), true
	case int:
		return n, true
	case float64:
		return int(n), true
	}
	return 0, false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
