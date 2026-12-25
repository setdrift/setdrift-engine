// the platform rules for the local distributions k3s and minikube, the objects they create in every cluster, which a new cluster gets from its own setup

package provenance

import (
	"slices"
	"strings"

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
