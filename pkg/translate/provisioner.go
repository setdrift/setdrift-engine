// the node-provisioner decision, for Karpenter's AWS install in an export translated for another cloud

package translate

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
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
		turnOn: "AKS's equivalent is node auto-provisioning, AKS's managed Karpenter. RESTORE.md's `az aks create` command turns it on with `--node-provisioning-mode Auto`, or on an existing cluster run `az aks update --resource-group <resource group> --name <cluster> --node-provisioning-mode Auto`",
		pools:  "Write each NodePool again for it, with an AKSNodeClass in place of its EC2NodeClass",
	},
	platform.GKE: {
		turnOn: "GKE's equivalent is node auto-provisioning. Turn it on with `gcloud container clusters update <cluster> --enable-autoprovisioning --max-cpu <vCPUs> --max-memory <GiB>`",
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
		image, _ := c.(map[string]any)["image"].(string)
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
	why := fmt.Sprintf("left out of the translation, as decided (%s), with the rest of Karpenter's AWS install, which %s can't run", c, t.tgt.Name)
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
	}
	t.r.Notes = append(t.r.Notes, note)
	return install
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
