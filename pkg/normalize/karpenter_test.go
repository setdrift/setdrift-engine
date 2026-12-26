// tests removing what Karpenter writes back onto the NodePools, node classes and Pods people define, and that what they sent stays

package normalize

import (
	"testing"
)

// kwokNodePool is a NodePool as Karpenter v1.16.0's kwok provider left it on kind, applied with kubectl --server-side, its managedFields as read back
const kwokNodePool = `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop","generation":1,
  "annotations":{"karpenter.sh/nodepool-hash":"17989651404153469138","karpenter.sh/nodepool-hash-version":"v3"},
  "managedFields":[
    {"apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1","manager":"kubectl","operation":"Apply","fieldsV1":{"f:spec":{"f:limits":{"f:cpu":{}},
      "f:template":{"f:metadata":{"f:labels":{}},"f:spec":{"f:nodeClassRef":{"f:group":{},"f:kind":{},"f:name":{}},"f:requirements":{}}}}}},
    {"apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1","manager":"karpenter","operation":"Update","fieldsV1":{"f:metadata":{"f:annotations":{".":{},
      "f:karpenter.sh/nodepool-hash":{},"f:karpenter.sh/nodepool-hash-version":{}}}}},
    {"apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1","manager":"karpenter","operation":"Update","subresource":"status","fieldsV1":{"f:status":{".":{},"f:nodes":{}}}}]},
  "spec":{"limits":{"cpu":"64"},"template":{"metadata":{"labels":{"team":"shop"}},
    "spec":{"nodeClassRef":{"group":"karpenter.kwok.sh","kind":"KWOKNodeClass","name":"default"},
      "requirements":[{"key":"karpenter.sh/capacity-type","operator":"In","values":["on-demand"]}]}}},
  "status":{"nodes":1}}`

// check that the hash annotations Karpenter wrote on a NodePool go, by its managedFields, and the spec the user applied stays
func TestKarpenterNodePoolHash(t *testing.T) {
	got := run(t, parse(t, kwokNodePool))
	want := `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop"},"spec":{"limits":{"cpu":"64"},` +
		`"template":{"metadata":{"labels":{"team":"shop"}},"spec":{"nodeClassRef":{"group":"karpenter.kwok.sh","kind":"KWOKNodeClass","name":"default"},` +
		`"requirements":[{"key":"karpenter.sh/capacity-type","operator":"In","values":["on-demand"]}]}}}}`
	// checking if only what the user applied is left
	if s := jsonOf(got); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}

// ec2NodeClass gives back an EC2NodeClass with the given managedFields json, empty for none, as Karpenter's AWS provider leaves one
// built from aws/karpenter-provider-aws v1.16.0, the hash controller (pkg/controllers/nodeclass/hash) and the finalizer (pkg/controllers/nodeclass/controller.go) are merge patches, so Update entries
func ec2NodeClass(managed string) string {
	return `{"apiVersion":"karpenter.k8s.aws/v1","kind":"EC2NodeClass","metadata":{"name":"shop"` + managed + `,
	  "annotations":{"acme.io/team":"shop","karpenter.k8s.aws/ec2nodeclass-hash":"6821555240594823858","karpenter.k8s.aws/ec2nodeclass-hash-version":"v6"},
	  "finalizers":["karpenter.k8s.aws/termination"]},
	  "spec":{"role":"KarpenterNodeRole-shop","amiSelectorTerms":[{"alias":"al2023@latest"}],
	    "subnetSelectorTerms":[{"tags":{"karpenter.sh/discovery":"shop"}}]},
	  "status":{"instanceProfile":"shop_123"}}`
}

// the managedFields of an EC2NodeClass Argo CD applied, Karpenter's hashes and finalizer, and its status
const ec2NodeClassManaged = `,"managedFields":[
    {"apiVersion":"karpenter.k8s.aws/v1","fieldsType":"FieldsV1","manager":"argocd-controller","operation":"Apply","fieldsV1":{"f:metadata":{"f:annotations":{"f:acme.io/team":{}}},
      "f:spec":{"f:role":{},"f:amiSelectorTerms":{},"f:subnetSelectorTerms":{}}}},
    {"apiVersion":"karpenter.k8s.aws/v1","fieldsType":"FieldsV1","manager":"karpenter","operation":"Update","fieldsV1":{"f:metadata":{
      "f:annotations":{"f:karpenter.k8s.aws/ec2nodeclass-hash":{},"f:karpenter.k8s.aws/ec2nodeclass-hash-version":{}},
      "f:finalizers":{".":{},"v:\"karpenter.k8s.aws/termination\"":{}}}}},
    {"apiVersion":"karpenter.k8s.aws/v1","fieldsType":"FieldsV1","manager":"karpenter","operation":"Update","subresource":"status","fieldsV1":{"f:status":{".":{},"f:instanceProfile":{}}}}]`

// check that Karpenter's hashes and termination finalizer go from an EC2NodeClass, with managedFields and from files without them, and the user's annotation stays
func TestKarpenterEC2NodeClass(t *testing.T) {
	want := `{"apiVersion":"karpenter.k8s.aws/v1","kind":"EC2NodeClass","metadata":{"annotations":{"acme.io/team":"shop"},"name":"shop"},` +
		`"spec":{"amiSelectorTerms":[{"alias":"al2023@latest"}],"role":"KarpenterNodeRole-shop","subnetSelectorTerms":[{"tags":{"karpenter.sh/discovery":"shop"}}]}}`
	for name, managed := range map[string]string{"managedFields": ec2NodeClassManaged, "files": ""} {
		got := run(t, parse(t, ec2NodeClass(managed)))
		// checking if only what the user defined is left
		if s := jsonOf(got); s != want {
			t.Errorf("%s: got  %s\nwant %s", name, s, want)
		}
	}
}

// check that the AKSNodeClass hashes go too, from files, as AKS node auto-provisioning's Karpenter writes them
// built from Azure/karpenter-provider-azure v1.15.2, AnnotationAKSNodeClassHash in pkg/apis/v1beta1/labels.go
func TestKarpenterAKSNodeClass(t *testing.T) {
	got := run(t, parse(t, `{"apiVersion":"karpenter.azure.com/v1beta1","kind":"AKSNodeClass","metadata":{"name":"shop",
	  "annotations":{"karpenter.azure.com/aksnodeclass-hash":"1234","karpenter.azure.com/aksnodeclass-hash-version":"v3"},
	  "finalizers":["karpenter.azure.com/termination"]},"spec":{"imageFamily":"AzureLinux"}}`))
	want := `{"apiVersion":"karpenter.azure.com/v1beta1","kind":"AKSNodeClass","metadata":{"name":"shop"},"spec":{"imageFamily":"AzureLinux"}}`
	// checking if only the spec is left
	if s := jsonOf(got); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}

// hashedNodePool gives back a NodePool with Karpenter's hashes, written by the given manager, and the spec a person applied with kubectl
func hashedNodePool(writer string) string {
	return `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop",
	  "annotations":{"karpenter.sh/nodepool-hash":"1","karpenter.sh/nodepool-hash-version":"v3"},
	  "managedFields":[
	    {"apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1","manager":"kubectl-client-side-apply","operation":"Update","fieldsV1":{"f:spec":{"f:limits":{}}}},
	    {"apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1","manager":"` + writer + `","operation":"Update","fieldsV1":{"f:metadata":{"f:annotations":{".":{},
	      "f:karpenter.sh/nodepool-hash":{},"f:karpenter.sh/nodepool-hash-version":{}}}}}]},
	  "spec":{"limits":{"cpu":"8"}}}`
}

// check that the hashes go from a NodePool a person applied on AKS node auto-provisioning, whose Karpenter writes as karpenter, and on EKS Auto Mode, whose Karpenter writes as eks-auto-mode
// both as the kept AKS Automatic and EKS Auto Mode snapshots show it, kubectl-client-side-apply and the platform's Karpenter as the NodePool's writers
func TestKarpenterNodePoolHashPlatforms(t *testing.T) {
	for _, writer := range []string{"karpenter", "eks-auto-mode"} {
		o := parse(t, hashedNodePool(writer))
		run(t, o)
		// checking if both hashes went
		if a := o.GetAnnotations(); len(a) != 0 {
			t.Errorf("%s: annotations %v", writer, a)
		}
	}
	// checking that a manager that isnt Karpenter's keeps the hashes, the user may have sent them
	o := parse(t, hashedNodePool("acme-operator"))
	run(t, o)
	if a := o.GetAnnotations(); len(a) != 2 {
		t.Errorf("acme-operator: annotations %v", a)
	}
}

// check that a hash someone else's manager owns stays, it was sent on purpose, like a manifest copied from a live object and applied
func TestKarpenterHashSentKept(t *testing.T) {
	o := parse(t, `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop",
	  "annotations":{"karpenter.sh/nodepool-hash":"1","karpenter.sh/nodepool-hash-version":"v3"},
	  "managedFields":[{"apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1","manager":"kubectl-client-side-apply","operation":"Update","fieldsV1":{
	    "f:metadata":{"f:annotations":{"f:karpenter.sh/nodepool-hash":{}}},"f:spec":{"f:limits":{}}}}]},
	  "spec":{"limits":{"cpu":"8"}}}`)
	run(t, o)
	// checking if the hash the user sent stayed and the version no one sent went
	if a := o.GetAnnotations(); len(a) != 1 || a["karpenter.sh/nodepool-hash"] != "1" {
		t.Errorf("annotations %v", a)
	}
}

// check that the deletion cost Karpenter writes on a bare Pod it placed goes, and one the user set stays
// Karpenter's pod-deletion-cost controller writes it with a merge patch (pkg/controllers/pod/deletioncost/annotation.go in kubernetes-sigs/karpenter v1.16.0)
func TestKarpenterDeletionCost(t *testing.T) {
	pod := func(manager string) string {
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
		  "annotations":{"controller.kubernetes.io/pod-deletion-cost":"-10"},
		  "managedFields":[{"apiVersion":"v1","fieldsType":"FieldsV1","manager":"kubectl","operation":"Apply","fieldsV1":{"f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{},"f:image":{}}}}}},
		    {"apiVersion":"v1","fieldsType":"FieldsV1","manager":"` + manager + `","operation":"Update","fieldsV1":{"f:metadata":{"f:annotations":{".":{},"f:controller.kubernetes.io/pod-deletion-cost":{}}}}}]},
		  "spec":{"containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0"}]}}`
	}
	o := parse(t, pod("karpenter"))
	run(t, o)
	// checking if Karpenter's deletion cost went
	if a := o.GetAnnotations(); len(a) != 0 {
		t.Errorf("karpenter's: annotations %v", a)
	}
	o = parse(t, pod("kubectl-annotate"))
	run(t, o)
	// checking if the user's deletion cost stayed
	if a := o.GetAnnotations(); len(a) != 1 {
		t.Errorf("user's: annotations %v", a)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
