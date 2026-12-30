// tallies what the article 2 harness reads from a cluster, run.sh and lib.sh call it with --apply
// nodes measures reserved and requested CPU and memory per node, diff compares export A with export B, admission says what the cluster changed in a manifest
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"
	"text/tabwriter"

	"k8s.io/apimachinery/pkg/api/resource"

	"setdrift.io/setdrift-engine/pkg/redact"
)

func main() {
	// checking if a subcommand was given, if not the usage is printed
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: tally nodes|diff|admission [flags]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	var err error
	switch os.Args[1] {
	case "nodes":
		nodes := fs.String("nodes", "", "kubectl get nodes -o json")
		pods := fs.String("pods", "", "kubectl get pods -A -o json")
		placeholder := fs.String("placeholder", "a2-placeholder", "namespace of the placeholder Deployment")
		_ = fs.Parse(os.Args[2:])
		var t []nodeRow
		if t, err = measureFiles(*nodes, *pods, *placeholder); err == nil {
			printNodes(os.Stdout, t)
		}
	case "diff":
		a := fs.String("a", "", "snapshot JSON of export A")
		b := fs.String("b", "", "snapshot JSON of export B")
		_ = fs.Parse(os.Args[2:])
		var d exportDiff
		if d, err = diffFiles(*a, *b); err == nil {
			printDiff(os.Stdout, d)
		}
	case "admission":
		sent := fs.String("sent", "", "the object as sent, JSON")
		live := fs.String("live", "", "the object the cluster kept, JSON")
		pod := fs.String("pod", "", "a pod of the object, JSON, compared with its template")
		_ = fs.Parse(os.Args[2:])
		err = admissionFiles(os.Stdout, *sent, *live, *pod)
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	// checking if the subcommand failed, if so its error is a terminal error
	if err != nil {
		fmt.Fprintln(os.Stderr, "tally:", redact.Scrub(err))
		os.Exit(1)
	}
}

// readJSON takes a path and a value and decodes the file into it
func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// node is the part of a node the measure reads
type node struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Status struct {
		Capacity    map[string]string `json:"capacity"`
		Allocatable map[string]string `json:"allocatable"`
		NodeInfo    struct {
			OSImage          string `json:"osImage"`
			KernelVersion    string `json:"kernelVersion"`
			ContainerRuntime string `json:"containerRuntimeVersion"`
			KubeletVersion   string `json:"kubeletVersion"`
		} `json:"nodeInfo"`
	} `json:"status"`
}

// container is the part of a container the measure reads, its requests and whether its a sidecar
type container struct {
	RestartPolicy string `json:"restartPolicy"`
	Resources     struct {
		Requests map[string]string `json:"requests"`
	} `json:"resources"`
}

// pod is the part of a pod the measure reads
type pod struct {
	Metadata struct {
		Namespace       string `json:"namespace"`
		OwnerReferences []struct {
			Kind string `json:"kind"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
	Spec struct {
		NodeName       string            `json:"nodeName"`
		Containers     []container       `json:"containers"`
		InitContainers []container       `json:"initContainers"`
		Overhead       map[string]string `json:"overhead"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

// res is CPU in millicores and memory in MiB, the units of the article's tables
type res struct {
	CPU int64
	Mem int64
}

// add takes another res and returns the sum
func (r res) add(o res) res { return res{r.CPU + o.CPU, r.Mem + o.Mem} }

// parseRes takes a resource map, like requests or capacity, and reads its cpu and memory, a missing or bad value counts as 0
func parseRes(m map[string]string) res {
	var r res
	if q, err := resource.ParseQuantity(m["cpu"]); err == nil {
		r.CPU = q.MilliValue()
	}
	if q, err := resource.ParseQuantity(m["memory"]); err == nil {
		r.Mem = q.Value() / (1 << 20)
	}
	return r
}

// podRequests takes a pod and returns what the scheduler counts for it, as Kubernetes does
// containers and sidecars add up, a regular init container counts only if it alone, with the sidecars started before it, is larger, then the overhead is added
func podRequests(p pod) res {
	var sum, sidecars, initMax res
	for _, c := range p.Spec.Containers {
		sum = sum.add(parseRes(c.Resources.Requests))
	}
	for _, c := range p.Spec.InitContainers {
		r := parseRes(c.Resources.Requests)
		// checking if the init container is a sidecar, if so it runs beside the containers and adds to them
		if c.RestartPolicy == "Always" {
			sidecars = sidecars.add(r)
			continue
		}
		initMax = res{max(initMax.CPU, r.CPU+sidecars.CPU), max(initMax.Mem, r.Mem+sidecars.Mem)}
	}
	sum = sum.add(sidecars)
	return res{max(sum.CPU, initMax.CPU), max(sum.Mem, initMax.Mem)}.add(parseRes(p.Spec.Overhead))
}

// nodeRow is one node of the table, what it is, what it has and what is asked of it
type nodeRow struct {
	Name, Class, Pool, Instance, Zone    string
	OS, Kernel, Runtime, Kubelet         string
	Capacity, Allocatable, Reserved      res
	DaemonSets, Platform, Placeholder    res
	Harness                              res
	DaemonSetPods, PlatformPods, AllPods int
}

// poolLabels are the node labels that name the pool a node came from, on each platform
var poolLabels = []string{"karpenter.sh/nodepool", "eks.amazonaws.com/nodegroup", "kubernetes.azure.com/agentpool", "cloud.google.com/gke-nodepool"}

// measure takes the nodes and pods of a cluster and the namespace of the placeholder, and returns a row per node
// a node is a customer node when a placeholder pod runs on it, or when it is in the pool of one that does, since a platform pod can preempt its placeholder
// any other node, like AKS Automatic's system nodes or a surge node, is "other"
// the DaemonSet requests are summed from the pods actually on each node, platform pods are the rest outside the a2- namespaces of the harness
func measure(nodes []node, pods []pod, placeholder string) []nodeRow {
	rows := map[string]*nodeRow{}
	var order []string
	for _, n := range nodes {
		r := &nodeRow{Name: n.Metadata.Name, Class: "other",
			Instance: n.Metadata.Labels["node.kubernetes.io/instance-type"], Zone: n.Metadata.Labels["topology.kubernetes.io/zone"],
			OS: n.Status.NodeInfo.OSImage, Kernel: n.Status.NodeInfo.KernelVersion,
			Runtime: n.Status.NodeInfo.ContainerRuntime, Kubelet: n.Status.NodeInfo.KubeletVersion,
			Capacity: parseRes(n.Status.Capacity), Allocatable: parseRes(n.Status.Allocatable)}
		for _, l := range poolLabels {
			if v := n.Metadata.Labels[l]; v != "" {
				r.Pool = v
				break
			}
		}
		r.Reserved = res{r.Capacity.CPU - r.Allocatable.CPU, r.Capacity.Mem - r.Allocatable.Mem}
		rows[r.Name] = r
		order = append(order, r.Name)
	}
	for _, p := range pods {
		r, ok := rows[p.Spec.NodeName]
		// checking if the pod is on a known node and still holds its requests, if not it doesnt count
		if !ok || p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" {
			continue
		}
		req := podRequests(p)
		r.AllPods++
		ds := len(p.Metadata.OwnerReferences) > 0 && p.Metadata.OwnerReferences[0].Kind == "DaemonSet"
		// sorting the pod into the column it counts in, the placeholder first since it also marks the customer nodes
		switch {
		case p.Metadata.Namespace == placeholder:
			r.Placeholder = r.Placeholder.add(req)
			r.Class = "customer"
		case strings.HasPrefix(p.Metadata.Namespace, "a2-"):
			r.Harness = r.Harness.add(req)
		case ds:
			r.DaemonSets = r.DaemonSets.add(req)
			r.DaemonSetPods++
		default:
			r.Platform = r.Platform.add(req)
			r.PlatformPods++
		}
	}
	// the pools that hold a placeholder pod, so a node of the same pool whose placeholder a platform pod preempted still counts as a customer node
	customerPools := map[string]bool{}
	for _, r := range rows {
		if r.Class == "customer" && r.Pool != "" {
			customerPools[r.Pool] = true
		}
	}
	out := make([]nodeRow, 0, len(order))
	for _, name := range order {
		r := rows[name]
		// checking if the node lost its placeholder but is in a customer pool, if so it is a customer node
		if r.Class == "other" && customerPools[r.Pool] {
			r.Class = "customer"
		}
		out = append(out, *r)
	}
	// customer nodes first, then by name, so runs compare line by line
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Class != out[j].Class {
			return out[i].Class == "customer"
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// measureFiles takes the paths of the node and pod JSON and measures them
func measureFiles(nodesPath, podsPath, placeholder string) ([]nodeRow, error) {
	var nl struct{ Items []node }
	var pl struct{ Items []pod }
	if err := readJSON(nodesPath, &nl); err != nil {
		return nil, err
	}
	if err := readJSON(podsPath, &pl); err != nil {
		return nil, err
	}
	return measure(nl.Items, pl.Items, placeholder), nil
}

// pct takes a part and a whole and formats the part as a percent of it
func pct(part, whole int64) string {
	if whole == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", float64(part)*100/float64(whole))
}

// printNodes writes the node table, then the totals of the customer nodes as a share of their capacity, the denominator of the article
// the placeholder is shown but left out of the shares, so Autopilot isnt measured differently
func printNodes(w io.Writer, rows []nodeRow) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "node\tclass\tpool\tinstance\tzone\tcapacity m/Mi\treserved m/Mi\tdaemonsets m/Mi (pods)\tplatform m/Mi (pods)\tplaceholder m/Mi\tharness m/Mi\tos\tkernel\truntime\tkubelet")
	var capacity, reserved, ds, platform, ph res
	customers := 0
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d/%d\t%d/%d\t%d/%d (%d)\t%d/%d (%d)\t%d/%d\t%d/%d\t%s\t%s\t%s\t%s\n",
			r.Name, r.Class, r.Pool, r.Instance, r.Zone, r.Capacity.CPU, r.Capacity.Mem, r.Reserved.CPU, r.Reserved.Mem,
			r.DaemonSets.CPU, r.DaemonSets.Mem, r.DaemonSetPods, r.Platform.CPU, r.Platform.Mem, r.PlatformPods,
			r.Placeholder.CPU, r.Placeholder.Mem, r.Harness.CPU, r.Harness.Mem, r.OS, r.Kernel, r.Runtime, r.Kubelet)
		// checking if the node is a customer node, if so it counts in the totals
		if r.Class == "customer" {
			customers++
			capacity, reserved, ds, platform, ph = capacity.add(r.Capacity), reserved.add(r.Reserved), ds.add(r.DaemonSets), platform.add(r.Platform), ph.add(r.Placeholder)
		}
	}
	_ = tw.Flush()
	fmt.Fprintf(w, "\ncustomer nodes: %d, capacity %dm CPU, %d MiB\n", customers, capacity.CPU, capacity.Mem)
	fmt.Fprintf(w, "reserved by the node:      %dm (%s) CPU, %d MiB (%s)\n", reserved.CPU, pct(reserved.CPU, capacity.CPU), reserved.Mem, pct(reserved.Mem, capacity.Mem))
	fmt.Fprintf(w, "DaemonSet requests:        %dm (%s) CPU, %d MiB (%s)\n", ds.CPU, pct(ds.CPU, capacity.CPU), ds.Mem, pct(ds.Mem, capacity.Mem))
	fmt.Fprintf(w, "other platform requests:   %dm (%s) CPU, %d MiB (%s)\n", platform.CPU, pct(platform.CPU, capacity.CPU), platform.Mem, pct(platform.Mem, capacity.Mem))
	fmt.Fprintf(w, "placeholder, subtracted:   %dm CPU, %d MiB\n", ph.CPU, ph.Mem)
}

// snapshot is the part of a setdrift snapshot JSON the diff reads
type snapshot struct {
	Resources []struct {
		Kind       string `json:"kind"`
		Namespace  string `json:"namespace"`
		Name       string `json:"name"`
		Provenance struct {
			Source  string `json:"source"`
			Manager string `json:"manager"`
		} `json:"provenance"`
	} `json:"resources"`
}

// object is one object of an export as the diff keys and reports it
type object struct {
	Key, Kind, Manager string
	Platform           bool
}

// exportDiff is measure 5, the platform objects by kind in A and in B, and the objects B added or lost
type exportDiff struct {
	KindsA, KindsB map[string]int
	Added, Removed []object
}

// objects takes a snapshot and returns its objects by key, kind/namespace/name, with setdrift's classification of who manages them
func objects(s snapshot) map[string]object {
	out := map[string]object{}
	for _, r := range s.Resources {
		key := r.Kind + "/" + r.Namespace + "/" + r.Name
		out[key] = object{Key: key, Kind: r.Kind, Manager: r.Provenance.Manager, Platform: r.Provenance.Source == "SOURCE_PLATFORM"}
	}
	return out
}

// diffExports takes export A and export B and returns what changed, platform objects counted by kind and every object added or removed
func diffExports(a, b snapshot) exportDiff {
	oa, ob := objects(a), objects(b)
	d := exportDiff{KindsA: map[string]int{}, KindsB: map[string]int{}}
	for k, o := range oa {
		if o.Platform {
			d.KindsA[o.Kind]++
		}
		if _, ok := ob[k]; !ok {
			d.Removed = append(d.Removed, o)
		}
	}
	for k, o := range ob {
		if o.Platform {
			d.KindsB[o.Kind]++
		}
		if _, ok := oa[k]; !ok {
			d.Added = append(d.Added, o)
		}
	}
	byKey := func(s []object) { sort.Slice(s, func(i, j int) bool { return s[i].Key < s[j].Key }) }
	byKey(d.Added)
	byKey(d.Removed)
	return d
}

// diffFiles takes the paths of the two snapshot JSON files and diffs them
func diffFiles(a, b string) (exportDiff, error) {
	var sa, sb snapshot
	if err := readJSON(a, &sa); err != nil {
		return exportDiff{}, err
	}
	if err := readJSON(b, &sb); err != nil {
		return exportDiff{}, err
	}
	return diffExports(sa, sb), nil
}

// printDiff writes the platform objects by kind in A and B, then the added objects, platform ones by manager and the rest as installed by you
func printDiff(w io.Writer, d exportDiff) {
	kinds := map[string]bool{}
	ta, tb := 0, 0
	for k, n := range d.KindsA {
		kinds[k] = true
		ta += n
	}
	for k, n := range d.KindsB {
		kinds[k] = true
		tb += n
	}
	names := make([]string, 0, len(kinds))
	for k := range kinds {
		names = append(names, k)
	}
	sort.Strings(names)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "platform objects by kind\tA\tB\tB-A")
	for _, k := range names {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%+d\n", k, d.KindsA[k], d.KindsB[k], d.KindsB[k]-d.KindsA[k])
	}
	fmt.Fprintf(tw, "total\t%d\t%d\t%+d\n", ta, tb, tb-ta)
	_ = tw.Flush()
	fmt.Fprintln(w, "\nadded by the platform, by manager")
	for _, o := range d.Added {
		if o.Platform {
			fmt.Fprintf(w, "  %s  %s\n", o.Manager, o.Key)
		}
	}
	fmt.Fprintln(w, "\nadded, not the platform's (installed by you, or the harness's a2- objects)")
	for _, o := range d.Added {
		if !o.Platform {
			fmt.Fprintf(w, "  %s  %s\n", o.Manager, o.Key)
		}
	}
	fmt.Fprintln(w, "\nremoved")
	for _, o := range d.Removed {
		fmt.Fprintf(w, "  %s  %s\n", o.Manager, o.Key)
	}
}

// ignored are the fields every API server fills in the same way, left out so only what a platform did shows
var ignored = []string{
	"metadata.uid", "metadata.resourceVersion", "metadata.creationTimestamp", "metadata.generation", "metadata.managedFields",
	"metadata.annotations.kubectl.kubernetes.io/last-applied-configuration", "metadata.annotations.deployment.kubernetes.io/revision",
	"metadata.ownerReferences", "metadata.generateName", "metadata.labels.pod-template-hash", "status",
	"spec.progressDeadlineSeconds", "spec.revisionHistoryLimit", "spec.strategy", "spec.updateStrategy",
	"spec.template.metadata.creationTimestamp", "spec.nodeName", "spec.serviceAccount", "spec.serviceAccountName",
	"spec.dnsPolicy", "spec.restartPolicy", "spec.schedulerName", "spec.securityContext", "spec.terminationGracePeriodSeconds",
	"spec.enableServiceLinks", "spec.preemptionPolicy", "spec.priority", "spec.tolerations", "spec.volumes",
	"spec.clusterIP", "spec.clusterIPs", "spec.ipFamilies", "spec.ipFamilyPolicy", "spec.internalTrafficPolicy", "spec.sessionAffinity",
	"spec.volumeMode", "spec.volumeName", "reclaimPolicy", "volumeBindingMode",
	".terminationMessagePath", ".terminationMessagePolicy", ".imagePullPolicy", ".volumeMounts", ".timeoutSeconds",
	".periodSeconds", ".successThreshold", ".failureThreshold", ".scheme", ".protocol", ".matchPolicy", ".namespaceSelector", ".reinvocationPolicy",
}

// isIgnored takes a path and says whether its a field the API server fills in, a leading dot matches the field anywhere
// a pod template of a workload is read as a pod, so spec.template.spec.dnsPolicy is ignored as spec.dnsPolicy is
func isIgnored(path string) bool {
	if rest, ok := strings.CutPrefix(path, "spec.template."); ok && isIgnored(rest) {
		return true
	}
	for _, p := range ignored {
		if strings.HasPrefix(p, ".") {
			if strings.HasSuffix(path, p) || strings.Contains(path, p+".") {
				return true
			}
		} else if path == p || strings.HasPrefix(path, p+".") {
			return true
		}
	}
	return false
}

// change is one field the cluster set differently from what was sent
type change struct {
	Path      string
	Sent, Got any
}

// compare takes what was sent and what the cluster kept and returns every leaf that differs, lists compared by index
func compare(path string, sent, got any, out *[]change) {
	if isIgnored(path) {
		return
	}
	// a side missing where the other has an object or a list is read as an empty one, so each leaf the cluster added shows on its own
	sent, got = emptyLike(sent, got), emptyLike(got, sent)
	sm, sok := sent.(map[string]any)
	gm, gok := got.(map[string]any)
	// checking if both are objects, if so each key is compared
	if sok && gok {
		keys := map[string]bool{}
		for k := range sm {
			keys[k] = true
		}
		for k := range gm {
			keys[k] = true
		}
		for k := range keys {
			compare(join(path, k), sm[k], gm[k], out)
		}
		return
	}
	sl, sok := sent.([]any)
	gl, gok := got.([]any)
	// checking if both are lists, if so each index is compared
	if sok && gok {
		for i := 0; i < max(len(sl), len(gl)); i++ {
			var s, g any
			if i < len(sl) {
				s = sl[i]
			}
			if i < len(gl) {
				g = gl[i]
			}
			compare(fmt.Sprintf("%s[%d]", path, i), s, g, out)
		}
		return
	}
	// a field the cluster added empty is no change
	if sent == nil && isEmpty(got) {
		return
	}
	if !reflect.DeepEqual(sent, got) {
		*out = append(*out, change{path, sent, got})
	}
}

// emptyLike takes a value and the value it is compared with, and gives an empty object or list for a missing value whose other side is one
func emptyLike(v, other any) any {
	if v != nil {
		return v
	}
	switch other.(type) {
	case map[string]any:
		return map[string]any{}
	case []any:
		return []any{}
	}
	return nil
}

// join takes a path and a key and returns the dotted path
func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// isEmpty takes a value and says whether its an empty object or list
func isEmpty(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		return len(t) == 0
	case []any:
		return len(t) == 0
	}
	return false
}

// admissionChanges takes the object as sent, the object the cluster kept, and optionally one of its pods
// it returns what the cluster changed in the object, and in the pod against the pod template, with the pod paths under "pod."
func admissionChanges(sent, live, pod map[string]any) []change {
	var out []change
	compare("", sent, live, &out)
	// checking if a pod was given and the object has a pod template, if so the pod is compared with the template
	if tmpl, ok := dig(sent, "spec", "template").(map[string]any); ok && pod != nil {
		var pc []change
		compare("", tmpl, map[string]any{"metadata": pickLabels(pod), "spec": pod["spec"]}, &pc)
		for _, c := range pc {
			c.Path = "pod." + c.Path
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// dig takes an object and keys and returns the value at that path, nil when its missing
func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// pickLabels takes a pod and returns only its labels and annotations, the metadata a template sets
func pickLabels(pod map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"labels", "annotations"} {
		if v := dig(pod, "metadata", k); v != nil {
			out[k] = v
		}
	}
	return out
}

// admissionFiles takes the paths of the sent object, the live object and an optional pod, and writes each change on a line
func admissionFiles(w io.Writer, sentPath, livePath, podPath string) error {
	var sent, live, pod map[string]any
	if err := readJSON(sentPath, &sent); err != nil {
		return err
	}
	if err := readJSON(livePath, &live); err != nil {
		return err
	}
	if podPath != "" {
		if err := readJSON(podPath, &pod); err != nil {
			return err
		}
	}
	changes := admissionChanges(sent, live, pod)
	fmt.Fprintf(w, "%v/%v: %d changed\n", sent["kind"], dig(sent, "metadata", "name"), len(changes))
	for _, c := range changes {
		s, _ := json.Marshal(c.Sent)
		g, _ := json.Marshal(c.Got)
		fmt.Fprintf(w, "  %s: %s -> %s\n", c.Path, s, g)
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
