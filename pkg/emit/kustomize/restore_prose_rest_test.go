// tests that the snapshot's values in RESTORE.md's tables and lists of names reach the prose only as code spans, the rest of what restore_prose_test.go checks

package kustomize

import (
	"strings"
	"testing"
	"unicode"

	"setdrift.io/setdrift-engine/pkg/lifecycle"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// hostileName is evil with a right-to-left override, which would reorder the text after it
const hostileName = evil + "\u202e"

// hostileField is hostileName as far as a sync's revision or directory can take it, one that reads as a URL is hidden as a credential could be in it
const hostileField = "x\n```\n``y`[x](acme.example)<img src=x>\x1b\u202e"

// checkHostile checks what checkSafe does, and that no control character is left in the prose or its code spans and no right-to-left override outside them
func checkHostile(t *testing.T, name, md string) {
	t.Helper()
	checkSafe(t, name, md)
	text, spans := proseParts(t, md)
	// checking if a control character other than a line break got into the prose or a code span
	if i := strings.IndexFunc(spans, func(r rune) bool { return r != '\n' && unicode.IsControl(r) }); i >= 0 {
		t.Errorf("%s: RESTORE.md's prose has control character %q", name, spans[i:i+1])
	}
	// checking if the override got into what markdown renders
	if strings.ContainsRune(text, '\u202e') {
		t.Errorf("%s: RESTORE.md's prose has a right-to-left override:\n%s", name, md)
	}
}

// emitFile writes the export of s and gives back the file at rel in the cluster's directory
func emitFile(t *testing.T, s *snapshotv1alpha1.Snapshot, rel string) string {
	t.Helper()
	dir := t.TempDir()
	// invoking Emit to write the export, its defined in kustomize.go
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	return readFile(t, ClusterDir(dir, s.GetCluster().GetName()), rel)
}

// check that a load balancer's and a finished Job's names, a sync's name and source, a Helm sync's chart, a platform sync's name, and the controllers that write a Secret reach RESTORE.md only as code spans
func TestRestoreTablesSafe(t *testing.T) {
	h := jsonInner(t, hostileName)
	job := &snapshotv1alpha1.Resource{ApiVersion: "batch/v1", Kind: "Job", Namespace: hostileName, Name: hostileName,
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		Findings:     []*snapshotv1alpha1.Finding{{Code: lifecycle.RanOnce, Message: "finished Job (Complete)"}},
		ManifestJson: `{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"` + h + `","namespace":"` + h + `"},"spec":{"template":{"spec":{"containers":[{"name":"c","image":"busybox"}]}}}}`}
	sync := &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: "shop", Name: hostileName,
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"` + h + `","namespace":"shop"},"spec":{"git":{"repo":"https://github.com/acme/shop","revision":"` + jsonInner(t, hostileField) + `","dir":"` + jsonInner(t, hostileField) + `"}}}`}
	helm := &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RepoSync", Namespace: "cart", Name: "helm",
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"RepoSync","metadata":{"name":"helm","namespace":"cart"},"spec":{"sourceType":"helm","helm":{"repo":"https://charts.acme.io","chart":"` + jsonInner(t, hostileField) + `"}}}`}
	fleet := &snapshotv1alpha1.Resource{ApiVersion: "configsync.gke.io/v1beta1", Kind: "RootSync", Namespace: "config-management-system", Name: hostileName,
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM},
		ManifestJson: `{"apiVersion":"configsync.gke.io/v1beta1","kind":"RootSync","metadata":{"name":"` + h + `","namespace":"config-management-system"},"spec":{"git":{"repo":"https://github.com/acme/shop"}}}`}
	secret := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "Secret", Namespace: "shop", Name: "web",
		ManifestJson: `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"web","namespace":"shop"},"type":"Opaque"}`,
		Redactions: []*snapshotv1alpha1.Redaction{{Path: "data.auth", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_GENERATED_VALUE, Controller: hostileName},
			{Path: "data.token", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE}}}
	generated := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "Secret", Namespace: "shop", Name: "web-key",
		ManifestJson: `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"web-key","namespace":"shop"},"type":"Opaque"}`,
		Redactions:   []*snapshotv1alpha1.Redaction{{Path: "data.key", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_GENERATED_VALUE, Controller: hostileName}}}
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer:  &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{job, sync, helm, fleet, secret, generated},
		Inventory: &snapshotv1alpha1.Inventory{LoadBalancers: []*snapshotv1alpha1.LoadBalancer{{Kind: "Service", Namespace: hostileName, Name: hostileName, Ips: []string{"10.0.0.1"}}}},
	}
	md := emitFile(t, s, "RESTORE.md")
	checkHostile(t, "tables", md)
	for _, w := range []string{
		"| Service " + codeCell(hostileName+"/"+hostileName) + " | `10.0.0.1` |",
		"| " + codeCell(hostileName+"/"+hostileName) + " | Complete |",
		"| RepoSync " + codeCell("shop/"+hostileName) + " | `https://github.com/acme/shop` | " + codeCell(hostileField) + " | " + codeCell(hostileField) + " |",
		"| RepoSync `cart/helm` | `https://charts.acme.io` chart " + codeCell(hostileField) + " |",
		"The platform created RootSync " + inlineCode("config-management-system/"+hostileName) + ", so it's not in this export.",
		", merge: " + inlineCode(hostileName) + " writes the other keys)",
		"- Secret `shop/web-key`, by " + inlineCode(hostileName) + "\n",
	} {
		// checking if a line is missing, so the value didnt reach the place under test
		if !strings.Contains(md, w) {
			t.Errorf("RESTORE.md lacks %q:\n%s", w, md)
		}
	}
}

// check that the AKS playbook's node pool, managed identity and its service accounts reach it only as code spans
func TestAKSNamesSafe(t *testing.T) {
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", KubernetesVersion: "1.31.2",
		NodePools:         []*snapshotv1alpha1.AksNodePool{{Name: hostileName, Mode: "User", OsType: "Linux", VmSize: "Standard_D4s_v5", Count: 3}},
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: hostileName, ResourceGroup: hostileName, ServiceAccounts: []string{hostileName, "shop/orders"}}}})
	md := emitFile(t, s, "platform/azure/aks/RESTORE.md")
	checkHostile(t, "aks", md)
	for _, w := range []string{
		"| Node pool " + codeCell(hostileName) + " | `User Linux Standard_D4s_v5, 3 nodes` |",
		"**" + inlineCode(hostileName) + "** (resource group " + inlineCode(hostileName) + "), used by " + inlineCode(hostileName) + ", `shop/orders`.",
	} {
		// checking if a line is missing, so the value didnt reach the place under test
		if !strings.Contains(md, w) {
			t.Errorf("AKS RESTORE.md lacks %q:\n%s", w, md)
		}
	}
}

// check that the GKE playbook's node pool, Google service account and the ServiceAccounts naming it reach it only as code spans
func TestGKENamesSafe(t *testing.T) {
	s := gkeSnapshot(&snapshotv1alpha1.GcpInventory{ProjectId: "example-project", ClusterName: "prod", Location: "us-central1", WorkloadPool: "example-project.svc.id.goog",
		NodePools:             []*snapshotv1alpha1.GkeNodePool{{Name: hostileName, MachineType: "e2-standard-4", Count: 2}},
		GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{{Email: hostileName, ServiceAccounts: []string{hostileName, "shop/orders"}}}})
	md := emitFile(t, s, "platform/gcp/gke/RESTORE.md")
	checkHostile(t, "gke", md)
	for _, w := range []string{
		"| Node pool " + codeCell(hostileName) + " | `e2-standard-4, 2 nodes per zone` |",
		"**" + inlineCode(hostileName) + "**, named by " + inlineCode(hostileName) + ", `shop/orders`.",
	} {
		// checking if a line is missing, so the value didnt reach the place under test
		if !strings.Contains(md, w) {
			t.Errorf("GKE RESTORE.md lacks %q:\n%s", w, md)
		}
	}
}

// check that each kind of Rancher Desktop's CRDs and a workload using one of its RuntimeClasses reach their tables only as code spans, and a k3s traefik-crd chart version that isnt one never reaches the prose
func TestPlatformKindsSafe(t *testing.T) {
	h := jsonInner(t, hostileName)
	crd := &snapshotv1alpha1.Resource{ApiVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "odd.cert-manager.io",
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "rancher-desktop",
			Evidence: map[string]string{"objectset.rio.cattle.io/owner-name": "z110-cert-manager"}},
		ManifestJson: `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"odd.cert-manager.io"},"spec":{"group":"cert-manager.io","names":{"kind":"` + h + `","plural":"odd"}}}`}
	odd := &snapshotv1alpha1.Resource{ApiVersion: "cert-manager.io/v1", Kind: hostileName, Namespace: "shop", Name: "web",
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		ManifestJson: `{"apiVersion":"cert-manager.io/v1","kind":"` + h + `","metadata":{"name":"web","namespace":"shop"}}`}
	md := emitRestore(t, desktopSnapshot("v1.16.1", false, crd, odd, userCR("cert-manager.io/v1", "Certificate", "web")))
	checkHostile(t, "rancher desktop kinds", md)
	kinds := sortedCopy([]string{"Certificate", hostileName})
	// checking if each kind reached the table as its own code span
	if w := "| `cert-manager.io` | " + codeCell(kinds[0]) + ", " + codeCell(kinds[1]) + " |"; !strings.Contains(md, w) {
		t.Errorf("RESTORE.md lacks %q:\n%s", w, md)
	}
	// the manifest takes the name JSON escaped, the resource as it is
	workload := desktopWorkload("apps/v1", "Deployment", h, `{"template":{"spec":%s}}`, "spin")
	workload.Name = hostileName
	md = emitRestore(t, desktopSnapshot("", false, desktopRuntimeClass("spin"), workload))
	checkHostile(t, "rancher desktop runtime classes", md)
	// checking if the workload reached the table as one code span
	if w := "| `spin` | `spin` | Deployment " + codeCell("shop/"+hostileName) + " |"; !strings.Contains(md, w) {
		t.Errorf("RESTORE.md lacks %q:\n%s", w, md)
	}
	chart := &snapshotv1alpha1.Resource{ApiVersion: "helm.cattle.io/v1", Kind: "HelmChart", Namespace: "kube-system", Name: "traefik-crd",
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "k3s"},
		ManifestJson: `{"apiVersion":"helm.cattle.io/v1","kind":"HelmChart","metadata":{"name":"traefik-crd","namespace":"kube-system"},"spec":{"version":"` + h + `"}}`}
	md = emitRestore(t, k3sSnapshot("", chart, userCR("traefik.io/v1alpha1", "Middleware", "strip-api")))
	checkHostile(t, "k3s chart version", md)
	// checking if the version was refused rather than printed
	if w := "The snapshot's traefik-crd chart version isn't a chart version"; !strings.Contains(md, w) || strings.Contains(md, "k3s used traefik-crd") {
		t.Errorf("RESTORE.md prints the chart version, or lacks %q:\n%s", w, md)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
