// tests RESTORE.md on a Rancher Desktop source, the step for the kinds its cert-manager and spin operator install with Wasm on

package kustomize

import (
	"fmt"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// desktopSnapshot builds a snapshot of Rancher Desktop's k3s with Wasm on, the CRDs its cert-manager and spin operator Addons apply, and the resources given
// crdVersion is the version label on cert-manager's CRDs and releases tells if the snapshot has the charts' release objects, which name their chart versions
func desktopSnapshot(crdVersion string, releases bool, rs ...*snapshotv1alpha1.Resource) *snapshotv1alpha1.Snapshot {
	desktop := func(ev map[string]string) *snapshotv1alpha1.Provenance {
		return &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "rancher-desktop", Evidence: ev}
	}
	// crd builds one of the CRDs an Addon of Rancher Desktop's applies
	crd := func(addon, group, kind, plural, labels string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: plural + "." + group,
			Provenance: desktop(map[string]string{"objectset.rio.cattle.io/owner-name": addon}),
			ManifestJson: fmt.Sprintf(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"%s.%s","labels":{%s}},"spec":{"group":"%s","names":{"kind":"%s","plural":"%s"}}}`,
				plural, group, labels, group, kind, plural)}
	}
	cmLabels := ""
	// checking if cert-manager's CRDs carry their version label
	if crdVersion != "" {
		cmLabels = `"app.kubernetes.io/version":"` + crdVersion + `"`
	}
	all := []*snapshotv1alpha1.Resource{
		crd("z110-cert-manager", "cert-manager.io", "Certificate", "certificates", cmLabels), crd("z110-cert-manager", "cert-manager.io", "Issuer", "issuers", cmLabels),
		crd("z120-spin-operator", "core.spinkube.dev", "SpinApp", "spinapps", ""),
	}
	// checking if the snapshot has the charts' releases, if so their Deployments are added with the helm.sh/chart label
	if releases {
		// deployment builds a Deployment of the release helm-controller installed for one of Rancher Desktop's charts
		deployment := func(chart, label string) *snapshotv1alpha1.Resource {
			return &snapshotv1alpha1.Resource{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: chart, Name: chart,
				Provenance:   desktop(map[string]string{"helmChart": "kube-system/" + chart}),
				ManifestJson: fmt.Sprintf(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"%s","namespace":"%s","labels":{"helm.sh/chart":"%s"}}}`, chart, chart, label)}
		}
		all = append(all, deployment("cert-manager", "cert-manager-v1.22.0"), deployment("spin-operator", "spin-operator-0.6.1"))
	}
	return &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "shop", Classification: platform.Decide(append(platform.FromKubeconfig(platform.Kubeconfig{Context: "rancher-desktop"}),
			platform.FromServer("v1.36.4+k3s1", nil)...)).Proto()},
		Producer:  &snapshotv1alpha1.Producer{Version: "test"},
		Resources: append(all, rs...),
	}
}

// check that RESTORE.md says another cluster needs cert-manager, and the spin operator for SpinApps, before the export's objects of the kinds Rancher Desktop's charts install, with the versions it used
func TestRancherDesktopKinds(t *testing.T) {
	certificate := func() *snapshotv1alpha1.Resource { return userCR("cert-manager.io/v1", "Certificate", "web") }
	issuer := func() *snapshotv1alpha1.Resource { return userCR("cert-manager.io/v1", "Issuer", "shop-ca") }
	spinApp := func() *snapshotv1alpha1.Resource { return userCR("core.spinkube.dev/v1alpha1", "SpinApp", "checkout") }
	const spinDownload = "https://github.com/spinframework/spin-operator/releases/download/v0.6.1/"
	cases := []struct {
		name      string
		s         *snapshotv1alpha1.Snapshot
		want, not []string
	}{
		{"cert-manager's kinds and its version", desktopSnapshot("v1.22.0", true, certificate(), issuer()), []string{
			"## 3. Rancher Desktop's additions", "| `cert-manager.io` | `Certificate`, `Issuer` |", "with Wasm on (cert-manager). Rancher Desktop with Wasm on serves them.",
			"**On any other cluster, install cert-manager first.**", "Rancher Desktop used cert-manager v1.22.0.",
			`helm --kube-context "$DST" install cert-manager oci://quay.io/jetstack/charts/cert-manager -n cert-manager --create-namespace --set crds.enabled=true --version v1.22.0`,
			"**If the new cluster is k3s too, or has cert-manager**", "These objects are in the k3s set only",
		}, []string{"spin", "Traefik"}},
		{"a SpinApp needs the spin operator and cert-manager", desktopSnapshot("v1.22.0", true, spinApp()), []string{
			"| `core.spinkube.dev` | `SpinApp` |", "**On any other cluster, install cert-manager and the spin operator first.**",
			"The spin operator's webhook gets its certificate from cert-manager.", "Rancher Desktop used\nversion 0.6.1.",
			`kubectl --context "$DST" apply -f ` + spinDownload + "spin-operator.crds.yaml",
			`kubectl --context "$DST" apply -f ` + spinDownload + "spin-operator.shim-executor.yaml",
			`helm --kube-context "$DST" install spin-operator oci://ghcr.io/spinframework/charts/spin-operator -n spin-operator --create-namespace --wait --version 0.6.1`,
			"[installing with Helm](https://www.spinkube.dev/docs/install/installing-with-helm/)",
			"**If the new cluster is k3s too, or has cert-manager and the spin operator**",
		}, []string{"cert-manager.io`"}},
		{"versions from cert-manager's CRDs only", desktopSnapshot("v1.22.0", false, certificate(), spinApp()), []string{
			"Rancher Desktop used cert-manager v1.22.0.", "--set crds.enabled=true --version v1.22.0",
			"The snapshot doesn't show\nwhich version Rancher Desktop used.",
			"https://github.com/spinframework/spin-operator/releases/latest/download/spin-operator.crds.yaml",
			"-n spin-operator --create-namespace --wait\n",
		}, []string{"--version 0.6.1"}},
		{"no versions in the snapshot", desktopSnapshot("", false, issuer()), []string{
			"The snapshot doesn't show which cert-manager version Rancher Desktop\nused.", "--set crds.enabled=true\n```",
		}, []string{"--version"}},
		{"cert-manager older than v1.15", desktopSnapshot("v1.14.4", false, issuer()), []string{
			"Its chart installs the same\nCRDs with `installCRDs=true`.", "--set installCRDs=true --version v1.14.4",
		}, []string{"crds.enabled"}},
		{"none of their kinds", desktopSnapshot("v1.22.0", true, userCR("v1", "ConfigMap", "cfg")), nil, []string{"Rancher Desktop's additions", "cert-manager"}},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		// invoking Emit to write the export, its defined in kustomize.go
		if err := (Emitter{}).Emit(tc.s, dir); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		md := readFile(t, ClusterDir(dir, "shop"), "RESTORE.md")
		// checking if a line is missing
		for _, w := range tc.want {
			if !strings.Contains(md, w) {
				t.Errorf("%s: RESTORE.md lacks %q:\n%s", tc.name, w, md)
			}
		}
		// checking if a line is there that shouldnt be
		for _, w := range tc.not {
			if strings.Contains(md, w) {
				t.Errorf("%s: RESTORE.md has %q:\n%s", tc.name, w, md)
			}
		}
	}
}

// check that a cert-manager you installed yourself on k3s, its CRDs yours, gets no Rancher Desktop step
func TestRancherDesktopKindsOwnCertManager(t *testing.T) {
	s := desktopSnapshot("", false, userCR("cert-manager.io/v1", "Certificate", "web"))
	// making the CRDs yours, as helm install cert-manager leaves them
	for _, r := range s.Resources {
		r.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_HELM, Manager: "cert-manager/cert-manager"}
	}
	dir := t.TempDir()
	// invoking Emit to write the export, its defined in kustomize.go
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	// checking if the step is there
	if md := readFile(t, ClusterDir(dir, "shop"), "RESTORE.md"); strings.Contains(md, "Rancher Desktop's additions") {
		t.Errorf("RESTORE.md has the Rancher Desktop step for your own cert-manager:\n%s", md)
	}
}

// desktopRuntimeClass builds a RuntimeClass of Rancher Desktop's runtimes Addon, named and handled as its shim
func desktopRuntimeClass(name string) *snapshotv1alpha1.Resource {
	return &snapshotv1alpha1.Resource{ApiVersion: "node.k8s.io/v1", Kind: "RuntimeClass", Name: name,
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "rancher-desktop", Evidence: map[string]string{"objectset.rio.cattle.io/owner-name": "z100-runtimes"}},
		ManifestJson: fmt.Sprintf(`{"apiVersion":"node.k8s.io/v1","kind":"RuntimeClass","metadata":{"name":"%s"},"handler":"%s"}`, name, name)}
}

// desktopWorkload builds a workload of yours in shop whose Pod spec is at the path given, as JSON around a spec that names the RuntimeClass
func desktopWorkload(apiVersion, kind, name, wrap, class string) *snapshotv1alpha1.Resource {
	spec := fmt.Sprintf(`{"runtimeClassName":"%s","containers":[{"name":"c","image":"ghcr.io/acme/shop:1"}]}`, class)
	return &snapshotv1alpha1.Resource{ApiVersion: apiVersion, Kind: kind, Namespace: "shop", Name: name, Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		ManifestJson: fmt.Sprintf(`{"apiVersion":"%s","kind":"%s","metadata":{"name":"%s","namespace":"shop"},"spec":%s}`, apiVersion, kind, name, fmt.Sprintf(wrap, spec))}
}

// check that RESTORE.md says another cluster lacks Rancher Desktop's RuntimeClasses the export's workloads run with, and gives them with the same names and handlers
func TestRancherDesktopRuntimeClasses(t *testing.T) {
	deployment := desktopWorkload("apps/v1", "Deployment", "checkout", `{"template":{"spec":%s}}`, "spin")
	cronJob := desktopWorkload("batch/v1", "CronJob", "report", `{"jobTemplate":{"spec":{"template":{"spec":%s}}}}`, "wasmedge")
	pod := desktopWorkload("v1", "Pod", "sandbox", `%s`, "gvisor")
	cases := []struct {
		name      string
		s         *snapshotv1alpha1.Snapshot
		want, not []string
	}{
		{"spin and wasmedge in use", desktopSnapshot("", false, desktopRuntimeClass("spin"), desktopRuntimeClass("wasmedge"), desktopRuntimeClass("lunatic"), deployment, cronJob, pod), []string{
			"## 3. Rancher Desktop's additions", "Workloads in the export run with 2 RuntimeClasses that Rancher Desktop",
			"| `spin` | `spin` | Deployment `shop/checkout` |", "| `wasmedge` | `wasmedge` | CronJob `shop/report` |",
			"kubectl --context \"$DST\" apply -f - <<'EOF'\napiVersion: node.k8s.io/v1\nkind: RuntimeClass\nmetadata:\n  name: spin\nhandler: spin\n---\n",
			"It names its own class `wasmtime-spin-v2`,\nwith the same `spin` handler.",
		}, []string{"lunatic", "gvisor", "cert-manager"}},
		{"wasmedge only", desktopSnapshot("", false, desktopRuntimeClass("wasmedge"), cronJob), []string{
			"run with 1 RuntimeClass that", "  name: wasmedge\nhandler: wasmedge\nEOF",
		}, []string{"wasmtime-spin-v2"}},
		{"a class of Rancher Desktop's no workload uses", desktopSnapshot("", false, desktopRuntimeClass("spin"), pod), nil, []string{"Rancher Desktop's additions"}},
		{"with a SpinApp too", desktopSnapshot("", false, desktopRuntimeClass("spin"), deployment, userCR("core.spinkube.dev/v1alpha1", "SpinApp", "cart")), []string{
			"| `core.spinkube.dev` | `SpinApp` |", "| `spin` | `spin` | Deployment `shop/checkout` |",
		}, nil},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		// invoking Emit to write the export, its defined in kustomize.go
		if err := (Emitter{}).Emit(tc.s, dir); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		md := readFile(t, ClusterDir(dir, "shop"), "RESTORE.md")
		// checking if a line is missing
		for _, w := range tc.want {
			if !strings.Contains(md, w) {
				t.Errorf("%s: RESTORE.md lacks %q:\n%s", tc.name, w, md)
			}
		}
		// checking if a line is there that shouldnt be
		for _, w := range tc.not {
			if strings.Contains(md, w) {
				t.Errorf("%s: RESTORE.md has %q:\n%s", tc.name, w, md)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
