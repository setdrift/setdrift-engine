// moves a translated overlay into the namespace of one run, so two runs of a case on one cluster never share a namespace

package compare

import (
	"bytes"
	"fmt"
	"strings"

	"sigs.k8s.io/yaml"
)

// RunLabel is the label every object of a run carries, the cleanup deletes by it
const RunLabel = "setdrift.io/e2e-run"

// NamespacedKinds are the kinds a case may apply, each namespaced, so deleting the run's namespaces deletes everything a run made
// a kind not listed is refused, a cluster-scoped object would outlive the run and could change what the fixture runs
// a claim, or a StatefulSet with its claim templates, isnt listed, its volume outlives the namespace on a Retain class,
// and gt has no fx_* volume record or sweep yet to delete it
var NamespacedKinds = map[string]bool{
	"Service": true, "Ingress": true, "ConfigMap": true, "Deployment": true, "Pod": true, "ServiceAccount": true,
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
		return fmt.Errorf("Ingress %v has tls, GKE would make an SSL certificate the sweep doesnt list", md["name"])
	}
	ann, _ := md["annotations"].(map[string]any)
	for _, k := range unsweptIngressKeys {
		if _, ok := ann[k]; ok {
			return fmt.Errorf("Ingress %v sets %s, an SSL certificate the sweep doesnt list", md["name"], k)
		}
	}
	return nil
}

// CheckSourceManifest takes a case's source manifest and refuses any object of a kind not known to be namespaced, or one that names a namespace
// the runner puts every object in the case's own namespace, a namespace in the manifest would put it somewhere else
func CheckSourceManifest(stream []byte) error {
	n := 0
	for _, doc := range splitDocs(stream) {
		var o map[string]any
		if err := yaml.Unmarshal(doc, &o); err != nil {
			return err
		}
		if len(o) == 0 {
			continue
		}
		n++
		kind, _ := o["kind"].(string)
		md, _ := o["metadata"].(map[string]any)
		if !NamespacedKinds[kind] {
			return fmt.Errorf("%s %v isnt a kind the suite knows is namespaced, so it could outlive the run", kind, md["name"])
		}
		if ns, ok := md["namespace"]; ok {
			return fmt.Errorf("%s %v names namespace %v, the runner gives it the case's", kind, md["name"], ns)
		}
		if err := checkSweepable(o); err != nil {
			return err
		}
	}
	if n == 0 {
		return fmt.Errorf("holds no object")
	}
	return nil
}

// Renamespace takes a multi-document YAML stream, the source namespace, the run's namespace for it and the run's id
// it moves every object of the source namespace into the run's, drops Namespace objects, which the runner makes itself with the run's label, and labels every object with the run
// an object of another namespace, with no namespace, or of a kind not known to be namespaced is refused, since an overlay of a case should only hold the case's namespace
func Renamespace(stream []byte, from, to, run string) ([]byte, error) {
	if err := CheckRunID(run); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(to, Prefix(run)) {
		return nil, fmt.Errorf("namespace %s isnt the run's, it must start %s", to, Prefix(run))
	}
	var out bytes.Buffer
	for _, doc := range splitDocs(stream) {
		var o map[string]any
		if err := yaml.Unmarshal(doc, &o); err != nil {
			return nil, err
		}
		if len(o) == 0 {
			continue
		}
		if o["kind"] == "Namespace" {
			continue
		}
		if kind, _ := o["kind"].(string); !NamespacedKinds[kind] {
			return nil, fmt.Errorf("%s isnt a kind the suite knows is namespaced, so the overlay could change the cluster outside the run", kind)
		}
		if err := checkSweepable(o); err != nil {
			return nil, err
		}
		md, _ := o["metadata"].(map[string]any)
		if md == nil {
			md = map[string]any{}
			o["metadata"] = md
		}
		switch ns, _ := md["namespace"].(string); ns {
		case from:
			md["namespace"] = to
		case "":
			// an object with no namespace is cluster-scoped, or namespaced and left to the default, either way it isnt the run's to apply
			return nil, fmt.Errorf("%s %v has no namespace, a translated overlay of a case may only hold objects of the case's namespace", o["kind"], md["name"])
		default:
			return nil, fmt.Errorf("%s %v is in namespace %s, not the case's %s", o["kind"], md["name"], ns, from)
		}
		labels, _ := md["labels"].(map[string]any)
		if labels == nil {
			labels = map[string]any{}
		}
		labels[RunLabel] = run
		md["labels"] = labels
		b, err := yaml.Marshal(o)
		if err != nil {
			return nil, err
		}
		if out.Len() > 0 {
			out.WriteString("---\n")
		}
		out.Write(b)
	}
	return out.Bytes(), nil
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
