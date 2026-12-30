// moves a Pod's inline volume off GKE's managed Secret Manager driver, which runs only on GKE, to the Secrets Store CSI Driver every cloud's provider plugs into
// GKE's add-on mounts with driver secrets-store-gke.csi.k8s.io and provider gke, https://docs.cloud.google.com/secret-manager/docs/secret-manager-managed-csi-component read 2026-12-30
// the SecretProviderClass moves to the target's provider in secretidentity.go, so left on the managed driver the volume has nothing to mount it and the Pod never starts

package translate

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// secretsStoreDriver is the upstream Secrets Store CSI Driver, kubernetes-sigs/secrets-store-csi-driver, which the AWS, Azure and Google Cloud providers plug into
const secretsStoreDriver = "secrets-store.csi.k8s.io"

// managedSecretDrivers are the platforms' own Secrets Store drivers, each mounting a SecretProviderClass as the upstream driver does
var managedSecretDrivers = []string{"secrets-store-gke.csi.k8s.io"}

// secretStoreDriver tells if a CSI driver mounts SecretProviderClasses, the upstream driver or a platform's managed one
func secretStoreDriver(drv string) bool {
	return drv == secretsStoreDriver || slices.Contains(managedSecretDrivers, drv)
}

// secretDrivers takes a Pod template's patch, the object and where its Pod spec sits, and writes the upstream driver for each inline volume on another platform's managed Secrets Store driver
func (t *translator) secretDrivers(p *Patch, o *unstructured.Unstructured, base []string) {
	vols, _, _ := unstructured.NestedSlice(o.Object, append(slices.Clone(base), "volumes")...)
	for i, v := range vols {
		vm, _ := v.(map[string]any)
		drv, _, _ := unstructured.NestedString(vm, "csi", "driver")
		// checking if its a managed driver only another platform runs, if not the volume mounts as it is
		if !slices.Contains(managedSecretDrivers, drv) || !t.foreign(t.m.ProvisionerOwners(drv)) {
			continue
		}
		name, _, _ := unstructured.NestedString(vm, "name")
		path := "/" + strings.Join(base, "/") + fmt.Sprintf("/volumes/%d/csi/driver", i)
		p.Ops = append(p.Ops, Op{Op: "replace", Path: path, Value: secretsStoreDriver})
		p.Why = append(p.Why, fmt.Sprintf("volume %s's CSI driver %s, %s's managed Secret Manager add-on, becomes %s: install the Secrets Store CSI Driver and %s's provider on %s, the add-on runs only on %s",
			name, drv, names(t.m, t.m.ProvisionerOwners(drv)), secretsStoreDriver, t.tgt.Name, t.tgt.Name, names(t.m, t.m.ProvisionerOwners(drv))))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
