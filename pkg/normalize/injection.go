// removes what a mutating webhook added to a bare Pod when it was created, so the export holds the Pod as it was sent
// a Deployment or other workload keeps its template as sent, injection only changes the Pods made from it, so only bare Pods carry it
// the evidence is the webhook's own record of what it added, never a container's name alone

package normalize

import (
	"encoding/json"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// IstioSidecarRemoved is the code of the finding on a Pod whose Istio sidecar injection was left out
const IstioSidecarRemoved = "ISTIO_SIDECAR_REMOVED"

// IstioStatusAnnotation is the annotation Istio's sidecar injector writes on each Pod it injects, naming the containers, volumes and pull secrets it added
const IstioStatusAnnotation = "sidecar.istio.io/status"

// istioStatus is what the status annotation holds, the names of what the injector added in each list of the pod spec
type istioStatus struct {
	InitContainers   []string `json:"initContainers"`
	Containers       []string `json:"containers"`
	Volumes          []string `json:"volumes"`
	ImagePullSecrets []string `json:"imagePullSecrets"`
}

// the labels and annotations the injector adds next to the status annotation, each removed only when no one sent it
// with istio-cni the injector also writes the traffic redirect settings as annotations, for the CNI agent to read
var (
	istioLabels      = []string{"security.istio.io/tlsMode", "service.istio.io/canonical-name", "service.istio.io/canonical-revision"}
	istioAnnotations = []string{IstioStatusAnnotation, "istio.io/rev", "kubectl.kubernetes.io/default-container", "kubectl.kubernetes.io/default-logs-container",
		"sidecar.istio.io/interceptionMode", "traffic.sidecar.istio.io/includeOutboundIPRanges", "traffic.sidecar.istio.io/excludeOutboundIPRanges",
		"traffic.sidecar.istio.io/includeInboundPorts", "traffic.sidecar.istio.io/excludeInboundPorts",
		"traffic.sidecar.istio.io/includeOutboundPorts", "traffic.sidecar.istio.io/excludeOutboundPorts",
		"traffic.sidecar.istio.io/kubevirtInterfaces", "istio.io/reroute-virtual-interfaces", "traffic.sidecar.istio.io/excludeInterfaces"}
	// the scrape annotations the injector points at the sidecar's merged metrics, keyed by their name in ISTIO_PROMETHEUS_ANNOTATIONS
	istioPrometheus = map[string]string{"scrape": "prometheus.io/scrape", "path": "prometheus.io/path", "port": "prometheus.io/port"}
)

// istioSidecar takes a bare Pod and removes what Istio's sidecar injector added, its init and sidecar containers, volumes, pull secrets, labels and annotations
// it also puts back the app's probes and scrape annotations the injector rewrote to go through the sidecar, from the copies the injector keeps in the sidecar's env
// the status annotation is the evidence, and it must be owned by no field manager, so a Pod someone applied with it already set stays as sent
// each listed item goes only when no field manager owns it either, a container the user sent is never removed, whatever its name
func istioSidecar(o *resource.Object) {
	raw, ok := o.GetAnnotations()[IstioStatusAnnotation]
	// checking if the Pod carries the status annotation and the injector wrote it, if not theres nothing Istio added
	if !ok || !injected(o, "metadata", "annotations", IstioStatusAnnotation) {
		return
	}
	var st istioStatus
	// reading what the injector added, an annotation that doesnt parse is no evidence
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return
	}
	spec, _, _ := unstructured.NestedMap(o.Object, "spec")
	// checking if the Pod has no spec, if so theres nothing to remove
	if spec == nil {
		return
	}
	// removing the listed containers first, keeping the sidecar's env, where the injector keeps the probes and scrape annotations it rewrote
	var env []map[string]any
	var removed []string
	for _, list := range []struct {
		field string
		names []string
	}{{"initContainers", st.InitContainers}, {"containers", st.Containers}} {
		// invoking dropInjected to remove the containers, its defined below
		for _, c := range dropInjected(o, spec, list.field, list.names) {
			removed = append(removed, fmt.Sprint(c["name"]))
			env = append(env, items(c, "env")...)
		}
	}
	// invoking dropInjected on the volumes and pull secrets, its defined below
	// a volume a container left still mounts stays, or the Pod would name a volume it doesnt have,
	// and the injector merges its volumes into the Pod by name, so one already there isnt added twice, invoking unmounted which is defined below
	vols := dropInjected(o, spec, "volumes", unmounted(spec, st.Volumes))
	dropInjected(o, spec, "imagePullSecrets", st.ImagePullSecrets)
	// invoking restoreProbes to put back the probes the injector rewrote, its defined below
	probes := restoreProbes(spec, envValue(env, "ISTIO_KUBE_APP_PROBERS"), probePortNames(o))
	o.Object["spec"] = spec

	// removing the labels the injector added that no one sent
	labels := o.GetLabels()
	for _, l := range istioLabels {
		// invoking injected to check if no one sent the label, its defined below
		if _, ok := labels[l]; ok && injected(o, "metadata", "labels", l) {
			delete(labels, l)
		}
	}
	setLabels(o, labels)

	ann := o.GetAnnotations()
	// putting back the scrape annotations the app set, which the injector moved to the sidecar's env and pointed at the sidecar
	var scrape map[string]string
	// reading them, an env var that isnt there or doesnt parse leaves none to put back
	_ = json.Unmarshal([]byte(envValue(env, "ISTIO_PROMETHEUS_ANNOTATIONS")), &scrape)
	for key, a := range istioPrometheus {
		// checking if the app had set it, if so its value goes back, the injector records one the app didnt set as empty
		if v := scrape[key]; v != "" {
			ann[a] = v
			continue
		}
		// checking if no one sent it, if so its the injector's and goes
		if _, ok := ann[a]; ok && injected(o, "metadata", "annotations", a) {
			delete(ann, a)
		}
	}
	// invoking istioListedLeft to check if a container the status annotation lists stayed, someone sent it, its defined below
	// with the status annotation the injector takes the Pod as injected before, removes the listed containers before it renders its template
	// and merges the probes it rewrites into the sidecar's ISTIO_KUBE_APP_PROBERS, without it a second copy of that env var is appended
	listedLeft := istioListedLeft(spec, st)
	// removing the annotations the injector added that no one sent
	for _, a := range istioAnnotations {
		// checking if its the status annotation and a listed container stayed, if so it stays
		if a == IstioStatusAnnotation && listedLeft {
			continue
		}
		// invoking injected to check if no one sent the annotation, its defined below
		if _, ok := ann[a]; ok && injected(o, "metadata", "annotations", a) {
			delete(ann, a)
		}
	}
	o.SetAnnotations(ann)

	// checking if anything was removed, if so a finding says what and that Istio adds it again
	if len(removed) == 0 && len(vols) == 0 {
		return
	}
	msg := fmt.Sprintf("left out what Istio's sidecar injection added (containers %s, %d volumes, its labels and annotations); "+
		"Istio adds them again when the Pod is created in a namespace with injection on", strings.Join(removed, ", "), len(vols))
	// checking if probes were put back, if so the finding says how many
	switch {
	case probes == 1:
		msg += ". The probe Istio pointed at the sidecar is back as the Pod set it"
	case probes > 1:
		msg += fmt.Sprintf(". The %d probes Istio pointed at the sidecar are back as the Pod set them", probes)
	}
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, IstioSidecarRemoved, "%s", msg)
}

// istioListedLeft tells if the pod spec still has a container or init container the status annotation lists
func istioListedLeft(spec map[string]any, st istioStatus) bool {
	for _, list := range []struct {
		field string
		names []string
	}{{"initContainers", st.InitContainers}, {"containers", st.Containers}} {
		for _, c := range items(spec, list.field) {
			name, _ := c["name"].(string)
			// checking if the status annotation lists it
			if containsName(list.names, name) {
				return true
			}
		}
	}
	return false
}

// dropInjected takes a Pod, its spec, a list field and the names a webhook says it added there, removes each item of those names no field manager owns, and gives back the removed items
func dropInjected(o *resource.Object, spec map[string]any, field string, names []string) []map[string]any {
	list, _ := spec[field].([]any)
	// checking if theres nothing to remove
	if len(list) == 0 || len(names) == 0 {
		return nil
	}
	var kept []any
	var removed []map[string]any
	// going through each item, keeping the ones the webhook didnt add
	for _, item := range list {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		// checking if the webhook named it and no one sent it, invoking injectedItem which is defined below
		if m != nil && containsName(names, name) && injectedItem(o, field, name) {
			removed = append(removed, m)
			continue
		}
		kept = append(kept, item)
	}
	// invoking setOrDrop to write back the rest, its defined in defaults.go
	setOrDrop(spec, field, kept)
	return removed
}

// unmounted takes a pod spec and the names of volumes a webhook added, and gives back the ones no container left mounts, invoking mounted which is defined in eksidentity.go
func unmounted(spec map[string]any, names []string) []string {
	var out []string
	for _, n := range names {
		// checking if a container still mounts it, if so it stays
		if !mounted(spec, n) {
			out = append(out, n)
		}
	}
	return out
}

// containsName tells if name is one of names
func containsName(names []string, name string) bool {
	for _, n := range names {
		// checking if this is the name
		if n == name {
			return true
		}
	}
	return false
}

// envValue gives back the value of the first env var of that name, or an empty string
func envValue(env []map[string]any, name string) string {
	for _, e := range env {
		// checking if its the one, if so its value is given back
		if e["name"] == name {
			v, _ := e["value"].(string)
			return v
		}
	}
	return ""
}

// istioProbePort is the port of the sidecar's agent, which the injector points the app's probes at
const istioProbePort = 15020

// probePortNames takes a Pod and gives back the port names a client-side apply sent in its probes, see resource.ProbePortNames
// they come from what the redactor kept, or else from the last-applied annotation itself, as when the normalizer runs alone
// its nil when the Pod has no such record, as one made by kubectl create, server-side apply or Helm, and empty when the record shows no names
func probePortNames(o *resource.Object) map[string]string {
	// checking if the redactor kept the names, if so theyre the ones
	if o.ProbePortNames != nil {
		return o.ProbePortNames
	}
	var m map[string]any
	// checking if the annotation is there and parses as JSON, if not nothing tells the names
	if last, ok := o.GetAnnotations()[lastAppliedKey]; !ok || json.Unmarshal([]byte(last), &m) != nil || m == nil {
		return nil
	}
	return resource.ProbePortNames(m)
}

// restoreProbes takes a pod spec and the ISTIO_KUBE_APP_PROBERS value, a map from each rewritten probe's path to the probe's action as the app set it
// it puts the action back in each probe the injector rewrote and gives back how many it put back
// a probe counts as rewritten only when its httpGet is the sidecar agent's port and one of the paths the map holds
// the injector keeps a named port as its number, so names, from probePortNames, gives the name back to a rewritten probe that was sent with it,
// and with no record, names nil, a probe gets the name of the one port of its container with that number, see namePort
func restoreProbes(spec map[string]any, probers string, names map[string]string) int {
	var actions map[string]map[string]any
	// reading the map, nothing to put back when its not there or doesnt parse
	if probers == "" || json.Unmarshal([]byte(probers), &actions) != nil {
		return 0
	}
	n := 0
	// going through each container left and each of its probes
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			for _, kind := range []string{"readinessProbe", "livenessProbe", "startupProbe"} {
				probe, _ := c[kind].(map[string]any)
				get, _ := probe["httpGet"].(map[string]any)
				path, _ := get["path"].(string)
				port, _ := toInt(get["port"])
				action, ok := actions[path]
				// checking if the injector rewrote this probe, if not its the app's own
				if get == nil || port != istioProbePort || !ok {
					continue
				}
				delete(probe, "httpGet")
				// putting back the app's action, httpGet, tcpSocket or grpc, the probe's timings were never changed
				for _, k := range []string{"httpGet", "tcpSocket", "grpc", "exec"} {
					// checking if the app used this action
					if v, ok := action[k]; ok {
						probe[k] = v
					}
				}
				// invoking namePort to put back the port's name when the probe was sent with one, its defined below
				name, _ := c["name"].(string)
				namePort(c, probe, names, name+"/"+kind)
				n++
			}
		}
	}
	return n
}

// namePort takes a container, one of its probes put back from the injector's copy, the port names from probePortNames, and the probe's key in them, like app/startupProbe
// with a record, it puts the name the probe was sent with back in place of the number when the container has a port of that name and number, and a probe sent with a number keeps it
// with no record, nil names, it puts back the name of the container's one named port with that number, the name stands for the same port either way,
// and when two named ports share the number, or none has it, the number stays, as nothing tells which name was sent
func namePort(c, probe map[string]any, names map[string]string, key string) {
	sent := names[key]
	// checking if theres a record and it shows the probe was sent with no name, if so the number stays
	if names != nil && sent == "" {
		return
	}
	for _, action := range []string{"httpGet", "tcpSocket"} {
		a, _ := probe[action].(map[string]any)
		port, ok := toInt(a["port"])
		// checking if the probe has no numbered port for this action
		if a == nil || !ok {
			continue
		}
		var found []string
		// going through the container's named ports for the ones with this number, and the name sent when theres a record
		for _, p := range items(c, "ports") {
			name, _ := p["name"].(string)
			// checking if its a named port with the probe's number, and the name sent when theres one
			if n, _ := toInt(p["containerPort"]); name != "" && n == port && (sent == "" || name == sent) {
				found = append(found, name)
			}
		}
		// checking if exactly one port matches, if so its name goes in
		if len(found) == 1 {
			a["port"] = found[0]
		}
	}
}

// injectedItem tells if no field manager owns the list item of that name, see injected below
func injectedItem(o *resource.Object, field, name string) bool {
	fp, err := fieldpath.MakePath("spec", field, fieldpath.KeyByFields("name", name))
	// checking if the path couldnt be made, if so theres no proof
	if err != nil {
		return false
	}
	// invoking unownedPath to check, its defined below
	return unownedPath(o, fp)
}

// injected tells if no field manager owns the field at path, which a webhook's own record already says it added
// the API server records managedFields before mutating admission runs, so what a webhook adds belongs to no one
// unlike admissionSet in defaults.go, an object without managedFields counts, like an export from files, since the webhook's record is the evidence
func injected(o *resource.Object, path ...string) bool {
	// invoking ownedOnlyBy with no managers, its defined in karpenter.go
	return ownedOnlyBy(o, nil, path...)
}

// unownedPath tells if no managedFields entry owns fp or anything under it, true when the object has no managedFields
// invoking ownedOnlyByPath with no managers, its defined below
func unownedPath(o *resource.Object, fp fieldpath.Path) bool {
	return ownedOnlyByPath(o, fp, nil)
}

// ownedOnlyByPath tells if no managedFields entry but those of the given managers owns fp or anything under it, true when the object has no managedFields
// an unreadable entry might own it, so it gives back false
func ownedOnlyByPath(o *resource.Object, fp fieldpath.Path, managers map[string]bool) bool {
	// going through each managedFields entry to see if any other owns the field
	for _, e := range o.GetManagedFields() {
		// checking if its one of the managers, if so what it owns doesnt count
		if managers[e.Manager] {
			continue
		}
		// invoking kube.FieldSet to read the entry's fields, its defined in internal/kube/kube.go
		s, err := kube.FieldSet(e)
		// checking if the entry is unreadable, if so it might own the field
		if err != nil {
			return false
		}
		// checking if the entry is empty, if so it owns nothing
		if s == nil {
			continue
		}
		owned := false
		// going through each field the entry owns, looking for fp or one under it, invoking hasPrefix which is defined in managedfields.go
		s.Iterate(func(p fieldpath.Path) {
			// checking if this field is fp or under it
			if hasPrefix(p, fp) {
				owned = true
			}
		})
		// checking if the entry owns it
		if owned {
			return false
		}
	}
	return true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
