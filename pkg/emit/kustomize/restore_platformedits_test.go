// tests RESTORE.md's notes on changes to the platform's own objects, the change carried alone, an EKS add-on's object, the Istio add-on's mesh configuration, and the changes held back

package kustomize

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/normalize"
	"setdrift.io/setdrift-engine/pkg/provenance"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// edited builds a platform's object exported as its change, with the fields normalize named, and its field managers
func edited(kind, ns, name, manifest string, fields []string, managers ...string) *snapshotv1alpha1.Resource {
	r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: kind, Namespace: ns, Name: name, ManifestJson: manifest,
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		Findings:   []*snapshotv1alpha1.Finding{{Code: "PLATFORM_OBJECT_CHANGED"}, {Code: normalize.PlatformEditOnly, Names: fields}}}
	if kind == "DaemonSet" {
		r.ApiVersion = "apps/v1"
	}
	for _, m := range managers {
		r.FieldManagers = append(r.FieldManagers, &snapshotv1alpha1.FieldManager{Manager: m})
	}
	return r
}

// check that a built-in namespace's labels and an add-on's changed env are listed as changes to the platform's objects, with their fields and never their values,
// and that on EKS the add-on's object gets the steps to set it through the add-on's configuration values
func TestRestorePlatformEdits(t *testing.T) {
	ns := edited("Namespace", "", "default", `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"default","labels":{"istio-injection":"enabled"}}}`,
		[]string{"metadata.labels.istio-injection"}, "kube-apiserver", "kubectl-label")
	awsNode := edited("DaemonSet", "kube-system", "aws-node",
		`{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"aws-node","namespace":"kube-system"},"spec":{"template":{"spec":{"containers":[{"name":"aws-node","env":[{"name":"WARM_IP_TARGET","value":"5"}]}]}}}}`,
		[]string{"spec.template.spec.containers[aws-node].env[WARM_IP_TARGET].value"}, "eks", "kubectl-set")
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "shop", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{ns, awsNode},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "shop", Region: "us-east-2",
			Addons: []*snapshotv1alpha1.Addon{{Name: "vpc-cni", Version: "v1.20.0-eksbuild.1"}}}}}
	main := emitPlaybooks(t, s, "RESTORE.md")
	for _, want := range []string{
		"**Changes to the platform's own objects.** 2 objects that the platform makes in every cluster were changed on the source.",
		"- `Namespace default`: `metadata.labels.istio-injection`",
		"- `DaemonSet kube-system/aws-node`: `spec.template.spec.containers[aws-node].env[WARM_IP_TARGET].value`",
		"rerun with `--force-conflicts`",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("RESTORE.md misses %q:\n%s", want, main)
		}
	}
	eks := emitPlaybooks(t, s, "platform/aws/eks/RESTORE.md")
	for _, want := range []string{
		"**Changes to add-on objects.** EKS add-ons own 1 object",
		"- `DaemonSet kube-system/aws-node`: `spec.template.spec.containers[aws-node].env[WARM_IP_TARGET].value`",
		"The source's add-ons are `vpc-cni`.",
		"aws eks update-addon --region \"$REGION\" --cluster-name \"$DST_CLUSTER\" --addon-name '<add-on>' --configuration-values 'file://<add-on>-values.json' --resolve-conflicts PRESERVE",
	} {
		if !strings.Contains(eks, want) {
			t.Errorf("EKS RESTORE.md misses %q:\n%s", want, eks)
		}
	}
	// checking that neither playbook carries the value set, values can hold secrets
	if strings.Contains(main, `"5"`) || strings.Contains(eks, "WARM_IP_TARGET=5") || strings.Contains(eks, `: "5"`) {
		t.Errorf("a playbook carries the value")
	}
	// the namespace isnt an add-on's object, EKS didnt write it
	if strings.Contains(eks, "Namespace default") {
		t.Errorf("EKS RESTORE.md names the default namespace as an add-on's:\n%s", eks)
	}
}

// check that the Istio add-on's mesh configuration gets the note to rename it for the new cluster's revision, and another ConfigMap there doesnt
func TestRestoreIstioSharedConfigMap(t *testing.T) {
	got := restoreOf(t, "aks", configMap("aks-istio-system", "istio-shared-configmap-asm-1-24", ""), configMap("aks-istio-system", "acme-settings", ""))
	for _, want := range []string{
		"**ConfigMap `aks-istio-system/istio-shared-configmap-asm-1-24` is the Istio add-on's mesh configuration for revision `asm-1-24`.**",
		"if it isn't `asm-1-24`, change `metadata.name` in `namespaces/aks-istio-system/configmap/istio-shared-configmap-asm-1-24.yaml` to `istio-shared-configmap-<revision>`",
		`kubectl --context "$DST" -n aks-istio-system get deployments`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "acme-settings` is the Istio") {
		t.Errorf("another ConfigMap got the note:\n%s", got)
	}
}

// check that the changes held back are asked about, too recent ones and conflicts, by the object they're on
func TestRestoreHeldEdits(t *testing.T) {
	held := func(name, code, msg string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "kube-system", Name: name,
			ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"` + name + `","namespace":"kube-system"}}`,
			Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "kubeadm"},
			Findings:     []*snapshotv1alpha1.Finding{{Code: code, Message: msg}}}
	}
	// aws-auth is exported whole with a change of eksctl's that lasted and a recent one of acme-sync's
	whole := held("aws-auth", provenance.PlatformEditRecent, "was changed by eksctl long enough ago to keep, and by acme-sync more recently.")
	whole.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}
	whole.Findings = append(whole.Findings, &snapshotv1alpha1.Finding{Code: "PLATFORM_OBJECT_CHANGED", Message: "was created by EKS."})
	got := restoreOf(t, "kubeadm", held("kube-proxy", provenance.PlatformEditRecent, "was changed by acme-cron 5 minutes ago."),
		held("kube-dns", provenance.PlatformEditConflict, "was written by the platform 2 minutes ago."),
		held("coredns", provenance.PlatformEditUnknown, "is applied by AKS, as eno, and kubectl-edit changed fields it applied."), whole)
	for _, want := range []string{
		"**Changes too recent to keep yet.** The export left out a change to the platform's own objects made less than 1 hour before the snapshot",
		"- `ConfigMap kube-system/kube-proxy` was changed by acme-cron 5 minutes ago.",
		"**Changes the platform may be putting back.** On 1 object,",
		"- `ConfigMap kube-system/kube-dns` was written by the platform 2 minutes ago.",
		"**Changes SetDrift can't tell from the platform's own.** The export left out a change the cluster doesn't show as yours or the platform's.",
		"- `ConfigMap kube-system/coredns` is applied by AKS, as eno, and kubectl-edit changed fields it applied.",
		"**Exported whole with a recent change.** 1 object can't be split by who changed it, so it is exported",
		"- `ConfigMap kube-system/aws-auth` was changed by eksctl long enough ago to keep, and by acme-sync more recently.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md misses %q:\n%s", want, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
