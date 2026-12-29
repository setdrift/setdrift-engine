// tests what sends a snapshot, the user hash export's own choice of objects decides for a watch, the hourly timer and its close-call guard, and requests that always send

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	metadatafake "k8s.io/client-go/metadata/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/emit/exportset"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// aksManifests are acme/shop's objects beside AKS's own, an add-on release's record and the ConfigMap it deploys, both rewritten each time AKS reinstalls the add-on
// {rev} is the release revision and {data} the add-on's ConfigMap value, {color} is the shop's own ConfigMap value
const aksManifests = `apiVersion: v1
kind: Namespace
metadata: {name: shop}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: web, namespace: shop, resourceVersion: "{rev}"}
data: {color: {color}}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: overlay-upgrade-data
  namespace: kube-system
  labels: {kubernetes.azure.com/managedby: aks, helm.sh/chart: overlay-upgrade-data-{rev}}
  annotations: {meta.helm.sh/release-name: aks-managed-overlay-upgrade-data, meta.helm.sh/release-namespace: kube-system}
data: {upgrade: "{data}"}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: sh.helm.release.v1.aks-managed-overlay-upgrade-data.v{rev}
  namespace: kube-system
  labels: {owner: helm, name: aks-managed-overlay-upgrade-data, status: deployed, version: "{rev}"}
data: {release: "H4sIAAAAAAAA{rev}"}
`

// aks takes the release revision, the add-on's value and the shop's color and gives back the manifests
func aks(rev, data, color string) string {
	return strings.NewReplacer("{rev}", rev, "{data}", data, "{color}", color).Replace(aksManifests)
}

// writeInput takes the agent's input directory and manifests and writes them as its only file
func writeInput(t *testing.T, in, manifests string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(in, "shop.yaml"), []byte(manifests), 0o600); err != nil {
		t.Fatal(err)
	}
}

// sent gives back how many snapshots d was handed
func (f *fakeDest) sent() int { return len(f.got) }

// watchSnapshot takes a snapshot as a settled watch does, and drains
func watchSnapshot(ctx context.Context, a *Agent) {
	a.snapshot(ctx, triggerWatch)
	a.Drain(ctx)
}

// check that the AKS add-on's objects are the platform's in the capture and left out of the user hash, so the test below cant pass by leaving out nothing
func TestUserHashLeavesOutPlatform(t *testing.T) {
	a, in := newTestAgent(t, &fakeDest{outcome: Delivered})
	writeInput(t, in, aks("4870", "a", "teal"))
	s, err := a.Capturer.Capture(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var platform []string
	// going through the capture for the platform's objects and any Helm release record
	for _, r := range s.GetResources() {
		if strings.HasPrefix(r.GetName(), "sh.helm.release.v1.") {
			t.Fatalf("the Helm release record %s reached the snapshot's objects", r.GetName())
		}
		if exportset.Platform(r) {
			platform = append(platform, r.GetName())
		}
	}
	if !slices.Contains(platform, "overlay-upgrade-data") {
		t.Fatalf("the AKS add-on's ConfigMap isn't the platform's, platform objects %v", platform)
	}
	kept := exportset.Kept(s)
	if slices.ContainsFunc(kept, func(r *snapshotv1alpha1.Resource) bool { return r.GetName() == "overlay-upgrade-data" }) {
		t.Fatal("the user hash keeps the AKS add-on's ConfigMap")
	}
	if !slices.ContainsFunc(kept, func(r *snapshotv1alpha1.Resource) bool { return r.GetName() == "web" }) {
		t.Fatal("the user hash leaves out the shop's own ConfigMap")
	}
}

// check that an AKS add-on reinstall, a new release revision and a new value in its ConfigMap, sends nothing on a watch, and a change to the shop's own object does
func TestPlatformReleaseBumpSendsNothing(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, in := newTestAgent(t, d)
	ctx := context.Background()
	writeInput(t, in, aks("4870", "a", "teal"))
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	// AKS reinstalls the add-on twice, each time a new record and a new value
	for i, rev := range []string{"4871", "4872"} {
		writeInput(t, in, aks(rev, "b"+rev, "teal"))
		watchSnapshot(ctx, a)
		if d.sent() != 1 {
			t.Fatalf("add-on reinstall %d sent a snapshot, %d sent", i+1, d.sent())
		}
	}
	writeInput(t, in, aks("4872", "b4872", "green"))
	watchSnapshot(ctx, a)
	if d.sent() != 2 {
		t.Fatalf("a change to the shop's ConfigMap sent %d snapshots, want 2", d.sent())
	}
}

// check that adding, changing and deleting a user object each sends on a watch, and adding or deleting a platform object doesnt
func TestAddUpdateDeleteSend(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, in := newTestAgent(t, d)
	ctx := context.Background()
	base := aks("4870", "a", "teal")
	writeInput(t, in, base)
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	cart := "---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: cart, namespace: shop}\ndata: {size: \"3\"}\n"
	addon := "---\napiVersion: v1\nkind: ServiceAccount\nmetadata: {name: ama-logs, namespace: kube-system, labels: {kubernetes.azure.com/managedby: aks}}\n"
	steps := []struct {
		name      string
		manifests string
		sends     bool
	}{
		{"platform add", base + addon, false},
		{"platform delete", base, false},
		{"user add", base + cart, true},
		{"user update", base + strings.Replace(cart, `"3"`, `"4"`, 1), true},
		{"user delete", base, true},
	}
	for _, st := range steps {
		before := d.sent()
		writeInput(t, in, st.manifests)
		watchSnapshot(ctx, a)
		if got := d.sent() > before; got != st.sends {
			t.Fatalf("%s: sent %v, want %v", st.name, got, st.sends)
		}
	}
}

// check that the user hash is the same for two captures of an unchanged cluster, whatever order the objects are in and whatever resourceVersion and status say
func TestUserHashStable(t *testing.T) {
	a, in := newTestAgent(t, &fakeDest{outcome: Delivered})
	ctx := context.Background()
	writeInput(t, in, aks("4870", "a", "teal")+"---\napiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop, resourceVersion: \"7\", generation: 2}\nspec: {replicas: 2}\nstatus: {readyReplicas: 1}\n")
	first, err := a.Capturer.Capture(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// the same cluster a moment later, with only server-kept fields moved
	writeInput(t, in, aks("4870", "a", "teal")+"---\napiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop, resourceVersion: \"9\", generation: 2}\nspec: {replicas: 2}\nstatus: {readyReplicas: 2}\n")
	second, err := a.Capturer.Capture(ctx, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if userHash(first) != userHash(second) {
		t.Fatal("two captures of an unchanged cluster gave two user hashes")
	}
	slices.Reverse(second.Resources)
	if userHash(first) != userHash(second) {
		t.Fatal("the user hash depends on the order the objects were read in")
	}
}

// check that the objects the user hash covers are exactly the snapshot's objects export writes, on every corpus snapshot and the one-sided diff snapshots
// export is run for real and its files read back, so neither side can drift from the other, the restore steps' reference copies under restore/ aside
func TestUserHashAgreesWithExport(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "corpus", "*", "expected", "snapshot.json"))
	more, _ := filepath.Glob(filepath.Join("..", "..", "pkg", "diff", "testdata", "oneside", "*.json"))
	files = append(files, more...)
	if len(files) < 20 {
		t.Fatalf("found %d snapshots, want the corpus", len(files))
	}
	type key struct{ apiVersion, kind, namespace, name string }
	keyOf := func(r *snapshotv1alpha1.Resource) key {
		return key{r.GetApiVersion(), r.GetKind(), r.GetNamespace(), r.GetName()}
	}
	// the AKS capture with its platform objects joins them, since the corpus has none
	a, in := newTestAgent(t, &fakeDest{outcome: Delivered})
	writeInput(t, in, aks("4870", "a", "teal"))
	aksSnap, err := a.Capturer.Capture(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	snaps := map[string]*snapshotv1alpha1.Snapshot{"aks-capture": aksSnap}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s, err := snapshot.UnmarshalInspectJSON(b)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		snaps[f] = s
	}
	leftOut := 0
	for name, s := range snaps {
		inSnap := map[key]bool{}
		for _, r := range s.GetResources() {
			inSnap[keyOf(r)] = true
		}
		hashed := map[key]bool{}
		for _, r := range exportset.Kept(s) {
			hashed[keyOf(r)] = true
		}
		leftOut += len(inSnap) - len(hashed)
		// the hash itself covers only those objects and the finished one-off Jobs by name, the same with everything else taken out
		jobs := oneOffJobs(s)
		ranOnce := slices.DeleteFunc(slices.Clone(s.GetResources()), func(r *snapshotv1alpha1.Resource) bool {
			return r.GetKind() != "Job" || !slices.Contains(jobs, r.GetNamespace()+"/"+r.GetName()+"/"+r.GetSourceUid())
		})
		only := &snapshotv1alpha1.Snapshot{Resources: append(exportset.Kept(s), ranOnce...)}
		if userHash(s) != userHash(only) {
			t.Errorf("%s: the user hash changes with objects export doesnt write", name)
		}
		// and without the finished Jobs it changes, when the snapshot has any
		if len(jobs) > 0 && userHash(s) == userHash(&snapshotv1alpha1.Snapshot{Resources: exportset.Kept(s)}) {
			t.Errorf("%s: the user hash leaves out the finished one-off Jobs %v", name, jobs)
		}
		dir := t.TempDir()
		if err := (kustomize.Emitter{}).Emit(s, dir); err != nil {
			t.Fatalf("%s: export: %v", name, err)
		}
		written := map[key]string{}
		// reading back every file export wrote, keeping the ones that are the snapshot's objects
		err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() || strings.HasSuffix(p, ".md") {
				return err
			}
			// restore/ holds the restore steps' reference copies, like the platform's StorageClasses the claims ask for, which arent applied and are the platform's
			// a change to one is recorded by the next timer snapshot
			if rel, _ := filepath.Rel(dir, p); slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), "restore") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			var m struct {
				APIVersion string            `json:"apiVersion"`
				Kind       string            `json:"kind"`
				Metadata   metav1.ObjectMeta `json:"metadata"`
			}
			// checking if its not one object, like a README or the export info, if so its not one of the snapshot's
			if yaml.Unmarshal(b, &m) != nil {
				return nil
			}
			if k := (key{m.APIVersion, m.Kind, m.Metadata.Namespace, m.Metadata.Name}); inSnap[k] {
				written[k] = p
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for k, p := range written {
			if !hashed[k] {
				t.Errorf("%s: export writes %v to %s, the user hash leaves it out", name, k, p)
			}
		}
		for k := range hashed {
			if written[k] == "" {
				t.Errorf("%s: the user hash covers %v, export doesnt write it", name, k)
			}
		}
	}
	// the corpus has finished Jobs and objects being deleted, the AKS capture the platform's objects
	if leftOut == 0 {
		t.Fatal("the user hash left nothing out of any snapshot")
	}
}

// finishedJob takes a Job's name, uid and extra annotations and gives back a finished Job's manifest, one the export leaves out as ran once
func finishedJob(name, uid, ann string) string {
	return "---\napiVersion: batch/v1\nkind: Job\nmetadata: {name: " + name + ", namespace: shop, uid: " + uid + ann + "}\n" +
		"spec: {template: {spec: {restartPolicy: Never, containers: [{name: migrate, image: acme/shop-migrate:1.4}]}}}\n" +
		"status: {conditions: [{type: Complete, status: \"True\"}]}\n"
}

// check that a one-off Job that finished before the capture still sends on a watch, and again when its run again under the same name
// a Job a CronJob made sends nothing, those come and go on the CronJob's schedule
func TestFinishedJobSends(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, in := newTestAgent(t, d)
	ctx := context.Background()
	base := aks("4870", "a", "teal")
	writeInput(t, in, base)
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	cron := ", annotations: {batch.kubernetes.io/cronjob-scheduled-timestamp: \"2026-12-29T13:00:00Z\"}"
	steps := []struct {
		name      string
		manifests string
		sends     bool
	}{
		{"one-off Job finished", base + finishedJob("migrate", "9d1f-a", ""), true},
		{"the same Job again", base + finishedJob("migrate", "9d1f-a", ""), false},
		{"run again under the same name", base + finishedJob("migrate", "9d1f-b", ""), true},
		{"a CronJob's Job", base + finishedJob("migrate", "9d1f-b", "") + finishedJob("report-29457180", "c4e2-a", cron), false},
		{"the CronJob's next Job", base + finishedJob("migrate", "9d1f-b", "") + finishedJob("report-29457240", "c4e2-b", cron), false},
	}
	for _, st := range steps {
		before := d.sent()
		writeInput(t, in, st.manifests)
		watchSnapshot(ctx, a)
		if got := d.sent() > before; got != st.sends {
			t.Fatalf("%s: sent %v, want %v", st.name, got, st.sends)
		}
	}
}

// check that a Job counts as a CronJob's by the annotation the CronJob controller sets, or by the uncollected CronJob owner the capture names
func TestCronJobRun(t *testing.T) {
	job := func(manifest string, findings ...*snapshotv1alpha1.Finding) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "batch/v1", Kind: "Job", Namespace: "shop", Name: "report-29457180", ManifestJson: manifest, Findings: findings}
	}
	owner := func(kind string) *snapshotv1alpha1.Finding {
		return &snapshotv1alpha1.Finding{Code: "OWNER_NOT_EXPORTED", Message: "controller owner " + kind + " report was not collected (its type was skipped, outside the requested namespaces, or not readable); kept as a top-level object"}
	}
	for _, tc := range []struct {
		name string
		r    *snapshotv1alpha1.Resource
		want bool
	}{
		{"annotation", job(`{"metadata":{"annotations":{"` + cronJobScheduled + `":"2026-12-29T13:00:00Z"}}}`), true},
		{"uncollected CronJob owner", job(`{"metadata":{}}`, owner("CronJob")), true},
		{"another owner", job(`{"metadata":{}}`, owner("Workflow")), false},
		{"one-off", job(`{"metadata":{"annotations":{"team":"shop"}}}`), false},
	} {
		if got := cronJobRun(tc.r); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// check that a snapshot the destination refused for good becomes the baseline, so the same content isnt sealed and refused again on every watch
func TestDroppedContentIsBaseline(t *testing.T) {
	d := &fakeDest{outcome: Drop, err: errors.New("413")}
	a, in := newTestAgent(t, d)
	ctx := context.Background()
	writeInput(t, in, aks("4870", "a", "teal"))
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	if d.sent() != 1 {
		t.Fatalf("%d tries, want the start snapshot's", d.sent())
	}
	// the platform reinstalls its add-on, the user's objects are the ones just refused
	writeInput(t, in, aks("4871", "b", "teal"))
	watchSnapshot(ctx, a)
	if d.sent() != 1 {
		t.Fatal("the refused content was sealed and sent again on a watch")
	}
	// a real change is still tried
	writeInput(t, in, aks("4871", "b", "green"))
	watchSnapshot(ctx, a)
	if d.sent() != 2 {
		t.Fatalf("%d tries after a user change, want 2", d.sent())
	}
}

// check that the timer falls at the cluster's offset each interval, the same across restarts, and the start time stands in without an identity
func TestTimerAlignment(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	offset := 17*time.Minute + 23*time.Second
	cases := []struct{ now, want string }{
		{"2026-12-29T13:05:00Z", "2026-12-29T13:17:23Z"},
		{"2026-12-29T13:17:23Z", "2026-12-29T14:17:23Z"},
		{"2026-12-29T13:59:59Z", "2026-12-29T14:17:23Z"},
	}
	for _, c := range cases {
		if got := nextTimer(at(c.now), time.Hour, offset); !got.Equal(at(c.want)) {
			t.Errorf("at %s the next timer is %s, want %s", c.now, got.Format(time.RFC3339), c.want)
		}
	}
	uid := "0b5e5a6e-acme-shop"
	o := clusterOffset(uid, at("2026-12-29T12:00:00Z"), time.Hour)
	if o != clusterOffset(uid, at("2026-12-30T08:41:00Z"), time.Hour) {
		t.Fatal("the offset moved with the start time")
	}
	if o < 0 || o >= time.Hour || o == clusterOffset("1c7f9d2a-acme-dr", time.Time{}, time.Hour) {
		t.Fatalf("offset %s isn't inside the hour, or two clusters share it", o)
	}
	start := at("2026-12-29T12:34:56Z")
	if got := nextTimer(start, time.Hour, clusterOffset("", start, time.Hour)); !got.Equal(start.Add(time.Hour)) {
		t.Fatalf("without an identity the first timer is %s, want an hour after the start", got)
	}
	// the agent reads the identity from the kube-system namespace, as its fingerprint
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	a.Interval = time.Hour
	kubeSystem := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{"name": "kube-system", "uid": uid}}}
	a.Capturer.Dynamic = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "nodes"}: "NodeList", {Version: "v1", Resource: "namespaces"}: "NamespaceList"}, kubeSystem)
	if got, known := a.timerOffset(context.Background()); got != o || !known {
		t.Fatalf("the agent's offset is %s, want %s from the kube-system UID", got, o)
	}
}

// check that without an identity the first timer comes one interval after the start for an interval that doesnt divide the hour too, like 7 minutes
func TestTimerStartOffsetAnyInterval(t *testing.T) {
	start := time.Date(2026, 12, 29, 12, 34, 56, 0, time.UTC)
	for _, every := range []time.Duration{7 * time.Minute, time.Hour, 25 * time.Hour} {
		if got := nextTimer(start, every, clusterOffset("", start, every)); !got.Equal(start.Add(every)) {
			t.Errorf("every %s the first timer is %s, want %s", every, got, start.Add(every))
		}
	}
}

// check that a change only to the cluster's profile, a node pool's new node, sends at the timer and not on a watch, it isnt an object export writes
func TestProfileChangeSendsAtTimer(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, in := newTestAgent(t, d)
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return now }
	writeInput(t, in, aks("4870", "a", "teal"))
	node := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": name,
			"labels": map[string]any{"node.kubernetes.io/instance-type": "Standard_D4s_v5", "kubernetes.io/os": "linux"}},
			"status": map[string]any{"capacity": map[string]any{"cpu": "4", "memory": "16Gi"}, "nodeInfo": map[string]any{"kubeletVersion": "v1.33.2"}}}}
	}
	nodes := schema.GroupVersionResource{Version: "v1", Resource: "nodes"}
	kinds := map[schema.GroupVersionResource]string{nodes: "NodeList", {Version: "v1", Resource: "namespaces"}: "NamespaceList"}
	kubeSystem := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{"name": "kube-system", "uid": "0b5e5a6e-acme-shop"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, node("aks-nodepool1-0"), kubeSystem)
	a.Capturer.Dynamic = dyn
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	if d.sent() != 1 {
		t.Fatal("the start snapshot wasn't sent")
	}
	before, err := a.Capturer.Capture(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(nodes).Create(ctx, node("aks-nodepool1-1"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	after, err := a.Capturer.Capture(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	// the test only counts if the capture tells the two apart
	if proto.Equal(after.GetInventory(), before.GetInventory()) {
		t.Fatal("the new node didn't change the capture's inventory or profile")
	}
	if userHash(before) != userHash(after) {
		t.Fatal("a new node changed the user hash")
	}
	now = now.Add(10 * time.Minute)
	watchSnapshot(ctx, a)
	if d.sent() != 1 {
		t.Fatalf("a profile-only change sent on a watch, %d sent", d.sent())
	}
	now = now.Add(time.Hour)
	if err := a.timer(ctx, &settle{}); err != nil {
		t.Fatal(err)
	}
	if d.sent() != 2 {
		t.Fatal("the timer didn't send the profile change")
	}
	last := d.got[len(d.got)-1]
	if last.Sequence != 2 {
		t.Fatalf("the timer's snapshot is sequence %d, want 2", last.Sequence)
	}
}

// check that an agent that couldnt read the fingerprint at start moves its timer to the cluster's offset at the next timer snapshot once its known
func TestTimerOffsetOnceKnown(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	a.Interval = time.Hour
	now := time.Date(2026, 12, 29, 12, 34, 56, 0, time.UTC)
	a.Now = func() time.Time { return now }
	slots := &timerSlots{}
	// the fingerprint cant be read at start, so the start time stands in
	if wait := a.nextFull(context.Background(), slots); wait != time.Hour {
		t.Fatalf("the first timer is %s away, want an hour", wait)
	}
	// a snapshot read it since
	uid := "0b5e5a6e-acme-shop"
	a.fingerprint = uid
	now = slots.next
	a.nextFull(context.Background(), slots)
	want := nextTimer(now, time.Hour, clusterOffset(uid, time.Time{}, time.Hour))
	if !slots.next.Equal(want) {
		t.Fatalf("after the fingerprint was read the next timer is %s, want %s at the cluster's offset", slots.next, want)
	}
}

// check that a timer that fires a little before its slot by the wall clock, as the monotonic clock can, sets the next slot an interval on, not the same slot again
func TestTimerSlotStrictlyAfter(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	a.Interval = time.Hour
	a.fingerprint = "0b5e5a6e-acme-shop"
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return now }
	slots := &timerSlots{}
	a.nextFull(context.Background(), slots)
	fired := slots.next
	// the wall clock was slewed back a second while the timer waited
	now = fired.Add(-time.Second)
	a.nextFull(context.Background(), slots)
	if !slots.next.Equal(fired.Add(time.Hour)) {
		t.Fatalf("after the slot at %s fired the next is %s, want an hour on", fired, slots.next)
	}
}

// check that a timer snapshot within 2 minutes of the last timer snapshot is skipped, whatever made the timer fire twice
func TestTimerAfterTimer(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, _ := newTestAgent(t, d)
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 13, 17, 23, 0, time.UTC)
	a.Now = func() time.Time { return now }
	if err := a.timer(ctx, &settle{}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if err := a.timer(ctx, &settle{}); err != nil {
		t.Fatal(err)
	}
	if d.sent() != 1 {
		t.Fatalf("%d timer snapshots a second apart were sent, want 1", d.sent())
	}
	now = now.Add(time.Hour)
	if err := a.timer(ctx, &settle{}); err != nil {
		t.Fatal(err)
	}
	if d.sent() != 2 {
		t.Fatal("the next hour's timer snapshot wasn't sent")
	}
}

// check that a timer snapshot within 2 minutes after a sent watch snapshot is skipped, one later is sent even though nothing changed
func TestTimerCloseCall(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, in := newTestAgent(t, d)
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return now }
	writeInput(t, in, aks("4870", "a", "teal"))
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	now = now.Add(10 * time.Minute)
	writeInput(t, in, aks("4870", "a", "green"))
	watchSnapshot(ctx, a)
	if d.sent() != 2 {
		t.Fatalf("%d sent, want the start and the watch snapshot", d.sent())
	}
	now = now.Add(90 * time.Second)
	if err := a.timer(ctx, &settle{}); err != nil {
		t.Fatal(err)
	}
	if d.sent() != 2 {
		t.Fatal("a timer snapshot 90 seconds after a sent watch snapshot was taken")
	}
	now = now.Add(time.Hour)
	if err := a.timer(ctx, &settle{}); err != nil {
		t.Fatal(err)
	}
	if d.sent() != 3 {
		t.Fatal("the next timer snapshot wasn't sent though nothing changed")
	}
}

// check that a snapshot on request is sent though nothing changed, where a watch's would be skipped
func TestRequestAlwaysSends(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, _ := newTestAgent(t, d)
	ctx := context.Background()
	now := time.Now()
	a.Now = func() time.Time { return now }
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	watchSnapshot(ctx, a)
	if d.sent() != 1 {
		t.Fatal("an unchanged watch snapshot was sent")
	}
	for i := range 2 {
		now = now.Add(minRequestGap + time.Second)
		if err := a.requested(ctx); err != nil {
			t.Fatal(err)
		}
		if d.sent() != 2+i {
			t.Fatalf("request %d with nothing changed sent %d, want %d", i+1, d.sent(), 2+i)
		}
	}
}

// failingStore is a store whose saves fail, as a full volume would
type failingStore struct{ MemoryStore }

func (f *failingStore) Save(context.Context, *State) error {
	return errors.New("no space left on device")
}

// check that lastContent moves only when the destination takes or refuses a snapshot, a failed send or seal leaves it, and an unchanged watch adds no copy behind a waiting one
func TestFailedSendKeepsLastContent(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, in := newTestAgent(t, d)
	ctx := context.Background()
	now := time.Now()
	a.Now = func() time.Time { return now }
	writeInput(t, in, aks("4870", "a", "teal"))
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	teal := a.lastContent
	if teal == "" {
		t.Fatal("a sent snapshot left lastContent empty")
	}
	// the destination is down while the shop changes
	d.outcome, d.err = Retry, errors.New("ingest down")
	writeInput(t, in, aks("4870", "a", "green"))
	watchSnapshot(ctx, a)
	if a.lastContent != teal {
		t.Fatal("a failed send moved lastContent")
	}
	// the same change again adds nothing behind the waiting snapshot
	now = now.Add(time.Hour)
	watchSnapshot(ctx, a)
	if n, _, _ := a.Buffer.Stats(); n != 1 {
		t.Fatalf("%d buffered, want the one waiting", n)
	}
	// refused for good, its content becomes the baseline, so the same content isnt tried again on a watch
	d.outcome, d.err = Drop, errors.New("413")
	now = now.Add(time.Minute)
	a.Drain(ctx)
	if n, _, _ := a.Buffer.Stats(); n != 0 || len(a.pending) != 0 {
		t.Fatalf("%d buffered and %d pending after the refusal, want none", n, len(a.pending))
	}
	if a.lastContent == teal {
		t.Fatal("a refused snapshot didn't become the baseline")
	}
	green := a.lastContent
	d.outcome, d.err = Delivered, nil
	watchSnapshot(ctx, a)
	if a.lastContent != green || len(a.pending) != 0 {
		t.Fatal("the refused content was tried again on a watch")
	}
	// a seal that cant save its chain leaves lastContent too
	a.Store = &failingStore{}
	writeInput(t, in, aks("4870", "a", "blue"))
	watchSnapshot(ctx, a)
	if a.lastContent != green || len(a.pending) != 0 {
		t.Fatal("a failed seal moved lastContent or left a pending snapshot")
	}
}

// check that every watch event that counts signals, a delete the informer missed, delivered as a DeletedFinalStateUnknown tombstone, included
func TestWatchHandlerSignals(t *testing.T) {
	for _, detector := range []bool{false, true} {
		w := &Watcher{Changes: make(chan struct{}, 1)}
		if detector {
			w.Detector = &Detector{MaxObjects: 10}
		}
		h := w.handler("", "ConfigMap", changed)
		obj := partial("ConfigMap", "shop", "web", nil)
		cur := obj.DeepCopy()
		cur.ResourceVersion = "2"
		steps := []struct {
			name  string
			event func()
			want  bool
		}{
			{"initial list", func() { h.OnAdd(obj, true) }, false},
			{"add", func() { h.OnAdd(obj, false) }, true},
			{"resync", func() { h.OnUpdate(obj, obj) }, false},
			{"update", func() { h.OnUpdate(obj, cur) }, true},
			{"delete", func() { h.OnDelete(cur) }, true},
			{"tombstone", func() { h.OnDelete(cache.DeletedFinalStateUnknown{Key: "shop/web", Obj: cur}) }, true},
		}
		for _, st := range steps {
			st.event()
			select {
			case <-w.Changes:
				if !st.want {
					t.Errorf("detector %v: %s signalled", detector, st.name)
				}
			default:
				if st.want {
					t.Errorf("detector %v: %s didn't signal", detector, st.name)
				}
			}
		}
	}
}

// check that the types that change all the time with no meaning are never watched, Nodes because the collector skips them and the network's per-pod records as noisy, and the spec types are
func TestNoisyTypesNotWatched(t *testing.T) {
	verbs := []string{"get", "list", "watch"}
	res := func(name, kind string) metav1.APIResource {
		return metav1.APIResource{Name: name, Kind: kind, Verbs: verbs}
	}
	lists := []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{res("nodes", "Node"), res("configmaps", "ConfigMap"),
			res("endpoints", "Endpoints"), res("resourcequotas", "ResourceQuota"), res("services", "Service")}},
		{GroupVersion: "coordination.k8s.io/v1", APIResources: []metav1.APIResource{res("leases", "Lease")}},
		{GroupVersion: "autoscaling/v2", APIResources: []metav1.APIResource{res("horizontalpodautoscalers", "HorizontalPodAutoscaler")}},
		{GroupVersion: "discovery.k8s.io/v1", APIResources: []metav1.APIResource{res("endpointslices", "EndpointSlice")}},
		{GroupVersion: "cilium.io/v2", APIResources: []metav1.APIResource{res("ciliumendpoints", "CiliumEndpoint"), res("ciliumnodes", "CiliumNode")}},
		{GroupVersion: "crd.projectcalico.org/v1", APIResources: []metav1.APIResource{res("ipamblocks", "IPAMBlock"),
			res("ipamhandles", "IPAMHandle"), res("blockaffinities", "BlockAffinity")}},
	}
	never := []string{"nodes", "leases", "ciliumendpoints", "ciliumnodes", "ipamblocks", "ipamhandles", "blockaffinities"}
	spec := []string{"endpoints", "resourcequotas", "horizontalpodautoscalers", "endpointslices"}
	for _, withDynamic := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		scheme := runtime.NewScheme()
		if err := metav1.AddMetaToScheme(scheme); err != nil {
			t.Fatal(err)
		}
		md := metadatafake.NewSimpleMetadataClient(scheme)
		w := &Watcher{Discovery: &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{Resources: lists}}, Metadata: md, Changes: make(chan struct{}, 1)}
		listKinds := map[schema.GroupVersionResource]string{}
		for _, l := range lists {
			gv, _ := schema.ParseGroupVersion(l.GroupVersion)
			for _, r := range l.APIResources {
				listKinds[gv.WithResource(r.Name)] = r.Kind + "List"
			}
		}
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
		if withDynamic {
			w.Dynamic = dyn
		}
		if err := w.Start(ctx); err != nil {
			t.Fatal(err)
		}
		w.WaitSynced(ctx)
		// the types the informers listed, through either client
		listed := map[string]bool{}
		for _, a := range append(md.Actions(), dyn.Actions()...) {
			if l, ok := a.(k8stesting.ListAction); ok {
				listed[l.GetResource().Resource] = true
			}
		}
		for _, r := range never {
			if listed[r] {
				t.Errorf("dynamic %v: %s is watched", withDynamic, r)
			}
		}
		for _, r := range spec {
			if listed[r] != withDynamic {
				t.Errorf("dynamic %v: %s watched %v", withDynamic, r, listed[r])
			}
		}
		if !listed["configmaps"] {
			t.Errorf("dynamic %v: configmaps isn't watched, the test lists nothing", withDynamic)
		}
		cancel()
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
