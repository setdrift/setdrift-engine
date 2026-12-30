// moves a translated overlay into the namespace of one run, so two runs of a case on one cluster never share a namespace

package compare

import (
	"bytes"
	"strings"

	"sigs.k8s.io/yaml"
)

// RunLabel is the label every object of a run carries, the cleanup deletes by it
const RunLabel = "setdrift.io/e2e-run"

// NamespacedKinds are the kinds a case may apply, each namespaced, so deleting the run's namespaces deletes everything a run made
// a kind not listed is refused, a cluster-scoped object would outlive the run and could change what the fixture runs
// a claim is listed, but only one nothing of the manifest mounts, see checkUnmounted, so its class makes no disk but for the storage-provision probe's, and run.sh refuses a claim whose class binds at once,
// a StatefulSet isnt listed, its claim templates are mounted
var NamespacedKinds = map[string]bool{
	"PersistentVolumeClaim": true,
	"Service":               true, "Ingress": true, "ConfigMap": true, "Deployment": true, "Pod": true, "ServiceAccount": true,
	"BackendConfig": true, "FrontendConfig": true, "ServiceAttachment": true, "ServiceNetworkEndpointGroup": true,
	"TargetGroupBinding": true, "NetworkPolicy": true, "HorizontalPodAutoscaler": true,
	"PodDisruptionBudget": true, "DaemonSet": true, "Job": true, "Role": true, "RoleBinding": true,
}

// unsweptIngressKeys are the Ingress settings that make GKE build or use an SSL certificate, which the sweep doesnt list,
// since a pre-shared one is the user's and the sweep could never tell the two apart
var unsweptIngressKeys = []string{"ingress.gcp.kubernetes.io/pre-shared-cert", "networking.gke.io/managed-certificates"}

// checkSweepable takes an object and refuses an Ingress that would make a cloud resource the sweep doesnt list, an SSL certificate
func checkSweepable(o map[string]any) error {
	if o["kind"] != "Ingress" {
		return nil
	}
	md, _ := o["metadata"].(map[string]any)
	spec, _ := o["spec"].(map[string]any)
	if _, ok := spec["tls"]; ok {
		return Faultf("Ingress %s has tls, GKE would make an SSL certificate the sweep doesnt list", NameOf(md["name"]))
	}
	ann, _ := md["annotations"].(map[string]any)
	for _, k := range unsweptIngressKeys {
		if _, ok := ann[k]; ok {
			return Faultf("Ingress %s sets %s, an SSL certificate the sweep doesnt list", NameOf(md["name"]), k)
		}
	}
	return nil
}

// podKinds are the kinds holding a Pod spec, where at spec or spec.template.spec
var podKinds = map[string]bool{"Pod": true, "Deployment": true, "DaemonSet": true, "Job": true}

// checkUnmounted takes an object of a case's manifest or a translated overlay and refuses a Pod spec mounting a claim, a mounted claim's class makes a disk
// the only Pod that mounts a claim is the storage-provision probe's consumer, which the runner applies itself in lib/probe-azure.sh, never through a manifest or an overlay,
// so a manifest that copies its labels or name is still refused here
func checkUnmounted(o map[string]any) error {
	kind, _ := o["kind"].(string)
	if !podKinds[kind] {
		return nil
	}
	spec, _ := o["spec"].(map[string]any)
	if kind != "Pod" {
		tpl, _ := spec["template"].(map[string]any)
		spec, _ = tpl["spec"].(map[string]any)
	}
	vols, _ := spec["volumes"].([]any)
	for _, v := range vols {
		if m, _ := v.(map[string]any); m["persistentVolumeClaim"] != nil || m["ephemeral"] != nil {
			md, _ := o["metadata"].(map[string]any)
			return Faultf("%s %s mounts a claim, whose class would make a disk, a case's claims are never mounted", NameOf(kind), NameOf(md["name"]))
		}
	}
	return nil
}

// RunClass takes the case's namespace for a run and a translated StorageClass's name, and gives back the name the class is applied as,
// the namespace and its own name, so it never meets a class of the cluster, of another case or of another run
func RunClass(ns, name string) string { return ns + "-" + name }

// ClassNameKey is the annotation a class applied as RunClass keeps its own name under, which the storage normalizers read back
const ClassNameKey = "setdrift.io/e2e-class"

// NamespaceLabel is the label a class applied as RunClass carries, the case's namespace, which the case's cleanup deletes its classes by
const NamespaceLabel = "setdrift.io/e2e-namespace"

// defaultClassKeys are the annotations that mark a StorageClass the default, https://kubernetes.io/docs/tasks/administer-cluster/change-default-storage-class/ read 2026-12-30
var defaultClassKeys = []string{"storageclass.kubernetes.io/is-default-class", "storageclass.beta.kubernetes.io/is-default-class"}

// CheckSourceManifest takes a case's source manifest and refuses any object of a kind not known to be namespaced, or one that names a namespace
// the runner puts every object in the case's own namespace, a namespace in the manifest would put it somewhere else
func CheckSourceManifest(stream []byte) error {
	n := 0
	for i, doc := range splitDocs(stream) {
		var o map[string]any
		if err := yaml.Unmarshal(doc, &o); err != nil {
			return Within(err, "decoding document %d of the manifest", i+1)
		}
		if len(o) == 0 {
			continue
		}
		n++
		kind, _ := o["kind"].(string)
		md, _ := o["metadata"].(map[string]any)
		if !NamespacedKinds[kind] {
			return Faultf("%s %s isnt a kind the suite knows is namespaced, so it could outlive the run", NameOf(kind), NameOf(md["name"]))
		}
		if ns, ok := md["namespace"]; ok {
			return Faultf("%s %s names namespace %s, the runner gives it the case's", NameOf(kind), NameOf(md["name"]), NameOf(ns))
		}
		if err := checkSweepable(o); err != nil {
			return err
		}
		if err := checkUnmounted(o); err != nil {
			return err
		}
	}
	if n == 0 {
		return Faultf("holds no object")
	}
	return nil
}

// Renamespace takes a multi-document YAML stream, the source namespace, the run's namespace for it and the run's id
// it moves every object of the source namespace into the run's, drops Namespace objects, which the runner makes itself with the run's label, and labels every object with the run
// an object of another namespace, with no namespace, or of a kind not known to be namespaced is refused, since an overlay of a case should only hold the case's namespace
// a StorageClass is the one cluster-scoped kind it takes, applied as RunClass, never marked default, so the cluster's own classes and its default stay as they were,
// and the overlay's claims follow it: a claim naming it names the run's class, and a claim naming none names the class the overlay marked default, which would have served it
func Renamespace(stream []byte, from, to, run string) ([]byte, error) {
	if err := CheckRunID(run); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(to, Prefix(run)) {
		return nil, Faultf("namespace %s isnt the run's, it must start %s", NameOf(to), Prefix(run))
	}
	var objs []map[string]any
	for i, doc := range splitDocs(stream) {
		var o map[string]any
		if err := yaml.Unmarshal(doc, &o); err != nil {
			return nil, Within(err, "decoding document %d of the overlay", i+1)
		}
		if len(o) == 0 || o["kind"] == "Namespace" {
			continue
		}
		objs = append(objs, o)
	}
	// the overlay's classes first, renamed for the run, so its claims can follow them
	classes := map[string]string{}
	marked := ""
	for _, o := range objs {
		if o["kind"] != "StorageClass" {
			continue
		}
		md := meta(o)
		name, _ := md["name"].(string)
		if name == "" {
			return nil, Faultf("a StorageClass of the overlay has no name")
		}
		if _, ok := md["namespace"]; ok {
			return nil, Faultf("StorageClass %s names a namespace, which a cluster-scoped class has none of", NameOf(name))
		}
		// a class that binds at once would make its claims' disks, a case's claims have no Pod, so only one that waits for a consumer makes none
		if o["volumeBindingMode"] != "WaitForFirstConsumer" {
			return nil, Faultf("StorageClass %s binds %v, not WaitForFirstConsumer, so its claims would make disks, which no case does", NameOf(name), NameOf(orImmediate(o["volumeBindingMode"])))
		}
		// a class that keeps its disks would leave the storage-provision probe's disk behind once its claim goes, the API server's default, unset, is Delete
		if rp, set := o["reclaimPolicy"]; set && rp != "Delete" {
			return nil, Faultf("StorageClass %s reclaims %v, not Delete, so a disk made for its claims would outlive the run", NameOf(name), NameOf(rp))
		}
		classes[name] = RunClass(to, name)
		md["name"] = classes[name]
		ann, _ := md["annotations"].(map[string]any)
		if ann == nil {
			ann = map[string]any{}
			md["annotations"] = ann
		}
		ann[ClassNameKey] = name
		for _, k := range defaultClassKeys {
			if ann[k] == "true" {
				if marked != "" && marked != classes[name] {
					return nil, Faultf("the overlay marks two classes default, %s and %s", NameOf(marked), NameOf(classes[name]))
				}
				marked = classes[name]
			}
			delete(ann, k)
		}
	}
	var out bytes.Buffer
	for i, o := range objs {
		kind, _ := o["kind"].(string)
		if kind != "StorageClass" && !NamespacedKinds[kind] {
			return nil, Faultf("%s isnt a kind the suite knows is namespaced, so the overlay could change the cluster outside the run", NameOf(kind))
		}
		if err := checkSweepable(o); err != nil {
			return nil, err
		}
		if err := checkUnmounted(o); err != nil {
			return nil, err
		}
		md := meta(o)
		if kind != "StorageClass" {
			switch ns, _ := md["namespace"].(string); ns {
			case from:
				md["namespace"] = to
			case "":
				// an object with no namespace is cluster-scoped, or namespaced and left to the default, either way it isnt the run's to apply
				return nil, Faultf("%s %s has no namespace, a translated overlay of a case may only hold objects of the case's namespace", NameOf(o["kind"]), NameOf(md["name"]))
			default:
				return nil, Faultf("%s %s is in namespace %s, not the case's %s", NameOf(o["kind"]), NameOf(md["name"]), NameOf(ns), NameOf(from))
			}
		}
		if kind == "PersistentVolumeClaim" {
			spec, _ := o["spec"].(map[string]any)
			if spec == nil {
				spec = map[string]any{}
				o["spec"] = spec
			}
			switch cls, set := spec["storageClassName"].(string); {
			case set && classes[cls] != "":
				spec["storageClassName"] = classes[cls]
			case spec["storageClassName"] == nil && marked != "":
				// a claim naming no class is served by the default class, and the overlay's would be the newest default
				spec["storageClassName"] = marked
			}
		}
		labels, _ := md["labels"].(map[string]any)
		if labels == nil {
			labels = map[string]any{}
		}
		labels[RunLabel] = run
		if kind == "StorageClass" {
			labels[NamespaceLabel] = to
		}
		md["labels"] = labels
		b, err := yaml.Marshal(o)
		if err != nil {
			return nil, Within(err, "encoding object %d of the overlay", i+1)
		}
		if out.Len() > 0 {
			out.WriteString("---\n")
		}
		out.Write(b)
	}
	return out.Bytes(), nil
}

// orImmediate gives back a class's binding mode, Immediate, the API server's default, when it sets none
func orImmediate(v any) any {
	if v == nil {
		return "Immediate"
	}
	return v
}

// meta gives back an object's metadata, made when it has none
func meta(o map[string]any) map[string]any {
	md, _ := o["metadata"].(map[string]any)
	if md == nil {
		md = map[string]any{}
		o["metadata"] = md
	}
	return md
}

// splitDocs takes a YAML stream and gives back its documents
func splitDocs(b []byte) [][]byte {
	var out [][]byte
	var cur []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimRight(line, " ") == "---" {
			out = append(out, []byte(strings.Join(cur, "\n")))
			cur = nil
			continue
		}
		cur = append(cur, line)
	}
	return append(out, []byte(strings.Join(cur, "\n")))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
