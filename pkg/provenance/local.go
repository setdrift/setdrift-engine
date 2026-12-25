// the platform rules for the local distributions k3s and minikube, the objects they create in every cluster, which a new cluster gets from its own setup

package provenance

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the annotations k3s's apply library (wrangler's objectset) writes on every object it applies, naming the object it applied it for
const (
	objectsetOwnerGVK  = "objectset.rio.cattle.io/owner-gvk"
	objectsetOwnerName = "objectset.rio.cattle.io/owner-name"
	objectsetOwnerNS   = "objectset.rio.cattle.io/owner-namespace"
)

// the owner-gvk values of k3s's Addon, which k3s's deploy controller applies a manifest file for, and of helm-controller's HelmChart
const (
	k3sAddonGVK     = "k3s.cattle.io/v1, Kind=Addon"
	k3sHelmChartGVK = "helm.cattle.io/v1, Kind=HelmChart"
)

// k3sAddons are the Addons k3s writes from the manifests it ships, named after their files in /var/lib/rancher/k3s/server/manifests (k3s 1.36)
// a manifest you put in that folder yourself gets an Addon too, with your file's name, so its objects stay yours
var k3sAddons = map[string]bool{
	"ccm": true, "coredns": true, "local-storage": true, "rolebindings": true, "runtimes": true, "traefik": true,
	// metrics-server's files
	"aggregated-metrics-reader": true, "auth-delegator": true, "auth-reader": true, "metrics-apiservice": true,
	"metrics-server-deployment": true, "metrics-server-service": true, "resource-reader": true,
}

// k3sCharts are the HelmCharts k3s's own traefik Addon creates, a HelmChart you create yourself has another name or another namespace
var k3sCharts = map[string]bool{"traefik": true, "traefik-crd": true}

// k3sUnmarked are k3s's own objects that carry no field manager and no annotation, keyed by namespace/kind/name, checked only on k3s
// svclb is the ServiceAccount of the DaemonSets k3s's service load balancer runs for each LoadBalancer Service
var k3sUnmarked = map[string]bool{"kube-system/ServiceAccount/svclb": true}

// k3sManager tells if m is a field manager of k3s's own, k3s is the server process and the controllers it embeds, and the rest are named for their node after an @
// deploy@ applies the Addons, k3s-supervisor@ writes the server's certificates, node passwords and cluster-dns, helm-controller@ installs the HelmCharts
func k3sManager(m string) bool {
	return m == "k3s" || strings.HasPrefix(m, "deploy@") || strings.HasPrefix(m, "k3s-supervisor@") || strings.HasPrefix(m, "helm-controller@")
}

// k3sEvidence gives back the evidence that k3s wrote o itself and no one changed it since, or nil, its checked only on k3s
// k3s applies the manifests it ships as Addons, with its deploy controller, and its packaged traefik as a HelmChart, which helm-controller installs
// what those apply carries objectset annotations naming the Addon or HelmChart, so an object of k3s's own Addon or chart is k3s's
// an Addon or HelmChart of yours, from a manifest you put in k3s's folder, is yours even though k3s's controllers applied it
// what Helm installs for a chart carries Helm's release annotations and is left to the Helm rule
func k3sEvidence(o *resource.Object) map[string]string {
	ann := o.GetAnnotations()
	gvk := o.GroupVersionKind()
	// checking if Helm installed it, if so the Helm rule decides, helm-controller installs k3s's traefik and your HelmCharts alike
	if ann[helmReleaseName] != "" {
		return nil
	}
	w := writers(o)
	// checking if no one wrote it, if so it can only be one of k3s's known objects without a manager
	if len(w) == 0 {
		// checking if its one of them by name
		if k3sUnmarked[o.GetNamespace()+"/"+gvk.Kind+"/"+o.GetName()] {
			return map[string]string{"name": o.GetName()}
		}
		return nil
	}
	ev := map[string]string{}
	// claimed tells if the object names k3s's own Addon or chart, so a write by anyone else is a change to k3s's object
	claimed := false
	// checking which Addon or chart the object came from, the Addon itself, an object an Addon applied, or one helm-controller applied for a chart
	switch owner := ann[objectsetOwnerGVK]; {
	case gvk.Group == "k3s.cattle.io" && gvk.Kind == "Addon":
		// checking if its one of the Addons k3s ships, if not its a manifest of yours
		if o.GetNamespace() != "kube-system" || !k3sAddons[o.GetName()] {
			return nil
		}
		ev["addon"], claimed = o.GetName(), true
	case owner == k3sAddonGVK:
		// checking if the Addon is one k3s ships, if not its a manifest of yours
		if ann[objectsetOwnerNS] != "kube-system" || !k3sAddons[ann[objectsetOwnerName]] {
			return nil
		}
		ev[objectsetOwnerName], claimed = ann[objectsetOwnerName], true
	case owner == k3sHelmChartGVK:
		// checking if the HelmChart is k3s's traefik, if not its a chart of yours
		if ann[objectsetOwnerNS] != "kube-system" || !k3sCharts[ann[objectsetOwnerName]] {
			return nil
		}
		ev[objectsetOwnerName], claimed = ann[objectsetOwnerName], true
	case slices.ContainsFunc(w, func(m string) bool { return strings.HasPrefix(m, "helm-controller@") }):
		// helm-controller wrote it with no chart named, so its no sure sign of k3s's own
		return nil
	}
	// the writers that arent k3s's
	others := slices.DeleteFunc(slices.Clone(w), k3sManager)
	// checking if anyone else wrote it
	if len(others) > 0 {
		// checking if it names k3s's own Addon or chart, if so someone changed k3s's object, invoking AddFinding to say so, its defined in pkg/resource/resource.go
		if claimed {
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
				"was created by k3s and changed since by %s, so it is exported to keep the change; a new k3s cluster creates its own",
				strings.Join(others, ", "))
		}
		return nil
	}
	ev["managedFields"] = strings.Join(w, ",")
	return ev
}

// k3sChart tells if o is one of the HelmCharts k3s's own traefik Addon creates, traefik or traefik-crd in kube-system, as k3s wrote it
// thats the chart's objectset annotations naming the traefik Addon in kube-system, and only k3s's deploy controller and helm-controller writing it
// a HelmChart of yours has no Addon named, or another writer, like kubectl, so it stays yours even when its named traefik
func k3sChart(o *resource.Object) bool {
	gvk := o.GroupVersionKind()
	ann := o.GetAnnotations()
	// checking if its a HelmChart k3s ships, by kind, namespace and name
	if gvk.Group != "helm.cattle.io" || gvk.Kind != "HelmChart" || o.GetNamespace() != "kube-system" || !k3sCharts[o.GetName()] {
		return false
	}
	// checking if k3s's traefik Addon applied it, if not its a chart of yours
	if ann[objectsetOwnerGVK] != k3sAddonGVK || ann[objectsetOwnerNS] != "kube-system" || ann[objectsetOwnerName] != "traefik" {
		return false
	}
	w := writers(o)
	// hasPrefix tells if one of the writers starts with p
	hasPrefix := func(p string) bool {
		return slices.ContainsFunc(w, func(m string) bool { return strings.HasPrefix(m, p) })
	}
	// checking if the deploy controller applied it, helm-controller took it up, and no one else wrote it
	return hasPrefix("deploy@") && hasPrefix("helm-controller@") && !slices.ContainsFunc(w, func(m string) bool { return !k3sManager(m) })
}

// k3sReleases takes the collected objects and the platform classification and gives back the Helm releases helm-controller installed for k3s's own charts, as namespace/release, mapped to the chart's name
// helm-controller names the release after the HelmChart and installs it in the chart's targetNamespace, or the chart's own namespace without one
// its empty on a cluster not classified as k3s
func k3sReleases(objs []*resource.Object, cls *platform.Classification) map[string]string {
	out := map[string]string{}
	// checking if the cluster is confidently k3s, if not its charts arent looked for
	if !cls.Is(platform.K3s) {
		return out
	}
	// going over the objects for k3s's own HelmCharts
	for _, o := range objs {
		// invoking k3sChart and checking if its one of k3s's own charts, its defined above
		if !k3sChart(o) {
			continue
		}
		ns, _, _ := unstructured.NestedString(o.Object, "spec", "targetNamespace")
		// checking if the chart names no target namespace, if so helm-controller installs it in the chart's own
		if ns == "" {
			ns = o.GetNamespace()
		}
		out[ns+"/"+o.GetName()] = o.GetName()
	}
	return out
}

// k3sRelease takes o, the provenance its markers gave and k3s's own releases from k3sReleases, and gives back k3s's provenance for an object of one of those releases, or p as it was
// helm-controller installs k3s's traefik and traefik-crd charts with Helm, so their objects carry Helm's release annotations like a `helm install` of yours, and the Helm rule would take them
// a new k3s cluster installs them itself, so theyre the platform's, this is the one case k3s comes before the Helm rule
// an object of the release someone else wrote since is exported to keep the change, with a PLATFORM_OBJECT_CHANGED finding
func k3sRelease(o *resource.Object, p *snapshotv1alpha1.Provenance, releases map[string]string) *snapshotv1alpha1.Provenance {
	// checking if the Helm rule took the object, if not its left as it is
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_HELM {
		return p
	}
	chart, ok := releases[p.GetManager()]
	// checking if its release is one helm-controller installed for k3s's own chart, if not its a release of yours
	if !ok {
		return p
	}
	w := writers(o)
	// the writers besides Helm, which helm-controller runs to install the chart, and k3s's own
	others := slices.DeleteFunc(slices.Clone(w), func(m string) bool { return m == "helm" || k3sManager(m) })
	// checking if anyone else wrote it, if so its exported with a finding saying k3s's object was changed, invoking AddFinding, its defined in pkg/resource/resource.go
	if len(others) > 0 {
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
			"was installed by k3s's %s chart and changed since by %s, so it is exported to keep the change; a new k3s cluster installs its own",
			chart, strings.Join(others, ", "))
		return p
	}
	return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "k3s", Evidence: map[string]string{
		helmReleaseName: p.GetEvidence()[helmReleaseName], "helmChart": "kube-system/" + chart, objectsetOwnerName: "traefik", "managedFields": strings.Join(w, ","),
	}}
}

// K3sChartJobs takes the collected objects and gives back the uids of the install Jobs helm-controller runs for k3s's own traefik and traefik-crd charts, as k3s wrote them
// helm-controller keeps each finished Job as the record of the install and replaces it when the chart changes, so the Job isnt one to clean up, pkg/hygiene leaves them out
// a Job is k3s's when its objectset annotations and its owner reference name one of k3s's own charts, see k3sChart, and only k3s's managers wrote it
func K3sChartJobs(objs []*resource.Object) map[types.UID]bool {
	charts := map[types.UID]string{}
	// going over the objects for k3s's own HelmCharts, by uid
	for _, o := range objs {
		// invoking k3sChart and checking if its one of k3s's own charts, its defined above
		if k3sChart(o) {
			charts[o.GetUID()] = o.GetName()
		}
	}
	out := map[types.UID]bool{}
	// going over the Jobs in kube-system for those of k3s's charts
	for _, o := range objs {
		gvk, ann := o.GroupVersionKind(), o.GetAnnotations()
		// checking if its a Job helm-controller applied for a chart in kube-system, if not its no install Job of k3s's
		if gvk.Group != "batch" || gvk.Kind != "Job" || o.GetNamespace() != "kube-system" ||
			ann[objectsetOwnerGVK] != k3sHelmChartGVK || ann[objectsetOwnerNS] != "kube-system" {
			continue
		}
		w := writers(o)
		// checking if anyone but k3s wrote it, if so its no longer only k3s's
		if len(w) == 0 || slices.ContainsFunc(w, func(m string) bool { return !k3sManager(m) }) {
			continue
		}
		// checking if its owner reference names one of k3s's charts, the one its annotations name
		for _, r := range o.GetOwnerReferences() {
			if r.Kind == "HelmChart" && strings.HasPrefix(r.APIVersion, "helm.cattle.io/") && charts[r.UID] != "" && charts[r.UID] == ann[objectsetOwnerName] {
				out[o.GetUID()] = true
			}
		}
	}
	return out
}

// minikubeCoreDNSHost is the host entry minikube adds to CoreDNS's Corefile, for reaching the machine minikube runs on
const minikubeCoreDNSHost = "host.minikube.internal"

// minikubeEvidence gives back the evidence that minikube wrote o itself, or nil, its checked only on minikube, before kubeadm's rule
// minikube builds its cluster with kubeadm, then scales CoreDNS as minikube, replaces its Corefile with kubectl replace to add host.minikube.internal,
// applies kindnet when its the network, binds kube-system's default ServiceAccount to cluster-admin as minikube-rbac, and runs a storage provisioner that keeps a leader lock
// its storage provisioner's other objects carry the add-on manager's label and are minikube's by that, see addonEvidence
func minikubeEvidence(o *resource.Object) map[string]string {
	gvk := o.GroupVersionKind()
	name, ns := o.GetName(), o.GetNamespace()
	w := writers(o)
	switch {
	case kindnet(o):
		// minikube's default network with the docker driver and more than one node, or with --cni=kindnet
		return map[string]string{"name": name}
	case gvk.Group == "rbac.authorization.k8s.io" && gvk.Kind == "ClusterRoleBinding" && name == "minikube-rbac" && slices.Equal(w, []string{"kubectl-create"}):
		return map[string]string{"name": name}
	case gvk.Group == "" && gvk.Kind == "Endpoints" && ns == "kube-system" && name == "k8s.io-minikube-hostpath" && slices.Equal(w, []string{"storage-provisioner"}):
		// the storage provisioner's leader lock
		return map[string]string{"managedFields": "storage-provisioner"}
	case gvk.Group == "" && gvk.Kind == "ConfigMap" && ns == "kube-system" && name == "coredns" &&
		slices.Equal(w, []string{"kubeadm", "kubectl-replace"}) && strings.Contains(corefile(o), minikubeCoreDNSHost):
		// kubeadm's Corefile as minikube replaced it, a later edit of yours has another manager, or no host.minikube.internal once you replace it
		return map[string]string{"managedFields": "kubeadm,kubectl-replace", "Corefile": minikubeCoreDNSHost}
	case slices.Contains(w, "minikube") && !slices.ContainsFunc(w, func(m string) bool { return m != "minikube" && m != "kubeadm" }):
		// written only by kubeadm and minikube, like CoreDNS's Deployment that minikube scales
		return map[string]string{"managedFields": strings.Join(w, ",")}
	}
	return nil
}

// corefile gives back the Corefile in a CoreDNS ConfigMap, or ""
func corefile(o *resource.Object) string {
	data, _ := o.Object["data"].(map[string]any)
	s, _ := data["Corefile"].(string)
	return s
}

// kindnet tells if o is one of the kindnet network plugin's objects, its DaemonSet and ServiceAccount in kube-system and its ClusterRole and ClusterRoleBinding, all named kindnet
// kind always runs it, and minikube does when kindnet is the network
func kindnet(o *resource.Object) bool {
	return o.GetName() == "kindnet" && (o.GetNamespace() == "kube-system" || o.GetNamespace() == "")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
