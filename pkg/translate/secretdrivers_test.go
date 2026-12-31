// checks a Pod template on GKE's managed Secret Manager driver moves to the upstream Secrets Store driver off GKE, keeps it on GKE, and that its mounters count for the identity check

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// gkeSecretObjects are a class on GKE's managed Secret Manager add-on, its ServiceAccount with a GKE identity and a Deployment mounting it with the add-on's driver
func gkeSecretObjects(t *testing.T) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{u(t, `
apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: gke
  parameters:
    secrets: |
      - resourceName: "projects/acme/secrets/orders-db/versions/latest"
        path: "orders-db"`), u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {iam.gke.io/gcp-service-account: orders@example-project.iam.gserviceaccount.com}`), u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: orders, namespace: shop}
spec:
  selector: {matchLabels: {app: orders}}
  template:
    metadata: {labels: {app: orders}}
    spec:
      serviceAccountName: orders
      containers: [{name: app, image: acme/orders}]
      volumes:
      - name: cache
        emptyDir: {}
      - name: secrets
        csi: {driver: secrets-store-gke.csi.k8s.io, readOnly: true, volumeAttributes: {secretProviderClass: orders}}`)}
}

// check that off GKE the managed driver becomes the upstream one with a reason, the class is asked about for its mounter's GKE identity, and on GKE nothing changes
func TestManagedSecretDriverMoves(t *testing.T) {
	for _, to := range []platform.Distribution{platform.EKS, platform.AKS} {
		r, err := Translate(gkeSecretObjects(t), platform.GKE, to, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "Deployment", "orders")
		op := opAt(p, "/spec/template/spec/volumes/1/csi/driver")
		if op == nil || op.Op != "replace" || op.Value != "secrets-store.csi.k8s.io" {
			t.Fatalf("%s: driver not moved: %+v", to, p)
		}
		if !strings.Contains(strings.Join(p.Why, "\n"), "secrets-store-gke.csi.k8s.io, GKE's managed Secret Manager add-on, becomes secrets-store.csi.k8s.io") {
			t.Errorf("%s: no reason: %v", to, p.Why)
		}
		// the Deployment mounts the class with the managed driver, so its GKE identity is weighed like the upstream driver's mounters
		if d := decisionOf(r, "secret-identity/SecretProviderClass/shop/orders"); d == nil || !strings.Contains(d.What, "shop/orders with Google Cloud identity") {
			t.Errorf("%s: mounter not counted, decision %+v", to, d)
		}
	}
	r, err := Translate(gkeSecretObjects(t), platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "Deployment", "orders"); p != nil && opAt(p, "/spec/template/spec/volumes/1/csi/driver") != nil {
		t.Errorf("driver moved on GKE: %+v", p)
	}
}

// check that another platform's CSI driver in an inline volume with no rewrite of its own, like Cloud Storage FUSE's, is said instead of carried silently
func TestInlineCSIDriverSaid(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: v1
kind: Pod
metadata: {name: web, namespace: shop}
spec:
  containers: [{name: web, image: acme/web}]
  volumes:
  - name: bucket
    csi: {driver: gcsfuse.csi.storage.gke.io, volumeAttributes: {bucketName: acme-shop}}`)}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.Notes, "\n"), "CSI driver gcsfuse.csi.storage.gke.io (GKE's), kept as written") {
		t.Errorf("inline driver not said, notes: %v", r.Notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
