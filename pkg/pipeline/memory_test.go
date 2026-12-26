// measures the memory a large capture takes through the pipeline, the snapshot, the export and a diff, with synthetic objects and no cluster

package pipeline_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// largeDeployment is a Deployment as the API server returns it, with managedFields, status and the last-applied annotation
const largeDeployment = `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: api
  namespace: shop
  uid: f0000000-0000-0000-0000-000000000001
  resourceVersion: "48213"
  generation: 7
  creationTimestamp: "2026-10-01T10:00:00Z"
  labels: {app: api}
  annotations:
    deployment.kubernetes.io/revision: "4"
    kubectl.kubernetes.io/last-applied-configuration: |
      {"apiVersion":"apps/v1","kind":"Deployment","metadata":{"labels":{"app":"api"},"name":"api","namespace":"shop"},"spec":{"selector":{"matchLabels":{"app":"api"}},"template":{"metadata":{"labels":{"app":"api"}},"spec":{"containers":[{"image":"ghcr.io/acme/api:2.1.0","name":"api","ports":[{"containerPort":8080}]}]}}}}
  managedFields:
  - apiVersion: apps/v1
    fieldsType: FieldsV1
    fieldsV1:
      f:metadata:
        f:annotations: {.: {}, f:kubectl.kubernetes.io/last-applied-configuration: {}}
        f:labels: {.: {}, f:app: {}}
      f:spec:
        f:progressDeadlineSeconds: {}
        f:revisionHistoryLimit: {}
        f:selector: {}
        f:strategy:
          f:rollingUpdate: {.: {}, f:maxSurge: {}, f:maxUnavailable: {}}
          f:type: {}
        f:template:
          f:metadata:
            f:labels: {.: {}, f:app: {}}
          f:spec:
            f:containers:
              k:{"name":"api"}:
                .: {}
                f:image: {}
                f:imagePullPolicy: {}
                f:name: {}
                f:ports:
                  .: {}
                  'k:{"containerPort":8080,"protocol":"TCP"}': {.: {}, f:containerPort: {}, f:protocol: {}}
                f:resources: {}
                f:terminationMessagePath: {}
                f:terminationMessagePolicy: {}
            f:dnsPolicy: {}
            f:restartPolicy: {}
            f:schedulerName: {}
            f:securityContext: {}
            f:terminationGracePeriodSeconds: {}
    manager: kubectl-client-side-apply
    operation: Update
    time: "2026-10-01T10:00:00Z"
  - apiVersion: apps/v1
    fieldsType: FieldsV1
    fieldsV1:
      f:metadata:
        f:annotations: {f:deployment.kubernetes.io/revision: {}}
      f:status:
        f:availableReplicas: {}
        f:conditions: {.: {}, 'k:{"type":"Available"}': {.: {}, f:lastTransitionTime: {}, f:message: {}, f:reason: {}, f:status: {}, f:type: {}}}
        f:observedGeneration: {}
        f:readyReplicas: {}
        f:replicas: {}
        f:updatedReplicas: {}
    manager: kube-controller-manager
    operation: Update
    subresource: status
    time: "2026-11-01T08:00:00Z"
spec:
  progressDeadlineSeconds: 600
  replicas: 2
  revisionHistoryLimit: 10
  selector:
    matchLabels: {app: api}
  strategy:
    rollingUpdate: {maxSurge: 25%, maxUnavailable: 25%}
    type: RollingUpdate
  template:
    metadata:
      labels: {app: api}
    spec:
      containers:
      - image: ghcr.io/acme/api:2.1.0
        imagePullPolicy: IfNotPresent
        name: api
        ports:
        - containerPort: 8080
          protocol: TCP
        resources: {}
        terminationMessagePath: /dev/termination-log
        terminationMessagePolicy: File
      dnsPolicy: ClusterFirst
      restartPolicy: Always
      schedulerName: default-scheduler
      securityContext: {}
      terminationGracePeriodSeconds: 30
status:
  availableReplicas: 2
  conditions:
  - {lastTransitionTime: "2026-11-01T08:00:00Z", message: Deployment has minimum availability., reason: MinimumReplicasAvailable, status: "True", type: Available}
  observedGeneration: 7
  readyReplicas: 2
  replicas: 2
  updatedReplicas: 2
`

// largeConfigMap is a ConfigMap as the API server returns it, with about 1 KiB of data and managedFields
const largeConfigMap = `
apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
  namespace: shop
  uid: c0000000-0000-0000-0000-000000000001
  resourceVersion: "1234"
  creationTimestamp: "2026-10-01T10:00:00Z"
  labels: {app: api}
  managedFields:
  - apiVersion: v1
    fieldsType: FieldsV1
    fieldsV1:
      f:data: {.: {}, f:app.properties: {}, f:log.level: {}}
      f:metadata:
        f:labels: {.: {}, f:app: {}}
    manager: kubectl-client-side-apply
    operation: Update
    time: "2026-10-01T10:00:00Z"
data:
  log.level: info
`

// fixedCollector gives back the same objects on each Collect, built fresh by build so a run can change them
type fixedCollector struct{ build func() []*resource.Object }

// Collect builds the objects again, so fixedCollector satisfies collect.Collector
func (c fixedCollector) Collect(context.Context) (*collect.Result, error) {
	return &collect.Result{Objects: c.build(), KubernetesVersion: "v1.35.0"}, nil
}

// largeObjects builds deployments Deployments and configMaps ConfigMaps spread over 100 namespaces, plus the namespaces
// compact moves each object's managedFields out of its manifest as its built, as the collectors do, false keeps them in as before
func largeObjects(tb testing.TB, deployments, configMaps int, compact bool) func() []*resource.Object {
	tb.Helper()
	parse := func(s string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(s), &u.Object); err != nil {
			tb.Fatal(err)
		}
		return u
	}
	dep, cm := parse(largeDeployment), parse(largeConfigMap)
	// about 1 KiB of properties per ConfigMap
	props := ""
	for i := range 32 {
		props += fmt.Sprintf("acme.shop.setting%02d=value-%026d\n", i, i)
	}
	_ = unstructured.SetNestedField(cm.Object, props, "data", "app.properties")
	const namespaces = 100
	return func() []*resource.Object {
		out := make([]*resource.Object, 0, namespaces+deployments+configMaps)
		for i := range namespaces {
			ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace"}}
			ns.SetName("shop-" + strconv.Itoa(i))
			ns.SetUID(types.UID("n" + strconv.Itoa(i)))
			out = append(out, resource.New(ns))
		}
		add := func(tmpl *unstructured.Unstructured, n int, prefix string) {
			for i := range n {
				u := tmpl.DeepCopy()
				u.SetName(prefix + strconv.Itoa(i))
				u.SetNamespace("shop-" + strconv.Itoa(i%namespaces))
				u.SetUID(types.UID(prefix + "-uid-" + strconv.Itoa(i)))
				o := resource.New(u)
				if compact {
					o.CompactManagedFields()
				}
				out = append(out, o)
			}
		}
		add(dep, deployments, "api")
		add(cm, configMaps, "settings")
		return out
	}
}

// liveHeap collects garbage and gives back the bytes still in use
func liveHeap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// measured wraps a stage and records the heap after it runs
type measured struct {
	resource.Stage
	tb testing.TB
	pk *peak
}

// mark logs the most heap in use since the last mark, and whats still live after a collection
func mark(tb testing.TB, pk *peak, label, extra string) {
	tb.Helper()
	most := pk.Take()
	tb.Logf("%-18s peak %6.0f MiB  live %6.0f MiB  %s", label, mib(most), mib(liveHeap()), extra)
	pk.Take()
}

// Process runs the stage and marks the heap after it
func (m measured) Process(ctx context.Context, objs []*resource.Object) ([]*resource.Object, []*snapshotv1alpha1.Finding, error) {
	out, f, err := m.Stage.Process(ctx, objs)
	mark(m.tb, m.pk, m.Name(), "")
	return out, f, err
}

// peak samples the heap in use every few milliseconds, Reset starts a new phase and Max gives the most seen since
type peak struct{ max atomic.Uint64 }

// startPeak starts sampling until the test ends
func startPeak(tb testing.TB) *peak {
	p := &peak{}
	done := make(chan struct{})
	tb.Cleanup(func() { close(done) })
	go func() {
		var m runtime.MemStats
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
			}
			runtime.ReadMemStats(&m)
			for {
				old := p.max.Load()
				if m.HeapInuse <= old || p.max.CompareAndSwap(old, m.HeapInuse) {
					break
				}
			}
		}
	}()
	return p
}

// Take gives back the most heap in use since the last Take and starts over
func (p *peak) Take() uint64 { return p.max.Swap(0) }

// mib gives b in MiB
func mib(b uint64) float64 { return float64(b) / (1 << 20) }

// check the memory a 20k Deployment and 50k ConfigMap capture takes at each stage, run with SETDRIFT_LARGE=1, its slow
// SETDRIFT_LARGE=raw keeps managedFields in the manifests, as the collectors did before CompactManagedFields, to compare
func TestLargeCaptureMemory(t *testing.T) {
	mode := os.Getenv("SETDRIFT_LARGE")
	if mode == "" {
		t.Skip("set SETDRIFT_LARGE=1 to measure a large capture, or raw to keep managedFields in the manifests")
	}
	build := largeObjects(t, 20_000, 50_000, mode != "raw")
	pk := startPeak(t)
	mark(t, pk, "baseline", "")
	objs := build()
	mark(t, pk, "objects alone", "")
	runtime.KeepAlive(objs)
	objs = nil

	p := pipeline.New(fixedCollector{build: build})
	wrap := func(s resource.Stage) resource.Stage {
		if s == nil {
			return nil
		}
		return measured{Stage: s, tb: t, pk: pk}
	}
	p.Redactor, p.Hygiene, p.Ownership, p.Lifecycle, p.Provenance, p.Normalizer =
		wrap(p.Redactor), wrap(p.Hygiene), wrap(p.Ownership), wrap(p.Lifecycle), wrap(p.Provenance), wrap(p.Normalizer)
	start := time.Now()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	snap, err := p.Run(context.Background(), snapshot.Meta{
		ID:         "large",
		CapturedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Cluster:    &snapshotv1alpha1.Cluster{Name: "large"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	mark(t, pk, "snapshot built", fmt.Sprintf("%d resources, %s, %.0f MiB allocated", len(snap.Resources), time.Since(start).Round(time.Millisecond), mib(after.TotalAlloc-before.TotalAlloc)))

	b, err := snapshot.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	mark(t, pk, "marshaled", fmt.Sprintf("protobuf %.0f MiB", mib(uint64(len(b)))))
	b = nil
	_ = b

	es, err := kustomize.DefaultExternalSecrets("auto")
	if err != nil {
		t.Fatal(err)
	}
	if err := (kustomize.Emitter{ExternalSecrets: es}).Emit(snap, filepath.Join(t.TempDir(), "repo")); err != nil {
		t.Fatal(err)
	}
	mark(t, pk, "exported", "")

	other, err := pipeline.New(fixedCollector{build: build}).Run(context.Background(), snapshot.Meta{ID: "other", Cluster: &snapshotv1alpha1.Cluster{Name: "other"}})
	if err != nil {
		t.Fatal(err)
	}
	mark(t, pk, "second snapshot", "")
	res, err := diff.Compare(snap, other, diff.Options{})
	if err != nil {
		t.Fatal(err)
	}
	mark(t, pk, "diffed", fmt.Sprintf("%d identical", res.Identical))
	runtime.KeepAlive(snap)
	runtime.KeepAlive(other)
	var end runtime.MemStats
	runtime.ReadMemStats(&end)
	t.Logf("heap reserved at most %.0f MiB", mib(end.HeapSys))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
