// tests how export holds back objects that create cloud resources, what .setdrift-export records about NetworkPolicy enforcement, and exporting again over an export

package kustomize

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// typed takes an apiVersion, kind, namespace, name and extra JSON for the manifest, and builds a test resource of any api group with a minimal manifest
func typed(apiVersion, kind, ns, name, extra string) *snapshotv1alpha1.Resource {
	return &snapshotv1alpha1.Resource{
		ApiVersion: apiVersion, Kind: kind, Namespace: ns, Name: name,
		ManifestJson: `{"apiVersion":"` + apiVersion + `","kind":"` + kind + `","metadata":{"name":"` + name + `","namespace":"` + ns + `"}` + extra + `}`,
	}
}

// check that objects of operators that create cloud resources are held back in cloud-resources/, in no kustomization, with RESTORE.md moving each one controller by controller
func TestCloudResourcesHeldBack(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{
			resource("ConfigMap", "shop", "settings", false),
			typed("s3.services.k8s.aws/v1alpha1", "Bucket", "shop", "acme-orders", `,"spec":{"name":"acme-orders"}`),
			typed("storage.cnrm.cloud.google.com/v1beta1", "StorageBucket", "shop", "acme-media", ""),
			typed("s3.aws.upbound.io/v1beta1", "Bucket", "", "acme-logs", ""),
			// AKS's own groups under azure.com arent cloud resources
			typed("karpenter.azure.com/v1beta1", "AKSNodeClass", "", "default", ""),
			// nor are Config Connector's own install objects
			typed("core.cnrm.cloud.google.com/v1beta1", "ConfigConnector", "", "configconnector.core.cnrm.cloud.google.com", ""),
			typed("customize.core.cnrm.cloud.google.com/v1beta1", "ControllerResource", "", "cnrm-webhook-manager", ""),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	// checking each held-back object is under cloud-resources/, and the AKS and Config Connector install ones are in the export
	for _, f := range []string{
		"cloud-resources/README.md",
		"cloud-resources/namespaces/shop/bucket.s3.services.k8s.aws/acme-orders.yaml",
		"cloud-resources/namespaces/shop/storagebucket.storage.cnrm.cloud.google.com/acme-media.yaml",
		"cloud-resources/cluster-scoped/bucket.s3.aws.upbound.io/acme-logs.yaml",
		"cluster-scoped/aksnodeclass.karpenter.azure.com/default.yaml",
		"cluster-scoped/configconnector.core.cnrm.cloud.google.com/configconnector.core.cnrm.cloud.google.com.yaml",
		"cluster-scoped/controllerresource.customize.core.cnrm.cloud.google.com/cnrm-webhook-manager.yaml",
	} {
		// checking if the file is missing, if so it went somewhere else
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("expected %s: %v", f, err)
		}
	}
	// walking the export, checking no kustomization reaches them
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		// checking if the walk failed or its not a kustomization, if so its error goes back or the file is skipped
		if err != nil || d.Name() != "kustomization.yaml" {
			return err
		}
		b, _ := os.ReadFile(path)
		// checking if the kustomization names cloud-resources or a held-back object
		if strings.Contains(string(b), "cloud-resources") || strings.Contains(string(b), "acme-") {
			t.Errorf("%s reaches a held-back object:\n%s", path, b)
		}
		return nil
	})
	b, err := os.ReadFile(filepath.Join(root, "RESTORE.md"))
	if err != nil {
		t.Fatal(err)
	}
	restore := string(b)
	// checking RESTORE.md has each command that moves the objects
	for _, want := range []string{
		"Cloud resources",
		`kubectl --context "$SRC" -n shop annotate bucket.s3.services.k8s.aws/acme-orders services.k8s.aws/deletion-policy=retain --overwrite`,
		`kubectl --context "$SRC" -n shop delete bucket.s3.services.k8s.aws/acme-orders`,
		`kubectl annotate --local -f cloud-resources/namespaces/shop/bucket.s3.services.k8s.aws/acme-orders.yaml services.k8s.aws/adoption-policy=adopt -o yaml | kubectl --context "$DST" apply --server-side -f -`,
		`cnrm.cloud.google.com/deletion-policy=abandon --overwrite`,
		// Crossplane's retain is a spec field, set by a merge patch
		`kubectl --context "$SRC" patch bucket.s3.aws.upbound.io/acme-logs --type merge -p '{"spec":{"deletionPolicy":"Orphan"}}'`,
		"setdrift translate",
	} {
		// checking if the line is missing from RESTORE.md
		if !strings.Contains(restore, want) {
			t.Errorf("RESTORE.md is missing %q", want)
		}
	}
	readme, _ := os.ReadFile(filepath.Join(root, "README.md"))
	// checking if README.md doesnt say cloud-resources/ isnt applied
	if !strings.Contains(string(readme), "cloud-resources/ is not included") {
		t.Errorf("README.md doesn't say cloud-resources/ isn't applied:\n%s", readme)
	}
}

// check that ACK's AdoptedResource is held back with a step that says not to apply it, and no retain, delete or adopt commands, while the Bucket it made keeps its own
func TestAdoptedResourceNotMoved(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{
			typed("services.k8s.aws/v1alpha1", "AdoptedResource", "shop", "adopt-old-logs",
				`,"spec":{"aws":{"nameOrID":"acme-shop-old-logs"},"kubernetes":{"group":"s3.services.k8s.aws","kind":"Bucket","metadata":{"name":"acme-shop-old-logs"}}}`),
			typed("s3.services.k8s.aws/v1alpha1", "Bucket", "shop", "acme-shop-old-logs", `,"spec":{"name":"acme-shop-old-logs"}`),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	// checking the AdoptedResource is still held back
	if _, err := os.Stat(filepath.Join(root, "cloud-resources/namespaces/shop/adoptedresource.services.k8s.aws/adopt-old-logs.yaml")); err != nil {
		t.Error(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "RESTORE.md"))
	if err != nil {
		t.Fatal(err)
	}
	restore := string(b)
	// checking the step says not to apply it, and the Bucket keeps its retain, delete and adopt commands
	for _, want := range []string{
		"Don't apply AdoptedResource `shop/adopt-old-logs` (AWS Controllers for Kubernetes (ACK)) here.",
		"This one made Bucket `shop/acme-shop-old-logs`.",
		"The AdoptedResource isn't moved. Its step below says why.",
		"moves on its own",
		`kubectl --context "$SRC" -n shop annotate bucket.s3.services.k8s.aws/acme-shop-old-logs services.k8s.aws/deletion-policy=retain --overwrite`,
		`services.k8s.aws/adoption-policy=adopt -o yaml | kubectl --context "$DST" apply --server-side -f -`,
	} {
		if !strings.Contains(restore, want) {
			t.Errorf("RESTORE.md is missing %q:\n%s", want, restore)
		}
	}
	// checking no command touches the AdoptedResource, deleting or annotating it does nothing in AWS
	for _, line := range strings.Split(restore, "\n") {
		// checking if its a kubectl command naming the AdoptedResource
		if strings.Contains(line, "kubectl") && strings.Contains(line, "adoptedresource") {
			t.Errorf("RESTORE.md has a command for the AdoptedResource: %s", line)
		}
	}
}

// check that an operator's own install and config objects, like Crossplane's ProviderConfig or ACK's FieldExport, and other products' objects in its groups, like AKS's DACS Cache, are exported with the rest, not held back as cloud resources
func TestCloudResourceOperatorConfigExported(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{
			typed("aws.upbound.io/v1beta1", "ProviderConfig", "", "default", ""),
			typed("aws.m.upbound.io/v1beta1", "ClusterProviderConfig", "", "default", ""),
			typed("aws.m.upbound.io/v1beta1", "ProviderConfig", "shop", "shop", ""),
			// Crossplane's package manager objects aren't in any provider's group
			typed("pkg.crossplane.io/v1", "Provider", "", "provider-aws-s3", ""),
			typed("pkg.crossplane.io/v1beta1", "DeploymentRuntimeConfig", "", "shop-runtime", ""),
			typed("azure.upbound.io/v1beta1", "Provider", "", "default", ""),
			typed("aws.crossplane.io/v1beta1", "StoreConfig", "", "vault", ""),
			typed("services.k8s.aws/v1alpha1", "FieldExport", "shop", "orders-arn", ""),
			typed("services.k8s.aws/v1alpha1", "IAMRoleSelector", "", "shop", ""),
			typed("multitenancy.acn.azure.com/v1alpha1", "PodNetwork", "", "shop", ""),
			typed("acn.azure.com/v1alpha1", "ContainerNetworkLog", "", "shop", ""),
			typed("containerstorage.azure.com/v1", "StoragePool", "", "shop", ""),
			// AKS's DACS extension Cache shares ASO's storage.azure.com, but it's an in-cluster cache config
			typed("storage.azure.com/v1", "Cache", "shop", "blob-cache", ""),
			// a cloud resource in a provider's root group stays held back
			typed("azure.upbound.io/v1beta1", "ResourceGroup", "", "acme-shop", ""),
			// and so do these, ACK's AdoptedResource would make a second object for the resource, and Crossplane makes its usages again
			typed("services.k8s.aws/v1alpha1", "AdoptedResource", "shop", "orders", ""),
			typed("gcp.upbound.io/v1beta1", "ProviderConfigUsage", "", "acme-media", ""),
			// a kind named like Crossplane's config outside the root group is a cloud resource, like Azure Attestation's Provider
			typed("attestation.azure.upbound.io/v1beta1", "Provider", "", "acme-attest", ""),
			typed("attestation.azure.m.upbound.io/v1beta1", "Provider", "shop", "acme-attest", ""),
			// kinds match exactly, a lowercase one isnt Crossplane's
			typed("azure.upbound.io/v1beta1", "providerconfig", "", "acme-lower", ""),
			// ASO's storage kinds stay held back beside the DACS Cache
			typed("storage.azure.com/v1api20230101", "StorageAccount", "shop", "acmeshop", ""),
			typed("storage.azure.com/v1api20230101", "StorageAccountsBlobService", "shop", "acmeshop", ""),
			typed("storage.azure.com/v1api20230101", "StorageAccountsBlobServicesContainer", "shop", "orders", ""),
			// a group/Kind entry matches only that exact group and kind, case and all
			typed("storage.azure.com/v1", "cache", "shop", "acme-lower", ""),
			typed("cache.azure.com/v1api20230801", "Cache", "shop", "acme-redis", ""),
			typed("blob.storage.azure.com/v1", "Cache", "shop", "acme-sub", ""),
		},
	}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	// checking each install or config object is in the export, and the rest under cloud-resources/
	for _, f := range []string{
		"cluster-scoped/providerconfig.aws.upbound.io/default.yaml",
		"cluster-scoped/clusterproviderconfig.aws.m.upbound.io/default.yaml",
		"namespaces/shop/providerconfig.aws.m.upbound.io/shop.yaml",
		"cluster-scoped/provider.pkg.crossplane.io/provider-aws-s3.yaml",
		"cluster-scoped/deploymentruntimeconfig.pkg.crossplane.io/shop-runtime.yaml",
		"cluster-scoped/provider.azure.upbound.io/default.yaml",
		"cluster-scoped/storeconfig.aws.crossplane.io/vault.yaml",
		"namespaces/shop/fieldexport.services.k8s.aws/orders-arn.yaml",
		"cluster-scoped/iamroleselector.services.k8s.aws/shop.yaml",
		"cluster-scoped/podnetwork.multitenancy.acn.azure.com/shop.yaml",
		"cluster-scoped/containernetworklog.acn.azure.com/shop.yaml",
		"cluster-scoped/storagepool.containerstorage.azure.com/shop.yaml",
		"namespaces/shop/cache.storage.azure.com/blob-cache.yaml",
		"cloud-resources/cluster-scoped/resourcegroup.azure.upbound.io/acme-shop.yaml",
		"cloud-resources/namespaces/shop/adoptedresource.services.k8s.aws/orders.yaml",
		"cloud-resources/cluster-scoped/providerconfigusage.gcp.upbound.io/acme-media.yaml",
		"cloud-resources/cluster-scoped/provider.attestation.azure.upbound.io/acme-attest.yaml",
		"cloud-resources/namespaces/shop/provider.attestation.azure.m.upbound.io/acme-attest.yaml",
		"cloud-resources/cluster-scoped/providerconfig.azure.upbound.io/acme-lower.yaml",
		"cloud-resources/namespaces/shop/storageaccount.storage.azure.com/acmeshop.yaml",
		"cloud-resources/namespaces/shop/storageaccountsblobservice.storage.azure.com/acmeshop.yaml",
		"cloud-resources/namespaces/shop/storageaccountsblobservicescontainer.storage.azure.com/orders.yaml",
		"cloud-resources/namespaces/shop/cache.storage.azure.com/acme-lower.yaml",
		"cloud-resources/namespaces/shop/cache.cache.azure.com/acme-redis.yaml",
		"cloud-resources/namespaces/shop/cache.blob.storage.azure.com/acme-sub.yaml",
	} {
		// checking if the file is missing, if so it went somewhere else
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("expected %s: %v", f, err)
		}
	}
}

// check that the export records the engine enforcing NetworkPolicies on the source, none when kube-system has none, and an empty value when it didnt read kube-system
func TestExportInfoNetworkPolicy(t *testing.T) {
	cases := []struct {
		name string
		res  []*snapshotv1alpha1.Resource
		want string
	}{
		{"calico", []*snapshotv1alpha1.Resource{typed("apps/v1", "DaemonSet", "calico-system", "calico-node", ""), resource("ConfigMap", "kube-system", "coredns", false)}, "Calico"},
		{"none", []*snapshotv1alpha1.Resource{typed("apps/v1", "DaemonSet", "kube-system", "kube-proxy", "")}, "none"},
		{"openshift's ovn-kubernetes", []*snapshotv1alpha1.Resource{typed("apps/v1", "DaemonSet", "openshift-ovn-kubernetes", "ovnkube-node", ""), resource("ConfigMap", "kube-system", "coredns", false)}, "OVN-Kubernetes"},
		{"auto mode switch", []*snapshotv1alpha1.Resource{typed("v1", "ConfigMap", "kube-system", "amazon-vpc-cni", `,"data":{"enable-network-policy-controller":"true"}`)}, "the EKS VPC CNI's network policy agent"},
		{"no kube-system", []*snapshotv1alpha1.Resource{resource("ConfigMap", "shop", "settings", false)}, ""},
	}
	// going through the cases, each snapshot exported on its own
	for _, c := range cases {
		s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: c.res}
		// invoking exportInfo for what .setdrift-export records, its defined in exportinfo.go
		if got := exportInfo(s).NetworkPolicy; got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// check that the export records each engine's version, from its image or, for GKE Dataplane V2, the server's, and none when it didnt read kube-system
func TestExportInfoNetworkPolicyVersions(t *testing.T) {
	calico := typed("apps/v1", "DaemonSet", "calico-system", "calico-node", `,"spec":{"template":{"spec":{"containers":[{"name":"calico-node","image":"quay.io/calico/node:v3.31.4"}]}}}`)
	anetd := typed("apps/v1", "DaemonSet", "kube-system", "anetd", `,"spec":{"template":{"spec":{"containers":[{"name":"cilium-agent","image":"gke.gcr.io/cilium/cilium:v1.14.0"}]}}}`)
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", KubernetesVersion: "v1.36.0-gke.4447000"},
		Resources: []*snapshotv1alpha1.Resource{calico, anetd}}
	cfg := typed("v1", "ConfigMap", "kube-system", "cilium-config", `,"data":{"enable-k8s-cluster-network-policy":"false","tunnel":"vxlan"}`)
	s.Resources = append(s.Resources, cfg)
	info := exportInfo(s)
	got := info.NetworkPolicyVersions
	if got["Calico"] != "v3.31.4" || got["GKE Dataplane V2"] != "v1.36.0-gke.4447000" {
		t.Errorf("versions %v, want Calico v3.31.4 and GKE Dataplane V2 v1.36.0-gke.4447000", got)
	}
	// Cilium's switch is recorded, and only it
	if st := info.NetworkPolicySettings["Cilium"]; len(st) != 1 || st["enable-k8s-cluster-network-policy"] != "false" {
		t.Errorf("settings %v", info.NetworkPolicySettings)
	}
	s.Resources = []*snapshotv1alpha1.Resource{resource("ConfigMap", "shop", "settings", false)}
	if got := exportInfo(s).NetworkPolicyVersions; got != nil {
		t.Errorf("without kube-system: versions %v, want none", got)
	}
}

// check that the export records Antrea's version and its controller's gates, and leaves the gates out when the snapshot kept only antrea-config's keys
func TestExportInfoAntreaGates(t *testing.T) {
	agent := typed("apps/v1", "DaemonSet", "kube-system", "antrea-agent", `,"spec":{"template":{"spec":{"containers":[{"name":"antrea-agent","image":"antrea/antrea-agent-ubuntu:v2.7.0"}]}}}`)
	cfg := typed("v1", "ConfigMap", "kube-system", "antrea-config", `,"data":{"antrea-controller.conf":"featureGates:\n  AdminNetworkPolicy: true\n"}`)
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{agent, cfg}}
	info := exportInfo(s)
	if info.NetworkPolicy != "Antrea" || info.NetworkPolicyVersions["Antrea"] != "v2.7.0" || info.NetworkPolicySettings["Antrea"]["featureGates.AdminNetworkPolicy"] != "true" {
		t.Errorf("%q %v %v", info.NetworkPolicy, info.NetworkPolicyVersions, info.NetworkPolicySettings)
	}
	// a snapshot taken with ConfigMap values dropped keeps the key with an empty value, which cant be told from
	s.Resources[1] = typed("v1", "ConfigMap", "kube-system", "antrea-config", `,"data":{"antrea-controller.conf":""}`)
	if got := exportInfo(s).NetworkPolicySettings; got["Antrea"] != nil {
		t.Errorf("keys only: %v", got)
	}
}

// check that the export records OpenShift's OVN-Kubernetes switch from ovnkube-config
func TestExportInfoOVNSwitch(t *testing.T) {
	node := typed("apps/v1", "DaemonSet", "openshift-ovn-kubernetes", "ovnkube-node", "")
	cfg := typed("v1", "ConfigMap", "openshift-ovn-kubernetes", "ovnkube-config", `,"data":{"ovnkube.conf":"[ovnkubernetesfeature]\nenable-admin-network-policy=true\n"}`)
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{node, cfg, resource("ConfigMap", "kube-system", "coredns", false)}}
	if info := exportInfo(s); info.NetworkPolicy != "OVN-Kubernetes" || info.NetworkPolicySettings["OVN-Kubernetes"]["enable-admin-network-policy"] != "true" {
		t.Errorf("%q %v", info.NetworkPolicy, info.NetworkPolicySettings)
	}
}

// check that the export records reading the cloud only when the inventory holds a cloud's part, as export --cloud writes
func TestExportInfoCloudRead(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}}
	if exportInfo(s).CloudRead {
		t.Error("an export without --cloud records reading the cloud")
	}
	s.Inventory = &snapshotv1alpha1.Inventory{Gcp: &snapshotv1alpha1.GcpInventory{}}
	if !exportInfo(s).CloudRead {
		t.Error("an export with --cloud doesn't record reading the cloud")
	}
}

// check that exporting again keeps the previous export's translations and the choices in their decisions files, and replaces the rest
func TestExportAgainKeepsTranslations(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{resource("ConfigMap", "shop", "settings", false)}}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	// writing a translation with a decisions file into the first export
	tr := filepath.Join(root, "translations", "te2g")
	if err := os.MkdirAll(tr, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr, "translate-decisions.yaml"), []byte("- feature: identity/shop/orders\n  choose: leave-out\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// exporting again with Force and a different resource
	s.Resources = []*snapshotv1alpha1.Resource{resource("ConfigMap", "shop", "flags", false)}
	if err := (Emitter{Force: true}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	// checking if the decisions file is gone or lost its choice
	if b, err := os.ReadFile(filepath.Join(tr, "translate-decisions.yaml")); err != nil || !strings.Contains(string(b), "leave-out") {
		t.Errorf("the decisions are gone: %v", err)
	}
	// checking if the first export's ConfigMap is still there, if so the rest wasnt replaced
	if _, err := os.Stat(filepath.Join(root, "namespaces", "shop", "configmap", "settings.yaml")); !os.IsNotExist(err) {
		t.Errorf("the rest of the previous export should be replaced: %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
