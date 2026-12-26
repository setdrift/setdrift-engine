// tests that the profile lists Azure Backup for AKS from its backup extension and the EKS capability for Argo CD from the objects only it reads

package profile

import (
	"slices"
	"testing"
)

// check that Azure Backup for AKS's extension workloads list it alone, not the Velero and Fluent Bit they run, and that its hooks list it too
func TestBuildAzureBackupForAKS(t *testing.T) {
	for _, c := range []struct {
		name string
		docs []string
		want []string
	}{
		{"extension", []string{
			workloadDoc("Deployment", "dataprotection-microsoft", "dataprotection-microsoft-kubernetes-agent", "mcr.microsoft.com/oss/velero/velero:v1.14.0"),
			workloadDoc("Deployment", "dataprotection-microsoft", "dataprotection-microsoft-controller", "mcr.microsoft.com/oss/fluent/fluent-bit:3.0.7"),
		}, []string{"backup azure-backup-for-aks <- apps/Deployment dataprotection-microsoft/dataprotection-microsoft-controller"}},
		{"hook", []string{`
apiVersion: clusterbackup.dataprotection.microsoft.com/v1alpha1
kind: BackupHook
metadata: {name: shop-db, namespace: shop}
`}, []string{"backup azure-backup-for-aks <- clusterbackup.dataprotection.microsoft.com/BackupHook shop/shop-db"}},
		// Velero run yourself keeps its own name, in another namespace or by another name
		{"velero", []string{
			workloadDoc("Deployment", "velero", "velero", "velero/velero:v1.16.0"),
			workloadDoc("Deployment", "dataprotection-microsoft", "shop-velero", "velero/velero:v1.16.0"),
		}, []string{"backup velero <- apps/Deployment dataprotection-microsoft/shop-velero"}},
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

// check that the EKS capability for Argo CD is listed from an Application sent to an EKS cluster's ARN or its labeled notifications ConfigMap, and not from Argo CD's objects alone
func TestBuildEKSArgoCDCapability(t *testing.T) {
	for _, c := range []struct {
		name string
		doc  string
		want []string
	}{
		{"arn", `
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: shop, namespace: argocd}
spec:
  destination: {server: "arn:aws:eks:us-east-1:111122223333:cluster/shop", namespace: shop}
`, []string{"gitops eks-argo-cd-capability <- argoproj.io/Application argocd/shop"}},
		{"gov partition", `
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: shop, namespace: argocd}
spec:
  destination: {server: "arn:aws-us-gov:eks:us-gov-west-1:111122223333:cluster/shop"}
`, []string{"gitops eks-argo-cd-capability <- argoproj.io/Application argocd/shop"}},
		{"notifications", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: argocd-notifications-cm
  namespace: argocd
  labels: {eks.amazonaws.com/managed-notifications: enabled}
`, []string{"gitops eks-argo-cd-capability <- ConfigMap argocd/argocd-notifications-cm"}},
		// Argo CD run yourself sends Applications to an API server's URL and doesn't label its notifications
		{"url", `
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: shop, namespace: argocd}
spec:
  destination: {server: "https://kubernetes.default.svc", namespace: shop}
`, nil},
		{"unlabeled", `
apiVersion: v1
kind: ConfigMap
metadata: {name: argocd-notifications-cm, namespace: argocd}
`, nil},
	} {
		var got []string
		for _, k := range Build(objects(t, c.doc)).Components {
			got = append(got, k.Role+" "+k.Name+" <- "+k.Workload)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: components %v, want %v", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
