// tests that claims naming no class, which the source's default class served, keep its zone redundancy or have it decided, like a claim naming the class

package translate

import (
	"fmt"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// shopDB is a StatefulSet whose claim template names no class, so the source's default class served it
const shopDB = "apiVersion: apps/v1\nkind: StatefulSet\nmetadata: {name: db, namespace: shop}\nspec:\n  serviceName: db\n  selector: {matchLabels: {app: db}}\n  template:\n    metadata: {labels: {app: db}}\n    spec: {containers: [{name: db, image: postgres}]}\n  volumeClaimTemplates:\n  - metadata: {name: data}\n    spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}"

// check that from a zoned AKS cluster a claim template naming no class is asked about its zone redundancy on each target in match and source-floor,
// that source-floor on GKE writes its regional disks and names the class on the template, that target-defaults says what's lost, and that a source outside zones needs none of it
func TestDefaultClassZones(t *testing.T) {
	aks := profile(t, "target:\n  platform: aks\n  region: westus3\n")
	for _, to := range []platform.Distribution{platform.EKS, platform.GKE, platform.AKS} {
		for _, mode := range []string{ModeMatch, ModeSourceFloor, ModeTargetDefaults} {
			src := Source{Zones: 3, ZonesRead: true, KubernetesVersion: "v1.33.2", Mode: mode}
			if to == platform.AKS {
				src.Profile = aks
			}
			r := translateObjs(t, platform.AKS, to, nil, src, shopDB)
			d := decisionFor(r, "zone-redundancy/default")
			keeps := mode == ModeSourceFloor && to == platform.GKE
			switch {
			case mode == ModeTargetDefaults:
				if d != nil || len(r.Lost) == 0 {
					t.Errorf("%s %s: %+v %+v", to, mode, d, r.Lost)
				}
			case keeps:
				sc := addedClass(r, "default")
				p := patchFor(r, "StatefulSet", "db")
				if d != nil || sc == nil || sc.Object["parameters"].(map[string]any)["replication-type"] != "regional-pd" || p == nil || !strings.Contains(opsText(p), "/spec/volumeClaimTemplates/0/spec/storageClassName=default") {
					t.Errorf("%s %s: %+v %+v %+v", to, mode, d, r.Added, p)
				}
			default:
				// on AKS the claims get its own default, which keeps disks in several zones only on a cluster in zones, which the target profile doesn't say
				if d == nil || d.Default != "" || (to == platform.AKS) != strings.Contains(d.What, "the target profile doesn't say the target's zones or version") {
					t.Errorf("%s %s: %+v", to, mode, r.Decisions)
				}
			}
			// a source outside availability zones kept its disks in one zone, so nothing is said
			src.Zones = 0
			if r := translateObjs(t, platform.AKS, to, nil, src, shopDB); decisionFor(r, "zone-redundancy/default") != nil || len(r.Lost) != 0 || addedClass(r, "default") != nil {
				t.Errorf("%s %s, no zones: %+v %+v", to, mode, r.Decisions, r.Lost)
			}
		}
	}
}

// opsText gives back a patch's operations as path=value, for a test to look for one
func opsText(p *Patch) string {
	var out []string
	for _, op := range p.Ops {
		out = append(out, fmt.Sprintf("%s=%v", op.Path, op.Value))
	}
	return strings.Join(out, " ")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
