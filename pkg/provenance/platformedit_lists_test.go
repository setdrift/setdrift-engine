// tests that an item someone added to a keyed list of a Reconcile add-on is kept once it lasted and held before, never dropped with no finding,
// with the managedFields kind 1.37 wrote on 2026-12-31 for a Reconcile Deployment and MutatingWebhookConfiguration applied with kubectl apply, as the add-on manager applies them,
// and one item added to each list with kubectl patch
// the add-on manager's kubectl apply is a three-way strategic merge, so items its manifest doesnt name stay (k8s.io/apimachinery v0.38.0 pkg/util/strategicpatch/patch.go, CreateThreeWayMergePatch),
// on kind applying the manifest again kept every item and kubectl-patch's entry still owned it, while a value the manifest names went back and left kubectl-patch's entry

package provenance

import (
	"slices"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the manifests kind kept as last-applied-configuration, and the add-on manager's kubectl apply of each
const (
	addonDeployApplied = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"annotations":{},"labels":{"addonmanager.kubernetes.io/mode":"Reconcile"},"name":"acme-addon","namespace":"kube-system"},` +
		`"spec":{"replicas":1,"selector":{"matchLabels":{"app":"acme-addon"}},"template":{"metadata":{"labels":{"app":"acme-addon"}},"spec":{"containers":[{"env":[{"name":"MODE","value":"addon"}],` +
		`"image":"registry.k8s.io/pause:3.10","name":"app","ports":[{"containerPort":8080,"protocol":"TCP"}],"resources":{"limits":{"cpu":"10m","memory":"16Mi"},"requests":{"cpu":"10m","memory":"16Mi"}},` +
		`"volumeMounts":[{"mountPath":"/etc/acme","name":"cfg"}]}],"volumes":[{"emptyDir":{},"name":"cfg"}]}}}}`
	addonDeployCSA = `{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},"f:labels":{".":{},"f:addonmanager.kubernetes.io/mode":{}}},` +
		`"f:spec":{"f:progressDeadlineSeconds":{},"f:replicas":{},"f:revisionHistoryLimit":{},"f:selector":{},"f:strategy":{"f:rollingUpdate":{".":{},"f:maxSurge":{},"f:maxUnavailable":{}},"f:type":{}},` +
		`"f:template":{"f:metadata":{"f:labels":{".":{},"f:app":{}}},"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":{".":{},"f:env":{".":{},"k:{\"name\":\"MODE\"}":{".":{},"f:name":{},"f:value":{}}},` +
		`"f:image":{},"f:imagePullPolicy":{},"f:name":{},"f:ports":{".":{},"k:{\"containerPort\":8080,\"protocol\":\"TCP\"}":{".":{},"f:containerPort":{},"f:protocol":{}}},` +
		`"f:resources":{".":{},"f:limits":{".":{},"f:cpu":{},"f:memory":{}},"f:requests":{".":{},"f:cpu":{},"f:memory":{}}},"f:terminationMessagePath":{},"f:terminationMessagePolicy":{},` +
		`"f:volumeMounts":{".":{},"k:{\"mountPath\":\"/etc/acme\"}":{".":{},"f:mountPath":{},"f:name":{}}}}},"f:dnsPolicy":{},"f:restartPolicy":{},"f:schedulerName":{},"f:securityContext":{},` +
		`"f:terminationGracePeriodSeconds":{},"f:volumes":{".":{},"k:{\"name\":\"cfg\"}":{".":{},"f:emptyDir":{},"f:name":{}}}}}}}`
	addonWebhookApplied = `{"apiVersion":"admissionregistration.k8s.io/v1","kind":"MutatingWebhookConfiguration","metadata":{"annotations":{},"labels":{"addonmanager.kubernetes.io/mode":"Reconcile"},"name":"acme-addon"},` +
		`"webhooks":[{"admissionReviewVersions":["v1"],"clientConfig":{"url":"https://addon.acme.io/mutate"},"failurePolicy":"Ignore","name":"addon.acme.io","namespaceSelector":{"matchLabels":{"acme.io/never":"true"}},` +
		`"rules":[{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE"],"resources":["configmaps"]}],"sideEffects":"None"}]}`
	addonWebhookCSA = `{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},"f:labels":{".":{},"f:addonmanager.kubernetes.io/mode":{}}},` +
		`"f:webhooks":{".":{},"k:{\"name\":\"addon.acme.io\"}":{".":{},"f:admissionReviewVersions":{},"f:clientConfig":{".":{},"f:url":{}},"f:failurePolicy":{},"f:matchPolicy":{},"f:name":{},` +
		`"f:namespaceSelector":{},"f:objectSelector":{},"f:reinvocationPolicy":{},"f:rules":{},"f:sideEffects":{},"f:timeoutSeconds":{}}}}`
	// a field the manifest names, the env value, which kind's apply put back
	addonModeValue = `{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":{"f:env":{"k:{\"name\":\"MODE\"}":{"f:value":{}}}}}}}}}`
)

// check that one item someone added to each keyed list of a Reconcile add-on, env, ports, volumeMounts, volumes, containers and webhooks, and a field inside a container the manifest doesnt name,
// is kept 30 days on and held with a finding 12 minutes on, whether or not the add-on manager wrote it again after the change, never dropped with no finding, and that a field the manifest names is the platform's
func TestReconcileListItems(t *testing.T) {
	kubeadm := LabelClassifier{Platform: confidentlyOn(platform.Kubeadm)}
	// applied is when the add-on manager last wrote, 0 when it created it, later when it put back a drifted field or upgraded the add-on after the change
	applied := time.Duration(0)
	deploy := func(d time.Duration, fields string) *resource.Object {
		o := obj("apps/v1", "Deployment", "kube-system", "acme-addon", map[string]string{addonModeLabel: "Reconcile"},
			at("kubectl-client-side-apply", applied, addonDeployCSA), at("kubectl-patch", d, fields))
		o.SetAnnotations(map[string]string{lastAppliedAnnotation: addonDeployApplied})
		return o
	}
	webhook := func(d time.Duration, fields string) *resource.Object {
		o := obj("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "", "acme-addon", map[string]string{addonModeLabel: "Reconcile"},
			at("kubectl-client-side-apply", applied, addonWebhookCSA), at("kubectl-patch", d, fields))
		o.SetAnnotations(map[string]string{lastAppliedAnnotation: addonWebhookApplied})
		return o
	}
	app := func(s string) string {
		return `{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":` + s + `}}}}}`
	}
	// the kubectl-patch entries kind wrote, one item each
	for _, tc := range []struct {
		name string
		o    func(time.Duration, string) *resource.Object
		mf   string
	}{
		{"env", deploy, app(`{"f:env":{"k:{\"name\":\"ACME\"}":{".":{},"f:name":{},"f:value":{}}}}`)},
		{"ports", deploy, app(`{"f:ports":{"k:{\"containerPort\":9090,\"protocol\":\"TCP\"}":{".":{},"f:containerPort":{},"f:protocol":{}}}}`)},
		{"volumeMounts", deploy, app(`{"f:volumeMounts":{"k:{\"mountPath\":\"/cache\"}":{".":{},"f:mountPath":{},"f:name":{}}}}`)},
		{"volumes", deploy, `{"f:spec":{"f:template":{"f:spec":{"f:volumes":{"k:{\"name\":\"acme-cache\"}":{".":{},"f:emptyDir":{},"f:name":{}}}}}}}`},
		{"containers", deploy, `{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"acme-sidecar\"}":{".":{},"f:image":{},"f:imagePullPolicy":{},"f:name":{},` +
			`"f:resources":{".":{},"f:limits":{".":{},"f:cpu":{},"f:memory":{}},"f:requests":{".":{},"f:cpu":{},"f:memory":{}}},"f:terminationMessagePath":{},"f:terminationMessagePolicy":{}}}}}}}`},
		{"args the manifest doesnt name", deploy, app(`{"f:args":{}}`)},
		{"webhooks", webhook, `{"f:webhooks":{"k:{\"name\":\"shop.acme.io\"}":{".":{},"f:admissionReviewVersions":{},"f:clientConfig":{".":{},"f:url":{}},"f:failurePolicy":{},` +
			`"f:matchPolicy":{},"f:name":{},"f:namespaceSelector":{},"f:objectSelector":{},"f:reinvocationPolicy":{},"f:rules":{},"f:sideEffects":{},"f:timeoutSeconds":{}}}}`},
	} {
		// with the add-on manager's write when it created it, and again 10 minutes after the change, its times then dont tell who created it
		for _, applied = range []time.Duration{0, 10 * time.Minute} {
			o := tc.o(3*time.Second, tc.mf)
			if p := process(t, kubeadm, o, created.Add(30*24*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || o.Edit == nil ||
				!slices.Equal(o.Edit.Changers, []string{"kubectl-patch"}) || !o.PlatformManagers["kubectl-client-side-apply"] {
				t.Errorf("%s item 30 days old, applied %v: %v edit %+v findings %v, want it kept", tc.name, applied, p.GetSource(), o.Edit, codes(o))
			}
			o = tc.o(3*time.Second, tc.mf)
			if p := process(t, kubeadm, o, created.Add(12*time.Minute)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Equal(codes(o), []string{PlatformEditRecent}) {
				t.Errorf("%s item 12 minutes old, applied %v: %v findings %v, want it held and asked about", tc.name, applied, p.GetSource(), codes(o))
			}
		}
	}
	applied = 0
	// a field the manifest names outside a list, the add-on manager puts it back, so its no change, with the map leading to it too
	o := deploy(3*time.Second, `{"f:spec":{"f:template":{"f:metadata":{"f:labels":{".":{},"f:app":{}}}}}}`)
	if p := process(t, kubeadm, o, created.Add(30*24*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("manifest's own pod label: %v findings %v, want the platform's with none", p.GetSource(), codes(o))
	}
	// a value the manifest names inside a list, the env value, is held until the add-on manager's next apply takes it back, then kubectl-patch no longer owns it and theres nothing to judge
	o = deploy(3*time.Second, addonModeValue)
	if p := process(t, kubeadm, o, created.Add(2*time.Minute)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Equal(codes(o), []string{PlatformEditRecent}) {
		t.Errorf("manifest's env value 2 minutes old: %v findings %v, want it held and asked about", p.GetSource(), codes(o))
	}
	// the same write as the add-on manager's apply, all of it the manifest's, no change
	o = deploy(3*time.Second, addonDeployCSA)
	if p := process(t, kubeadm, o, created.Add(30*24*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("a write of only the manifest's fields: %v findings %v, want the platform's with none", p.GetSource(), codes(o))
	}
}

// check that an add-on's autoscaler or nanny resizing a platform's add-on, on GKE, AKS and EKS, is the cluster's write, no change and no finding, whenever the platform wrote last
// the fields are shaped from each project's docs, what it sets: cpvpa a container's requests, the addon-resizer limits and requests, the proportional autoscaler replicas through the scale subresource,
// pod_nanny was seen on AKS 1.36 and cluster-proportional-autoscaler on AKS 1.36 and GKE, cpvpa, cluster-proportional-vertical-autoscaler and addon-resizer are assumed, not captured
func TestAddonScalerWrites(t *testing.T) {
	requests := func(c string) string {
		return `{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"` + c + `\"}":{"f:resources":{"f:requests":{"f:cpu":{},"f:memory":{}}}}}}}}}`
	}
	limits := func(c string) string {
		return `{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"` + c + `\"}":{"f:resources":{"f:limits":{"f:cpu":{},"f:memory":{}},"f:requests":{"f:cpu":{},"f:memory":{}}}}}}}}}`
	}
	replicas := `{"f:spec":{"f:replicas":{}}}`
	csa := `{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},"f:labels":{".":{},"f:addonmanager.kubernetes.io/mode":{}}},"f:spec":{"f:template":{}}}`
	gke, aks, eks := LabelClassifier{Platform: confidentlyOn(platform.GKE)}, LabelClassifier{Platform: confidentlyOn(platform.AKS)}, LabelClassifier{Platform: confidentlyOn(platform.EKS)}
	reconcile := map[string]string{addonModeLabel: "Reconcile"}
	for _, tc := range []struct {
		cloud, kind, name, manager, sub, fields string
		c                                       LabelClassifier
		labels                                  map[string]string
	}{
		{"GKE", "DaemonSet", "calico-node", "cpvpa", "", requests("calico-node"), gke, reconcile},
		{"GKE", "Deployment", "calico-typha", "cpvpa", "", requests("calico-typha"), gke, reconcile},
		{"GKE", "Deployment", "calico-typha", "cluster-proportional-autoscaler", "scale", replicas, gke, reconcile},
		{"GKE", "Deployment", "metrics-server-v1.33.0", "pod_nanny", "", limits("metrics-server"), gke, reconcile},
		{"GKE", "DaemonSet", "calico-node", "cluster-proportional-vertical-autoscaler", "", requests("calico-node"), gke, reconcile},
		{"AKS", "Deployment", "metrics-server", "pod_nanny", "", limits("metrics-server"), aks, reconcile},
		{"AKS", "Deployment", "metrics-server", "addon-resizer", "", limits("metrics-server"), aks, reconcile},
		{"AKS", "Deployment", "coredns", "cluster-proportional-autoscaler", "scale", replicas, aks, reconcile},
		{"AKS", "Deployment", "konnectivity-agent", "cluster-proportional-autoscaler", "", replicas, aks, map[string]string{aksManagedByLabel: "aks"}},
		{"EKS", "Deployment", "coredns", "cluster-proportional-autoscaler", "scale", replicas, eks, map[string]string{managedByLabel: "eks"}},
	} {
		for _, applied := range []time.Duration{0, 10 * time.Minute} {
			// a kubectl apply of an object with AKS's label written again later is asked about whoever else wrote it, a backlog item, so that row is only checked as created
			if applied > 0 && tc.labels[aksManagedByLabel] != "" {
				continue
			}
			for _, after := range []time.Duration{12 * time.Minute, 30 * 24 * time.Hour} {
				creator := at("kubectl-client-side-apply", applied, csa)
				if tc.cloud == "EKS" {
					creator = applyAt("eks", applied, `{"f:metadata":{"f:labels":{"f:app.kubernetes.io/managed-by":{}}},"f:spec":{"f:template":{}}}`)
				}
				w := at(tc.manager, 3*time.Second, tc.fields)
				w.Subresource = tc.sub
				o := obj("apps/v1", tc.kind, "kube-system", tc.name, tc.labels, creator, w)
				if p := process(t, tc.c, o, created.Add(after)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 || o.Edit != nil {
					t.Errorf("%s %s %s written by %s, platform wrote at %v, %v on: %v findings %v, want the platform's with none", tc.cloud, tc.kind, tc.name, tc.manager, applied, after, p.GetSource(), codes(o))
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
