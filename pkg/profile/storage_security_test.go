// tests that the profile lists the CSI drivers the export uses, the clouds' runtime threat detection by their agents and GKE's Policy Controller by its labels

package profile

import (
	"fmt"
	"slices"
	"testing"
)

// check that each feature's marker lists it, and that look-alikes don't
func TestBuildStoragePolicySecurity(t *testing.T) {
	for _, c := range []struct {
		name string
		docs []string
		want []string
	}{
		// a CSIDriver alone, which the clouds register whether or not anything uses the driver, lists nothing
		{"driver alone", []string{csiDriverDoc("file.csi.azure.com"), csiDriverDoc("filestore.csi.storage.gke.io")}, nil},
		// a StorageClass of the user's, a PersistentVolume and a pod's inline volume each use their driver
		{"used drivers", []string{csiDriverDoc("fsx.csi.aws.com"), `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: shop-lustre}
provisioner: fsx.csi.aws.com
`, `
apiVersion: v1
kind: PersistentVolume
metadata: {name: shop-blob}
spec: {csi: {driver: blob.csi.azure.com, volumeHandle: shop-blob}}
`, `
apiVersion: batch/v1
kind: CronJob
metadata: {name: report, namespace: shop}
spec:
  jobTemplate:
    spec:
      template:
        spec:
          volumes:
          - name: data
            csi: {driver: gcsfuse.csi.storage.gke.io, volumeAttributes: {bucketName: shop-data}}
`}, []string{
			"storage aws-fsx-csi-driver <- storage.k8s.io/StorageClass shop-lustre",
			"storage azureblob-csi-driver <- PersistentVolume shop-blob",
			"storage gcs-fuse-csi-driver <- batch/CronJob shop/report",
		}},
		// a StorageClass the cloud's add-on manager made uses its driver only once a claim names it, or gets it as the default
		{"cloud class unclaimed", []string{addonClassDoc("azurefile-csi", "file.csi.azure.com", false)}, nil},
		{"cloud class claimed", []string{addonClassDoc("azurefile-csi", "file.csi.azure.com", false), claimDoc("azurefile-csi")},
			[]string{"storage azurefile-csi-driver <- storage.k8s.io/StorageClass azurefile-csi"}},
		{"cloud default class claimed", []string{addonClassDoc("standard-rwo", "pd.csi.storage.gke.io", true), claimDoc("")},
			[]string{"storage gcp-pd-csi-driver <- storage.k8s.io/StorageClass standard-rwo"}},
		// the driver's workload is the one named when the driver is used, a driver nothing uses isnt listed from its workload
		{"workload and volume", []string{
			workloadDoc("DaemonSet", "kube-system", "csi-azuredisk-node", "mcr.microsoft.com/oss/v2/kubernetes-csi/azuredisk-csi:v1.33.5"),
			workloadDoc("DaemonSet", "kube-system", "csi-azurefile-node", "mcr.microsoft.com/oss/v2/kubernetes-csi/azurefile-csi:v1.33.5"),
			`
apiVersion: v1
kind: PersistentVolume
metadata: {name: pvc-0c1d2e3f}
spec: {csi: {driver: disk.csi.azure.com, volumeHandle: shop-disk}}
`}, []string{"storage azuredisk-csi-driver <- apps/DaemonSet kube-system/csi-azuredisk-node"}},
		// a driver the table has no row for is a CSI driver of the profile's, not a component
		{"other driver", []string{csiDriverDoc("driver.longhorn.io"), `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: longhorn}
provisioner: driver.longhorn.io
`}, nil},
		{"guardduty", []string{workloadDoc("DaemonSet", "amazon-guardduty", "aws-guardduty-agent", "602401143452.dkr.ecr.us-east-1.amazonaws.com/aws-guardduty-agent:v1.17.4")},
			[]string{"security guardduty-runtime-monitoring <- apps/DaemonSet amazon-guardduty/aws-guardduty-agent"}},
		{"guardduty elsewhere", []string{workloadDoc("DaemonSet", "kube-system", "aws-guardduty-agent", "acme/shop:v1")}, nil},
		{"defender", []string{workloadDoc("DaemonSet", "kube-system", "microsoft-defender-publisher-ds", "mcr.microsoft.com/azuredefender/stable/security-publisher:1.0.209")},
			[]string{"security defender-for-containers <- apps/DaemonSet kube-system/microsoft-defender-publisher-ds"}},
		{"container threat detection", []string{workloadDoc("DaemonSet", "kube-system", "container-watcher", "gke.gcr.io/watcher-daemonset:ktd_release.watcher.v0.0.1")},
			[]string{"security container-threat-detection <- apps/DaemonSet kube-system/container-watcher"}},
		{"policy controller", []string{`
apiVersion: apps/v1
kind: Deployment
metadata:
  name: gatekeeper-controller-manager
  namespace: gatekeeper-system
  labels: {app.kubernetes.io/managed-by: anthospolicycontroller.googleapis.com}
`}, []string{"policy gke-policy-controller <- apps/Deployment gatekeeper-system/gatekeeper-controller-manager"}},
		{"policy bundle", []string{`
apiVersion: constraints.gatekeeper.sh/v1beta1
kind: K8sAllowedRepos
metadata:
  name: shop-repos
  labels: {policycontroller.gke.io/bundleName: cis-gke-v1.5.0}
`}, []string{"policy gke-policy-controller <- constraints.gatekeeper.sh/K8sAllowedRepos shop-repos"}},
	} {
		var got []string
		for _, k := range Build(objects(t, c.docs...)).Components {
			got = append(got, k.Role+" "+k.Name+" <- "+k.Workload)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: components %v, want %v", c.name, got, c.want)
		}
	}
}

// csiDriverDoc gives back a CSIDriver named after its driver
func csiDriverDoc(name string) string {
	return fmt.Sprintf("apiVersion: storage.k8s.io/v1\nkind: CSIDriver\nmetadata: {name: %s}\n", name)
}

// addonClassDoc gives back a StorageClass the add-on manager made, the default one or not
func addonClassDoc(name, provisioner string, def bool) string {
	return fmt.Sprintf(`
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: %s
  labels: {addonmanager.kubernetes.io/mode: EnsureExists}
  annotations: {storageclass.kubernetes.io/is-default-class: "%t"}
provisioner: %s
`, name, def, provisioner)
}

// claimDoc gives back a claim naming the class, or naming none for the default when its empty
func claimDoc(class string) string {
	spec := "{}"
	if class != "" {
		spec = fmt.Sprintf("{storageClassName: %s}", class)
	}
	return "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: " + spec + "\n"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
