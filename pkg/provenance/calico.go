// the platform rule for Calico, the default objects its components create at startup on any cluster that runs it

package provenance

import (
	"strings"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// calicoWriter is the field manager Calico's components write with, its libcalico-go client sets no user agent so Kubernetes records Go's own, seen on RKE2 with rke2-canal
// too generic to trust on its own, a script or tool of yours can write as it too, so only calicoDefaults are checked against it
const calicoWriter = "Go-http-client"

// calicoGroups are the API groups Calico's objects are in, crd.projectcalico.org as its CRDs store them and projectcalico.org where its v3 CRDs or API server serve them
var calicoGroups = map[string]bool{"crd.projectcalico.org": true, "projectcalico.org": true}

// calicoDefaults are the objects Calico creates when it starts, keyed by kind/name, the names from Calico v3.33.1
// calico-node's startup (node/pkg/lifecycle/startup/startup.go, ensureDefaultConfig) creates FelixConfiguration default, BGPConfiguration default,
// the IPAMConfig default (IPAMConfiguration in v3) when Calico IPAM is in use, and IPPools default-ipv4-ippool and default-ipv6-ippool from CALICO_IPV4POOL_CIDR and CALICO_IPV6POOL_CIDR (configureIPPools)
// calico-node, kube-controllers and typha call EnsureInitialized (libcalico-go/lib/clientv3/client.go), which creates ClusterInformation default and the Tiers default, kube-admin and kube-baseline
// a new cluster's Calico creates its own from its own settings, exported they would carry the old cluster's pool ranges and cluster id
var calicoDefaults = map[string]bool{
	"ClusterInformation/default": true, "FelixConfiguration/default": true, "BGPConfiguration/default": true,
	"IPAMConfig/default": true, "IPAMConfiguration/default": true,
	"IPPool/default-ipv4-ippool": true, "IPPool/default-ipv6-ippool": true,
	"Tier/default": true, "Tier/kube-admin": true, "Tier/kube-baseline": true,
}

// calicoEvidence gives back the evidence that Calico created o as one of its defaults and no one changed it since, or nil, its checked on any cluster
// Calico creates them once and leaves them for you to configure, so like a create-only object on OpenShift its Calico's only while Calico's writer is the only one
// once someone else has written it its your configuration and is exported, an object someone else created first is yours from the start
// calicoctl and Calico's API server write with the same client, so a change made with them cant be told from Calico's own
func calicoEvidence(o *resource.Object) map[string]string {
	gvk := o.GroupVersionKind()
	// checking if its one of Calico's defaults, by group, kind and name
	if !calicoGroups[gvk.Group] || !calicoDefaults[gvk.Kind+"/"+o.GetName()] {
		return nil
	}
	// isCalico tells if the manager is Calico's writer
	isCalico := func(m string) bool { return m == calicoWriter }
	// invoking changedSince to tell if Calico created it and who wrote it since, leaving out Kubernetes' own components, its defined in provenance.go
	creator, others := changedSince(o, isCalico, isCalico)
	// checking if Calico's writer didnt create it, if so its yours
	if creator == "" {
		return nil
	}
	// checking if anyone else wrote it, if so its your configuration, invoking AddFinding to say so, its defined in pkg/resource/resource.go
	if len(others) > 0 {
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
			"was created by Calico at startup for you to change, and changed since by %s, so the change is exported", strings.Join(others, ", "))
		o.Edit = &resource.PlatformEdit{Platform: "calico", Changers: others}
		// invoking markPlatformEdit to note Calico's writer for normalize, its defined in provenance.go
		markPlatformEdit(o, isCalico)
		return nil
	}
	return map[string]string{"calicoDefault": gvk.Kind + "/" + o.GetName(), "managedFields": calicoWriter}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
