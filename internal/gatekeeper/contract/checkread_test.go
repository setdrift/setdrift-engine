// tests that what a check reads stays far under MaxCheckRead for the largest snapshots that fit the contract, real-looking and crafted, and, with SETDRIFT_CHECK_CPU set, how much CPU time a check of it and of a typical snapshot takes
// what is read is counted, so the bound is the same on every machine, the CPU time sizes the gatekeeper's CPU request in the chart

package contract

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/testguard"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// prose gives back about n bytes of settings text with nothing secret or encoded in it
func prose(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "line %d of the shop's settings, region us-east-1, owner team-%d\n", i, i%1000)
	}
	return b.String()[:n]
}

// thrice gives back base64 of base64 of base64 of s, the deepest a value can be read and pass
func thrice(s string) string {
	for range 3 {
		s = base64.StdEncoding.EncodeToString([]byte(s))
	}
	return s
}

// the real-looking cases are sized to what EKS, AKS and GKE let a cluster hold, the crafted ones to what the contract lets through:
//   - one object: a ConfigMap's data can't pass 1 MiB (https://kubernetes.io/docs/concepts/configuration/configmap/), etcd refuses a write past 1.5 MiB (https://etcd.io/docs/v3.5/dev-guide/limit/),
//     and an object's annotations together can't pass 256 KiB (TotalAnnotationSizeLimitB in k8s.io/apimachinery), all three clouds run upstream etcd and the API server with these limits
//   - a whole cluster: etcd holds 8 GB on EKS (https://docs.aws.amazon.com/eks/latest/best-practices/known_limits_and_service_quotas.html) and AKS
//     (https://learn.microsoft.com/troubleshoot/azure/azure-kubernetes/troubleshoot-apiserver-etcd), 6 GB on GKE, 800 MB of one type (https://cloud.google.com/kubernetes-engine/quotas),
//     all far past the contract's 64 MiB, so a real snapshot's size is bound by MaxDecompressed and the largest real-looking one is as many 1 MiB ConfigMaps as fit it
const realData = 1 << 20

// widest gives back a ConfigMap with as much data as Kubernetes allows, its one value base64 of base64 of base64 of settings text, what makes a check read the most for its size
func widest(t *testing.T, i int) *snapshotv1alpha1.Resource {
	t.Helper()
	r := configMap(t, map[string]any{"blob": thrice(prose((realData - 256) * 27 / 64))}, nil)
	name := fmt.Sprintf("web-%02d", i)
	r.ManifestJson = strings.Replace(r.ManifestJson, `"name":"web"`, `"name":"`+name+`"`, 1)
	r.Name = name
	return r
}

// largest gives back the largest snapshot of such ConfigMaps that fits the contract, about 63 MB of manifests
func largest(t *testing.T) *snapshotv1alpha1.Snapshot {
	t.Helper()
	return clean(func(s *snapshotv1alpha1.Snapshot) {
		s.Resources = nil
		for i := 0; ; i++ {
			r := widest(t, i)
			if size(s)+len(r.ManifestJson)+1024 > MaxDecompressed {
				break
			}
			s.Resources = append(s.Resources, r)
		}
	})
}

// typical gives back a snapshot of about n bytes of manifests of the kinds a cluster has the most of, ConfigMaps of config files and dashboards, and Deployments with env and args
func typical(t *testing.T, n int) *snapshotv1alpha1.Snapshot {
	t.Helper()
	ini := strings.Repeat("[server]\nhttp_port = 3000\nroot_url = https://grafana.shop.example.com\nscopes = openid profile email\n", 40)
	var dash strings.Builder
	dash.WriteString(`{"title":"shop","panels":[`)
	for i := 0; dash.Len() < 200_000; i++ {
		fmt.Fprintf(&dash, `{"id":%d,"type":"timeseries","title":"Requests %d","targets":[{"expr":"sum(rate(http_requests_total{namespace=\"shop\"}[5m])) by (code)","refId":"A"}]},`, i, i)
	}
	dash.WriteString(`{"id":0}]}`)
	return clean(func(s *snapshotv1alpha1.Snapshot) {
		s.Resources = nil
		for i := 0; size(s) < n; i++ {
			name := fmt.Sprintf("shop-%d", i)
			var obj map[string]any
			switch i % 3 {
			case 0:
				obj = map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": name, "namespace": "shop"}, "data": map[string]any{"grafana.ini": ini}}
			case 1:
				obj = map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": name, "namespace": "shop"}, "data": map[string]any{"shop.json": dash.String()}}
			default:
				var env []any
				for j := range 40 {
					env = append(env, map[string]any{"name": fmt.Sprintf("SHOP_SETTING_%d", j), "value": fmt.Sprintf("shop-api-%d.shop.svc.cluster.local:8080", j)})
				}
				obj = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": name, "namespace": "shop"},
					"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "api", "image": "ghcr.io/acme/shop:1.0", "env": env}}}}}}
			}
			b, err := json.Marshal(obj)
			if err != nil {
				t.Fatal(err)
			}
			s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{ApiVersion: obj["apiVersion"].(string), Kind: obj["kind"].(string), Namespace: "shop", Name: name, ManifestJson: string(b)})
		}
	})
}

// size gives back the bytes of a snapshot's manifests
func size(s *snapshotv1alpha1.Snapshot) int {
	n := 0
	for _, r := range s.GetResources() {
		n += len(r.GetManifestJson())
	}
	return n
}

// check that one manifest as large as a cluster allows, of the largest real-looking shape and of the costliest crafted one, passes, and that as many as fit a snapshot read far under MaxCheckRead
// what one reads is counted and every such manifest reads the same, so this bounds the largest snapshot without checking all of it, costliest is defined in prescan_test.go
func TestCheckReadBound(t *testing.T) {
	testguard.Heavy(t)
	for name, make := range map[string]func(*testing.T, int) *snapshotv1alpha1.Resource{"the largest real-looking": widest, "the costliest crafted": costliest} {
		one := clean(func(s *snapshotv1alpha1.Snapshot) { s.Resources = []*snapshotv1alpha1.Resource{make(t, 0)} })
		b := body(t, one)
		g := guarded(t, oneCeiling, oneTime)
		_, v, read := check(g.Ctx, b, now)
		t.Logf("%s: the heap grew %d MiB at most", name, g.Stop(t)>>20)
		if v != nil {
			t.Fatalf("%s manifest: %v", name, v)
		}
		most := MaxDecompressed / len(one.Resources[0].ManifestJson)
		t.Logf("%s: one manifest of %d bytes reads %d MiB, %d of them %d MiB, MaxCheckRead is %d MiB", name, len(one.Resources[0].ManifestJson), read>>20, most, most*read>>20, MaxCheckRead>>20)
		if most*read > MaxCheckRead/2 {
			t.Errorf("%s: the largest snapshot would read %d MiB, past half of MaxCheckRead", name, most*read>>20)
		}
	}
}

// measure the CPU time a check of the largest snapshot and of a typical 10 MB one takes on one core, for the gatekeeper's CPU request
// it runs only with SETDRIFT_CHECK_CPU set, the time depends on the machine, invoking testguard.CPU, its defined in internal/testguard
func TestCheckCPU(t *testing.T) {
	if os.Getenv("SETDRIFT_CHECK_CPU") == "" {
		t.Skip("set SETDRIFT_CHECK_CPU to measure")
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for name, s := range map[string]*snapshotv1alpha1.Snapshot{"largest": largest(t), "typical 10 MB": typical(t, 10<<20)} {
		b := body(t, s)
		if len(b) > MaxCompressed {
			t.Fatalf("%s: %d bytes compressed", name, len(b))
		}
		runtime.GC()
		cpu, wall := testguard.CPU(), time.Now()
		_, v, read := check(context.Background(), b, now)
		took := testguard.CPU() - cpu
		t.Logf("%s: %d objects, %.1f MB of manifests, %.1f MB compressed, read %d MiB, %.2fs of CPU, %.2fs of wall-clock time, violation %v",
			name, len(s.Resources), float64(size(s))/1e6, float64(len(b))/1e6, read>>20, took.Seconds(), time.Since(wall).Seconds(), v)
		if v != nil {
			t.Errorf("%s: %v", name, v)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
