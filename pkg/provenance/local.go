// the platform rules for k3s, RKE2, Rancher Desktop and minikube, the objects they create in every cluster, which a new cluster gets from its own setup
// RKE2 runs k3s's server code with its own program name, so k3s's and RKE2's rules are one set of checks with each distribution's names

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

// rke2BootstrapLabel is the label RKE2 puts on the roles and bindings it reconciles at every start, like Kubernetes' own kubernetes.io/bootstrapping (rke2 pkg/rke2/clusterrole_bootstrap.go)
const rke2BootstrapLabel = "rke2.io/bootstrapping"

// rancherDist is what tells the objects of k3s or RKE2 apart, the names its server, Addons and HelmCharts have
type rancherDist struct {
	// the distribution, the rules apply only on a cluster classified as it
	dist platform.Distribution
	// the platform manager its objects get, k3s, rke2 or rancher-desktop
	name string
	// the program name in its field managers, k3s or rke2, Rancher Desktop runs k3s
	program string
	// the name the user sees when it isnt the distribution's, like Rancher Desktop
	title string
	// true for Rancher Desktop, whose rules apply only on a k3s cluster that shows Rancher Desktop's own signals
	desktop bool
	// the Addons it writes from the manifests it ships
	addons map[string]bool
	// the HelmCharts those Addons create, mapped to the Addon that applies each
	charts map[string]string
	// its objects that carry no field manager and no annotation, keyed by namespace/kind/name
	unmarked map[string]bool
}

// k3sDist is k3s
// its Addons are named after the manifests in /var/lib/rancher/k3s/server/manifests (k3s 1.36), a manifest you put in that folder yourself gets an Addon too, with your file's name, so its objects stay yours
// its traefik Addon creates the traefik and traefik-crd HelmCharts, and its gateway-api-crd Addon (k3s 1.37 on) the gateway-api-crd HelmChart, which installs the Gateway API's CRDs
// a HelmChart you create yourself has another name or another namespace
// svclb is the ServiceAccount of the DaemonSets k3s's service load balancer runs for each LoadBalancer Service
var k3sDist = rancherDist{
	dist:    platform.K3s,
	name:    "k3s",
	program: "k3s",
	addons: map[string]bool{
		"ccm": true, "coredns": true, "gateway-api-crd": true, "local-storage": true, "rolebindings": true, "runtimes": true, "traefik": true,
		// metrics-server's files
		"aggregated-metrics-reader": true, "auth-delegator": true, "auth-reader": true, "metrics-apiservice": true,
		"metrics-server-deployment": true, "metrics-server-service": true, "resource-reader": true,
	},
	charts:   map[string]string{"traefik": "traefik", "traefik-crd": "traefik", "gateway-api-crd": "gateway-api-crd"},
	unmarked: map[string]bool{"kube-system/ServiceAccount/svclb": true},
}

// rke2Charts are the HelmCharts RKE2 ships, from charts/chart_versions.yaml in the rke2 repository (2026-12), with rke2-ingress-nginx and rke2-kube-proxy from earlier releases
// RKE2 builds without k3s's own manifests (the no_stage tag in scripts/build-binary), each of its manifests is one HelmChart in kube-system named after its file (charts/build-chart.sh)
// so each of these is both an Addon and the HelmChart that Addon applies
var rke2Charts = []string{
	"rke2-cilium", "rke2-canal", "rke2-calico", "rke2-calico-crd", "rke2-coredns", "rke2-traefik", "rke2-traefik-crd",
	"rke2-metrics-server", "rke2-multus", "rke2-multus-crd", "rke2-flannel", "rancher-vsphere-cpi", "rancher-vsphere-csi",
	"harvester-cloud-provider", "harvester-csi-driver", "rke2-ovirt-csi-driver", "rke2-snapshot-controller",
	"rke2-snapshot-controller-crd", "rke2-snapshot-validation-webhook", "rke2-runtimeclasses", "rke2-security-responder",
	"rke2-gateway-api-crd", "rke2-ingress-nginx", "rke2-kube-proxy",
}

// rke2Dist is RKE2, built from rke2Charts
var rke2Dist = func() rancherDist {
	d := rancherDist{dist: platform.RKE2, name: "rke2", program: "rke2", addons: map[string]bool{}, charts: map[string]string{}}
	// adding each chart as its own Addon
	for _, c := range rke2Charts {
		d.addons[c], d.charts[c] = true, c
	}
	return d
}()

// rancherDesktopDist is what Rancher Desktop adds to the k3s it runs, the manifests it writes into k3s's manifests folder (rancher-desktop pkg/rancher-desktop/backend/backendHelper.ts)
// they're named z followed by a digit, and Rancher Desktop deletes every such file at each start (pkg/rancher-desktop/assets/scripts/install-k3s), so on its cluster they're its own
// k3s names each Addon after its file up to the first dot (k3s pkg/deploy/controller.go), so z110-cert-manager.crds.yaml is the Addon z110-cert-manager
// z100-runtimes holds a RuntimeClass for each containerd shim, the others come with Wasm turned on, cert-manager and the spin operator as HelmCharts with their CRDs
var rancherDesktopDist = rancherDist{
	dist:    platform.K3s,
	name:    "rancher-desktop",
	program: "k3s",
	title:   "Rancher Desktop",
	desktop: true,
	addons: map[string]bool{
		"z100-runtimes": true, "z110-cert-manager": true, "z115-cert-manager": true, "z120-spin-operator": true, "z125-spin-operator": true,
	},
	charts: map[string]string{"cert-manager": "z115-cert-manager", "spin-operator": "z125-spin-operator"},
}

// rancherDists are the distributions that run k3s's server code, and Rancher Desktop's additions to k3s
var rancherDists = []rancherDist{k3sDist, rke2Dist, rancherDesktopDist}

// on tells if the distribution's rules apply on a cluster with classification cls, the cluster is confidently it, and for Rancher Desktop it shows Rancher Desktop's signals too
func (r rancherDist) on(cls *platform.Classification) bool {
	// checking if its Rancher Desktop, if so the cluster must be k3s with its signals, invoking RancherDesktop, its defined in pkg/platform/platform.go
	if r.desktop {
		return cls.RancherDesktop()
	}
	return cls.Is(r.dist)
}

// manager tells if m is a field manager of the distribution's own, its server process and the controllers it embeds, and the rest are named for their node after an @ (k3s pkg/util/client.go)
// deploy@ applies the Addons, <name>-supervisor@ writes the server's certificates, node passwords and cluster-dns, helm-controller@ installs the HelmCharts
func (r rancherDist) manager(m string) bool {
	return m == r.program || strings.HasPrefix(m, "deploy@") || strings.HasPrefix(m, r.program+"-supervisor@") || strings.HasPrefix(m, "helm-controller@")
}

// display gives the distribution's name as the user sees it, like k3s, RKE2 or Rancher Desktop
func (r rancherDist) display() string {
	// checking if it has a name of its own, if so thats the one
	if r.title != "" {
		return r.title
	}
	return r.dist.Name()
}

// evidence gives back the evidence that the distribution wrote o itself and no one changed it since, or nil, its checked only on that distribution
// it applies the manifests it ships as Addons, with its deploy controller, and its packaged charts as HelmCharts, which helm-controller installs
// what those apply carries objectset annotations naming the Addon or HelmChart, so an object of its own Addon or chart is its
// an Addon or HelmChart of yours, from a manifest you put in its folder, is yours even though its controllers applied it
// what Helm installs for a chart carries Helm's release annotations and is left to the Helm rule
func (r rancherDist) evidence(o *resource.Object) map[string]string {
	ann := o.GetAnnotations()
	gvk := o.GroupVersionKind()
	// checking if Helm installed it, if so the Helm rule decides, helm-controller installs the distribution's charts and your HelmCharts alike
	if ann[helmReleaseName] != "" {
		return nil
	}
	// checking if its one of the roles and bindings RKE2 reconciles at every start, if so its RKE2's, a change to it is put back
	if r.dist == platform.RKE2 && gvk.Group == "rbac.authorization.k8s.io" && o.GetLabels()[rke2BootstrapLabel] == "rbac-defaults" {
		return map[string]string{rke2BootstrapLabel: "rbac-defaults"}
	}
	w := writers(o)
	// checking if no one wrote it, if so it can only be one of its known objects without a manager
	if len(w) == 0 {
		// checking if its one of them by name
		if r.unmarked[o.GetNamespace()+"/"+gvk.Kind+"/"+o.GetName()] {
			return map[string]string{"name": o.GetName()}
		}
		return nil
	}
	ev := map[string]string{}
	// claimed tells if the object names the distribution's own Addon or chart, so a write by anyone else is a change to its object
	claimed := false
	// checking which Addon or chart the object came from, the Addon itself, an object an Addon applied, or one helm-controller applied for a chart
	switch owner := ann[objectsetOwnerGVK]; {
	case gvk.Group == "k3s.cattle.io" && gvk.Kind == "Addon":
		// checking if its one of the Addons the distribution ships, if not its a manifest of yours
		if o.GetNamespace() != "kube-system" || !r.addons[o.GetName()] {
			return nil
		}
		ev["addon"], claimed = o.GetName(), true
	case owner == k3sAddonGVK:
		// checking if the Addon is one the distribution ships, if not its a manifest of yours
		if ann[objectsetOwnerNS] != "kube-system" || !r.addons[ann[objectsetOwnerName]] {
			return nil
		}
		ev[objectsetOwnerName], claimed = ann[objectsetOwnerName], true
	case owner == k3sHelmChartGVK:
		// checking if the HelmChart is one the distribution ships, if not its a chart of yours
		if ann[objectsetOwnerNS] != "kube-system" || r.charts[ann[objectsetOwnerName]] == "" {
			return nil
		}
		ev[objectsetOwnerName], claimed = ann[objectsetOwnerName], true
	case slices.ContainsFunc(w, func(m string) bool { return strings.HasPrefix(m, "helm-controller@") }):
		// helm-controller wrote it with no chart named, so its no sure sign of the distribution's own
		return nil
	}
	// the writers that arent the distribution's
	others := slices.DeleteFunc(slices.Clone(w), r.manager)
	// checking if anyone else wrote it
	if len(others) > 0 {
		// checking if it names the distribution's own Addon or chart, if so someone changed its object, invoking AddFinding to say so, its defined in pkg/resource/resource.go
		if claimed {
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
				"was created by %s and changed since by %s, so the change is exported; a new %s cluster creates its own",
				r.display(), strings.Join(others, ", "), r.display())
			o.Edit = &resource.PlatformEdit{Platform: r.name, Changers: others}
			// invoking markPlatformEdit to note the distribution's writers for normalize, its defined in provenance.go
			markPlatformEdit(o, r.manager)
		}
		return nil
	}
	ev["managedFields"] = strings.Join(w, ",")
	return ev
}

// chart tells if o is one of the HelmCharts the distribution's own Addons create, in kube-system, as it wrote it
// thats the chart's objectset annotations naming the Addon that ships it, and only the distribution's deploy controller and helm-controller writing it
// a HelmChart of yours has no Addon named, or another writer, like kubectl, so it stays yours even when its named like one of the distribution's
func (r rancherDist) chart(o *resource.Object) bool {
	gvk := o.GroupVersionKind()
	ann := o.GetAnnotations()
	addon := r.charts[o.GetName()]
	// checking if its a HelmChart the distribution ships, by kind, namespace and name
	if gvk.Group != "helm.cattle.io" || gvk.Kind != "HelmChart" || o.GetNamespace() != "kube-system" || addon == "" {
		return false
	}
	// checking if the distribution's own Addon applied it, if not its a chart of yours
	if ann[objectsetOwnerGVK] != k3sAddonGVK || ann[objectsetOwnerNS] != "kube-system" || ann[objectsetOwnerName] != addon {
		return false
	}
	w := writers(o)
	// hasPrefix tells if one of the writers starts with p
	hasPrefix := func(p string) bool {
		return slices.ContainsFunc(w, func(m string) bool { return strings.HasPrefix(m, p) })
	}
	// checking if the deploy controller applied it, helm-controller took it up, and no one else wrote it
	return hasPrefix("deploy@") && hasPrefix("helm-controller@") && !slices.ContainsFunc(w, func(m string) bool { return !r.manager(m) })
}

// rancherRelease is a Helm release helm-controller installed for one of a distribution's own charts
type rancherRelease struct {
	// the distribution that ships the chart
	dist rancherDist
	// the chart's name
	chart string
}

// k3sReleases takes the collected objects and the platform classification and gives back the Helm releases helm-controller installed for k3s's or RKE2's own charts, as namespace/release
// helm-controller names the release after the HelmChart and installs it in the chart's targetNamespace, or the chart's own namespace without one
// its empty on a cluster not classified as k3s or RKE2
func k3sReleases(objs []*resource.Object, cls *platform.Classification) map[string]rancherRelease {
	out := map[string]rancherRelease{}
	// going over k3s and RKE2 for the one the cluster is
	for _, r := range rancherDists {
		// invoking on and checking if the distribution's rules apply on the cluster, if not its charts arent looked for, its defined above
		if !r.on(cls) {
			continue
		}
		// going over the objects for its own HelmCharts
		for _, o := range objs {
			// invoking chart and checking if its one of the distribution's own charts, its defined above
			if !r.chart(o) {
				continue
			}
			ns, _, _ := unstructured.NestedString(o.Object, "spec", "targetNamespace")
			// checking if the chart names no target namespace, if so helm-controller installs it in the chart's own
			if ns == "" {
				ns = o.GetNamespace()
			}
			out[ns+"/"+o.GetName()] = rancherRelease{dist: r, chart: o.GetName()}
		}
	}
	return out
}

// k3sRelease takes o, the provenance its markers gave and the distribution's own releases from k3sReleases, and gives back k3s's or RKE2's provenance for an object of one of those releases, or p as it was
// helm-controller installs the distribution's charts with Helm, so their objects carry Helm's release annotations like a `helm install` of yours, and the Helm rule would take them
// a new cluster of the distribution installs them itself, so theyre the platform's, this is the one case k3s and RKE2 come before the Helm rule
// an object of the release someone else wrote since is exported to keep the change, with a PLATFORM_OBJECT_CHANGED finding
func k3sRelease(o *resource.Object, p *snapshotv1alpha1.Provenance, releases map[string]rancherRelease) *snapshotv1alpha1.Provenance {
	// checking if the Helm rule took the object, if not its left as it is
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_HELM {
		return p
	}
	rel, ok := releases[p.GetManager()]
	// checking if its release is one helm-controller installed for the distribution's own chart, if not its a release of yours
	if !ok {
		return p
	}
	r := rel.dist
	w := writers(o)
	// the writers besides Helm, which helm-controller runs to install the chart, and the distribution's own
	others := slices.DeleteFunc(slices.Clone(w), func(m string) bool { return m == "helm" || r.manager(m) })
	// checking if anyone else wrote it, if so its exported with a finding saying the distribution's object was changed, invoking AddFinding, its defined in pkg/resource/resource.go
	if len(others) > 0 {
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
			"was installed by %s's %s chart and changed since by %s, so it is exported to keep the change; a new %s cluster installs its own",
			r.display(), rel.chart, strings.Join(others, ", "), r.display())
		return p
	}
	return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: r.name, Evidence: map[string]string{
		helmReleaseName: p.GetEvidence()[helmReleaseName], "helmChart": "kube-system/" + rel.chart, objectsetOwnerName: r.charts[rel.chart], "managedFields": strings.Join(w, ","),
	}}
}

// K3sChartJobs takes the collected objects and gives back the uids of the install Jobs helm-controller runs for k3s's or RKE2's own charts, as the distribution wrote them
// helm-controller keeps each finished Job as the record of the install and replaces it when the chart changes, so the Job isnt one to clean up, pkg/hygiene leaves them out
// a Job is the distribution's when its objectset annotations and its owner reference name one of its own charts, see chart, and only its managers wrote it
func K3sChartJobs(objs []*resource.Object) map[types.UID]bool {
	out := map[types.UID]bool{}
	// going over k3s and RKE2, a chart's markers name only one of them
	for _, r := range rancherDists {
		charts := map[types.UID]string{}
		// going over the objects for the distribution's own HelmCharts, by uid
		for _, o := range objs {
			// invoking chart and checking if its one of the distribution's own charts, its defined above
			if r.chart(o) {
				charts[o.GetUID()] = o.GetName()
			}
		}
		// going over the Jobs in kube-system for those of its charts
		for _, o := range objs {
			gvk, ann := o.GroupVersionKind(), o.GetAnnotations()
			// checking if its a Job helm-controller applied for a chart in kube-system, if not its no install Job of the distribution's
			if gvk.Group != "batch" || gvk.Kind != "Job" || o.GetNamespace() != "kube-system" ||
				ann[objectsetOwnerGVK] != k3sHelmChartGVK || ann[objectsetOwnerNS] != "kube-system" {
				continue
			}
			w := writers(o)
			// checking if anyone but the distribution wrote it, if so its no longer only its
			if len(w) == 0 || slices.ContainsFunc(w, func(m string) bool { return !r.manager(m) }) {
				continue
			}
			// checking if its owner reference names one of the distribution's charts, the one its annotations name
			for _, ref := range o.GetOwnerReferences() {
				if ref.Kind == "HelmChart" && strings.HasPrefix(ref.APIVersion, "helm.cattle.io/") && charts[ref.UID] != "" && charts[ref.UID] == ann[objectsetOwnerName] {
					out[o.GetUID()] = true
				}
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
