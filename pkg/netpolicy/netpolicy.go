// Package netpolicy tells whether a cluster enforces NetworkPolicies, and with which engine
// a NetworkPolicy applies on any cluster, but only does anything where a network policy engine runs, and whether one runs is a cluster setting
// so a migration from a cluster that enforces to one that doesnt leaves every policy applied but unenforced, which export and verify look for
package netpolicy

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/imageref"
)

// the values Enforcement takes besides an engine's name
const (
	// None means the cluster's system workloads were read and no engine enforces policies
	None = "none"
	// Unknown means they couldnt be read, so theres no telling
	Unknown = ""
)

// engineNamespaces are where the engines run, the ones to read for Detect
// OVN-Kubernetes runs in ovn-kubernetes, as its manifests and chart install it, or openshift-ovn-kubernetes on OpenShift
var engineNamespaces = []string{"kube-system", "calico-system", "ovn-kubernetes", "openshift-ovn-kubernetes"}

// ovnNamespaces are the namespaces read only for OVN-Kubernetes
var ovnNamespaces = []string{"ovn-kubernetes", "openshift-ovn-kubernetes"}

// Namespaces gives back where the engines run, the namespaces to read for Detect, a copy the caller may change
func Namespaces() []string { return slices.Clone(engineNamespaces) }

// Optional takes one of Namespaces and tells if its read only for OVN-Kubernetes, so a caller refused there still has an engine it found elsewhere, and a cluster without OVN-Kubernetes isnt held to reading it
func Optional(ns string) bool { return slices.Contains(ovnNamespaces, ns) }

// VPCCNIConfigMap is the EKS VPC CNI's settings in kube-system, it switches the policy agent on, and on EKS Auto Mode its the only switch
const VPCCNIConfigMap = "amazon-vpc-cni"

// VPCCNI is the name Detect gives the EKS VPC CNI's policy agent, its switched on in aws-node or its ConfigMap rather than found by a DaemonSet of its own
const VPCCNI = "the EKS VPC CNI's network policy agent"

// engines are the DaemonSets of network policy engines, by name, and the engine each one is
// aws-node is the EKS VPC CNI, checked on its own below, since its policy agent can be off
var engines = map[string]string{
	"calico-node":  "Calico",
	"canal":        "Canal",
	"cilium":       "Cilium",
	"anetd":        GKEDataplaneV2,
	"azure-npm":    "Azure Network Policy Manager",
	"antrea-agent": "Antrea",
	"kube-router":  "kube-router",
	"weave-net":    "Weave Net",
	"kindnet":      "kindnet",
	// OVN-Kubernetes's node DaemonSet, upstream and on OpenShift, which also names it ovnkube-node-dpu-host or ovnkube-node-smart-nic on those nodes
	"ovnkube-node":           OVNKubernetes,
	"ovnkube-node-dpu-host":  OVNKubernetes,
	"ovnkube-node-smart-nic": OVNKubernetes,
}

// OVNKubernetes is the name Detect gives OVN-Kubernetes
const OVNKubernetes = "OVN-Kubernetes"

// kindnetPolicySince is the first kindnetd image tag date of kind's that enforces NetworkPolicies, the one kind v0.24.0 ships
// kind's tags read vYYYYMMDD-commit, an older one only routes, a tag of another shape, like the standalone kindnet's v1.8.0, enforces
const kindnetPolicySince = "20240813"

// Detect takes a cluster's objects and gives back the engines enforcing NetworkPolicies among its DaemonSets and the VPC CNI's ConfigMap, joined by ", ", or None when none does
// objs must hold what Namespaces have, a caller that couldnt read them gives back Unknown itself
func Detect(objs []*unstructured.Unstructured) string {
	var found []string
	// going over the objects, looking for engines
	for _, o := range objs {
		// checking if its outside the engines' namespaces, if so an engine's name there is an app's and not the cluster's
		if !slices.Contains(engineNamespaces, o.GetNamespace()) {
			continue
		}
		// checking if its a DaemonSet or a ConfigMap, the two places an engine shows
		switch o.GetKind() {
		case "DaemonSet":
			name := o.GetName()
			// checking if a live DaemonSet runs no ready Pods, if so its engine doesnt enforce yet, like GKE's calico-node before the nodes are recreated
			// a snapshot's DaemonSet has no status, export drops it, so there it counts by being there
			if ready, ok, _ := unstructured.NestedInt64(o.Object, "status", "numberReady"); ok && ready == 0 {
				continue
			}
			// checking if its the VPC CNI, if so its policy agent decides
			if name == "aws-node" {
				// invoking vpcCNIAgentOn to tell if the agent is switched on, its defined below
				if vpcCNIAgentOn(o) {
					found = append(found, VPCCNI)
				}
				continue
			}
			// checking if its kube-router with its firewall switched off, if so it routes but doesnt enforce, invoking args for that, its defined below
			if name == "kube-router" && slices.ContainsFunc(args(o), func(a string) bool { return a == "--run-firewall=false" }) {
				continue
			}
			// checking if its kindnet that doesnt enforce, an image of kind's from before it did or its policies switched off, invoking kindnetEnforces for that, its defined below
			if name == "kindnet" && !kindnetEnforces(o) {
				continue
			}
			// checking if its a known engine's DaemonSet, if so the engine is found
			if e := engines[name]; e != "" {
				found = append(found, e)
			}
		case "ConfigMap":
			// checking if its the VPC CNI's ConfigMap in kube-system, EKS Auto Mode and the VPC CNI add-on switch the policy controller on there
			if o.GetName() == VPCCNIConfigMap && o.GetNamespace() == "kube-system" {
				v, _, _ := unstructured.NestedString(o.Object, "data", "enable-network-policy-controller")
				// checking if the controller is switched on, in any case
				if strings.EqualFold(v, "true") {
					found = append(found, VPCCNI)
				}
			}
		}
	}
	// checking if no engine was found, if so the cluster enforces no policies
	if len(found) == 0 {
		return None
	}
	// sorting and dropping repeats, the VPC CNI can be found by its DaemonSet and its ConfigMap both
	slices.Sort(found)
	return strings.Join(slices.Compact(found), ", ")
}

// Idle takes a cluster's objects and gives back the engines installed among its live DaemonSets that run no ready Pods yet, like GKE's calico-node before its nodes are recreated
func Idle(objs []*unstructured.Unstructured) []string {
	var out []string
	// going over the objects, looking for idle engines
	for _, o := range objs {
		// checking if its anything other than a DaemonSet in the engines' namespaces, if so its skipped
		if o.GetKind() != "DaemonSet" || !slices.Contains(engineNamespaces, o.GetNamespace()) {
			continue
		}
		// checking if its a known engine with a status and no ready Pods
		if ready, ok, _ := unstructured.NestedInt64(o.Object, "status", "numberReady"); ok && ready == 0 && engines[o.GetName()] != "" {
			out = append(out, engines[o.GetName()])
		}
	}
	// sorting and dropping repeats, so each engine is named once
	slices.Sort(out)
	return slices.Compact(out)
}

// versionContainers are the DaemonSets whose image tag is their engine's version, and the container to read it from
// GKE Dataplane V2 isnt here, Google ties what it enforces to the GKE release rather than to anetd's image, so its version is the server's
var versionContainers = map[string]string{
	"calico-node": "calico-node",
	"canal":       "calico-node",
	"cilium":      "cilium-agent",
	// Antrea's release manifests and chart tag its agent image with the release, like antrea/antrea-agent-ubuntu:v2.7.0, before v2.0 antrea/antrea-ubuntu:v1.13.0
	"antrea-agent": "antrea-agent",
}

// GKEDataplaneV2 is the name Detect gives GKE Dataplane V2, whose version is GKE's
const GKEDataplaneV2 = "GKE Dataplane V2"

// Versions takes a cluster's objects and the API server's gitVersion and gives back each engine Detect would name with its version, keyed by engine
// the version is the engine's image tag, like v3.31.4, or the server's for GKE Dataplane V2, like v1.36.0-gke.4447000
// its empty when it cant be read, an image with only a digest, a tag like latest or a mirror's own, Calico Enterprise's cnx-node or Isovalent's -cee builds, whose versions arent upstream's
// image names the image each version was read from, keyed the same, for a message about one that couldnt be read
func Versions(objs []*unstructured.Unstructured, serverVersion string) (versions, images map[string]string) {
	versions, images = map[string]string{}, map[string]string{}
	// going over the objects, looking for the engines' DaemonSets
	for _, o := range objs {
		// checking if its anything other than a DaemonSet in the engines' namespaces, if so its skipped
		if o.GetKind() != "DaemonSet" || !slices.Contains(engineNamespaces, o.GetNamespace()) {
			continue
		}
		// checking if a live DaemonSet runs no ready Pods, if so Detect skips it and so does this
		if ready, ok, _ := unstructured.NestedInt64(o.Object, "status", "numberReady"); ok && ready == 0 {
			continue
		}
		e := engines[o.GetName()]
		// checking if its GKE Dataplane V2, if so its version is the server's
		if e == GKEDataplaneV2 {
			// invoking release to keep it only when it parses, its defined below
			versions[e], images[e] = release(serverVersion), "the GKE version "+serverVersion
			continue
		}
		name, ok := versionContainers[o.GetName()]
		// checking if its an engine whose version isnt read, if so its skipped
		if !ok {
			continue
		}
		cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
		// going over the Pod template's containers, looking for the engine's own
		for _, c := range cs {
			cm, _ := c.(map[string]any)
			img, _ := cm["image"].(string)
			// checking if its another container, if so its skipped
			if cm["name"] != name {
				continue
			}
			// invoking imageTag for the version the image carries, its defined below
			versions[e], images[e] = imageTag(img), img
		}
	}
	return versions, images
}

// settingsConfigMap is one engine's settings ConfigMap and the keys of it the policy table reads
type settingsConfigMap struct {
	// namespace is the ConfigMap's, kube-system when empty
	namespace string
	// name is the ConfigMap's
	name string
	// keys are the ones read
	keys []string
	// read takes the ConfigMap's data and the keys and gives back the settings among them, false when the data cant be told from, empty for a flat ConfigMap whose keys are the settings
	read func(data map[string]string, keys []string) (map[string]string, bool)
}

// ns gives back the ConfigMap's namespace
func (cm settingsConfigMap) ns() string { return cmp.Or(cm.namespace, "kube-system") }

// settingsConfigMaps are the ConfigMaps that hold an engine's settings, and the keys of them the policy table reads, by engine
// Cilium's chart writes its agent's flags to cilium-config, like enable-k8s-cluster-network-policy, which switches ClusterNetworkPolicy on
// Antrea's controller reads its feature gates from antrea-controller.conf in antrea-config, a file of YAML, so its keys are written featureGates.<gate>
// OpenShift's OVN-Kubernetes reads ovnkube.conf in ovnkube-config, an ini file, upstream's takes the same setting as a flag or ovnkube.sh's env on ovnkube-node instead, which Settings reads too
var settingsConfigMaps = map[string]settingsConfigMap{
	"Cilium":      {name: "cilium-config", keys: []string{"enable-k8s-cluster-network-policy"}},
	"Antrea":      {name: "antrea-config", keys: []string{AntreaGate + "AdminNetworkPolicy", AntreaGate + "ClusterNetworkPolicy"}, read: antreaGates},
	OVNKubernetes: {namespace: openShiftOVN, name: "ovnkube-config", keys: []string{OVNANPSetting}, read: ovnConf},
}

// AntreaGate starts each Antrea setting the policy table reads, the controller's feature gate it names follows it
const AntreaGate = "featureGates."

// AntreaAllAlpha is what antreaGates gives for a gate antrea-controller.conf doesnt set while it turns AllAlpha on, which turns on the gates in alpha in that release, and which gates those are depends on the release, so its neither true nor false
const AntreaAllAlpha = "unset, with AllAlpha turned on"

// OVNANPSetting is OVN-Kubernetes's setting that turns AdminNetworkPolicy and BaselineAdminNetworkPolicy on, a key of ovnkube.conf's [ovnkubernetesfeature] and a flag of ovnkube
const OVNANPSetting = "enable-admin-network-policy"

// ovnANPEnv is the env ovnkube.sh turns into --enable-admin-network-policy, only when its exactly true
const ovnANPEnv = "OVN_ADMIN_NETWORK_POLICY_ENABLE"

// OVNEnvFrom is what Settings gives for OVN-Kubernetes's setting when ovnkube-node takes its env from another object, which isnt read, so its neither true nor false
const OVNEnvFrom = "taken from another object"

// openShiftOVN is OpenShift's namespace for OVN-Kubernetes, where its settings are in ovnkube-config rather than on ovnkube-node
const openShiftOVN = "openshift-ovn-kubernetes"

// SettingsConfigMap takes an engine and gives back the ConfigMap that holds its settings, empty when SetDrift reads none for it
func SettingsConfigMap(engine string) string { return settingsConfigMaps[engine].name }

// SettingsNamespace takes an engine and gives back the namespace of its settings ConfigMap
func SettingsNamespace(engine string) string { return settingsConfigMaps[engine].ns() }

// SettingsPlace takes an engine and says where its settings are, for a message, like kube-system/cilium-config
func SettingsPlace(engine string) string {
	cm := settingsConfigMaps[engine]
	// checking if its OVN-Kubernetes, if so its settings are on ovnkube-node too
	if engine == OVNKubernetes {
		return "ovnkube-node's flags or " + cm.ns() + "/" + cm.name
	}
	return cm.ns() + "/" + cm.name
}

// SettingsConfigMapFor takes an engine and the DaemonSets read, and gives back the namespace and name of the settings ConfigMap to read, empty when there isnt one or it isnt needed
// OVN-Kubernetes needs ovnkube-config only on OpenShift, upstream its settings are on ovnkube-node
func SettingsConfigMapFor(engine string, objs []*unstructured.Unstructured) (string, string) {
	cm, ok := settingsConfigMaps[engine]
	// checking if SetDrift reads no settings for it, or its OVN-Kubernetes without OpenShift's ovnkube-node, if so none is needed
	if !ok || (engine == OVNKubernetes && !slices.ContainsFunc(objs, func(o *unstructured.Unstructured) bool {
		return o.GetKind() == "DaemonSet" && o.GetNamespace() == openShiftOVN && engines[o.GetName()] == OVNKubernetes
	})) {
		return "", ""
	}
	return cm.ns(), cm.name
}

// IsSettingsConfigMap takes a ConfigMap's name and tells if its one of an engine's settings ConfigMaps, for export to keep it
func IsSettingsConfigMap(name string) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(settingsConfigMaps)), func(cm settingsConfigMap) bool { return cm.name == name })
}

// SettingKeys takes an engine and gives back the keys of its settings ConfigMap that Settings reads, for the policy table's check that it names real ones
func SettingKeys(engine string) []string { return slices.Clone(settingsConfigMaps[engine].keys) }

// Settings takes a cluster's objects and gives back the settings Detect's engines run with, keyed by engine and then by key, from each engine's settings ConfigMap, and for OVN-Kubernetes ovnkube-node's flags and env
// an engine whose ConfigMap isnt among the objects, or whose data cant be told from, like a snapshot that kept only its keys, is missing, so its settings read as unknown, and a key the ConfigMap doesnt have is missing from the engine's
func Settings(objs []*unstructured.Unstructured) map[string]map[string]string {
	out := map[string]map[string]string{}
	// going over the objects, looking for the engines' ConfigMaps
	for _, o := range objs {
		// checking if its anything other than a ConfigMap, if so its skipped
		if o.GetKind() != "ConfigMap" {
			continue
		}
		// going over the engines, looking for the one this ConfigMap is
		for e, cm := range settingsConfigMaps {
			if o.GetName() != cm.name || o.GetNamespace() != cm.ns() {
				continue
			}
			data, _, _ := unstructured.NestedStringMap(o.Object, "data")
			// checking if the engine's ConfigMap is a file to read, if so invoking its read, like antreaGates, its defined below
			if cm.read != nil {
				if got, ok := cm.read(data, cm.keys); ok {
					out[e] = got
				}
				continue
			}
			got := map[string]string{}
			// keeping only the keys the policy table reads
			for _, k := range cm.keys {
				if v, ok := data[k]; ok {
					got[k] = v
				}
			}
			out[e] = got
		}
	}
	// invoking ovnSettings to add what ovnkube-node says, its defined below
	ovnSettings(objs, out)
	return out
}

// ovnSettings takes a cluster's objects and the settings read so far, and adds OVN-Kubernetes's from its ovnkube-node DaemonSets
// a flag beats ovnkube.conf, as ovnkube reads them, then ovnkube.sh's env, which it turns into the flag only when its exactly true
// upstream's ovnkube-node is where the setting is, so one without it reads as off by default, while OpenShift's still needs ovnkube-config
func ovnSettings(objs []*unstructured.Unstructured, out map[string]map[string]string) {
	val, set, upstream := "", false, false
	// going over the DaemonSets of OVN-Kubernetes in its namespaces
	for _, o := range objs {
		if o.GetKind() != "DaemonSet" || !slices.Contains(ovnNamespaces, o.GetNamespace()) || engines[o.GetName()] != OVNKubernetes {
			continue
		}
		upstream = upstream || o.GetNamespace() != openShiftOVN
		// invoking ovnDaemonSetSetting for what this one says, its defined below
		if v, ok := ovnDaemonSetSetting(o); ok && !set {
			val, set = v, true
		}
	}
	// checking if a DaemonSet set it, if so that beats ovnkube.conf
	if set {
		if out[OVNKubernetes] == nil {
			out[OVNKubernetes] = map[string]string{}
		}
		out[OVNKubernetes][OVNANPSetting] = val
		return
	}
	// checking if its upstream's and nothing else was read, if so the setting is missing, which is off
	if upstream && out[OVNKubernetes] == nil {
		out[OVNKubernetes] = map[string]string{}
	}
}

// ovnDaemonSetSetting takes an ovnkube-node DaemonSet and gives back what its flags or env say for enable-admin-network-policy, and whether they say anything
func ovnDaemonSetSetting(o *unstructured.Unstructured) (string, bool) {
	// going over every word of its commands and args, a script given to a shell included, invoking args for them, its defined below
	for _, a := range args(o) {
		for _, w := range strings.Fields(a) {
			// checking if its the flag, alone or with a value
			switch {
			case w == "--"+OVNANPSetting:
				return "true", true
			case strings.HasPrefix(w, "--"+OVNANPSetting+"="):
				return boolWord(strings.TrimPrefix(w, "--"+OVNANPSetting+"=")), true
			}
		}
	}
	cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	// going over each container's env, looking for ovnkube.sh's
	for _, c := range cs {
		cm, _ := c.(map[string]any)
		env, _ := cm["env"].([]any)
		for _, e := range env {
			em, _ := e.(map[string]any)
			if em["name"] != ovnANPEnv {
				continue
			}
			// checking if its taken from another object, if so it cant be told
			if _, from := em["valueFrom"]; from {
				return OVNEnvFrom, true
			}
			v, _ := em["value"].(string)
			return strconv.FormatBool(v == "true"), true
		}
	}
	return "", false
}

// ovnConf takes ovnkube-config's data and the settings to read, and gives back those that ovnkube.conf's [ovnkubernetesfeature] sets
// an empty or missing file, as a snapshot that kept only the ConfigMap's keys has, cant be told from
func ovnConf(data map[string]string, keys []string) (map[string]string, bool) {
	conf := data["ovnkube.conf"]
	// checking if theres no file to read, if so the settings cant be told
	if strings.TrimSpace(conf) == "" {
		return nil, false
	}
	got, section := map[string]string{}, ""
	// going over the file's lines, tracking the section
	for _, line := range strings.Split(conf, "\n") {
		line = strings.TrimSpace(line)
		// checking if its a section's header, if so its the section from here on
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.ToLower(strings.TrimSpace(k))
		// checking if its one of the settings in [ovnkubernetesfeature], if so its kept
		if ok && section == "ovnkubernetesfeature" && slices.Contains(keys, k) {
			got[k] = boolWord(strings.Trim(strings.TrimSpace(v), `"`))
		}
	}
	return got, true
}

// boolWord takes a value given for a setting and gives back true or false when it reads as one, as ovnkube's flags and config read them, else the value as it is
func boolWord(v string) string {
	if b, err := strconv.ParseBool(v); err == nil {
		return strconv.FormatBool(b)
	}
	return v
}

// antreaGates takes antrea-config's data and the settings to read, each featureGates.<gate>, and gives back the controller's gates among them from antrea-controller.conf, as true or false
// a gate the file doesnt set is missing, so it reads as its default, unless AllAlpha is on, then its AntreaAllAlpha
// an empty or missing file, as a snapshot that kept only the ConfigMap's keys has, or one that isnt YAML, cant be told from
func antreaGates(data map[string]string, keys []string) (map[string]string, bool) {
	conf := data["antrea-controller.conf"]
	// checking if theres no file to read, if so the gates cant be told
	if strings.TrimSpace(conf) == "" {
		return nil, false
	}
	var c struct {
		FeatureGates map[string]bool `json:"featureGates"`
	}
	// parsing the file, a file that doesnt parse cant be told from
	if err := yaml.Unmarshal([]byte(conf), &c); err != nil {
		return nil, false
	}
	got := map[string]string{}
	// going over the settings, each a gate
	for _, k := range keys {
		gate := strings.TrimPrefix(k, AntreaGate)
		v, set := c.FeatureGates[gate]
		// checking if the file sets the gate, or leaves it to AllAlpha, if so its said which
		switch {
		case set:
			got[k] = strconv.FormatBool(v)
		case c.FeatureGates["AllAlpha"]:
			got[k] = AntreaAllAlpha
		}
	}
	return got, true
}

// imageTag takes an engine's image and gives back its tag when its an upstream release, empty when not
func imageTag(img string) string {
	// invoking imageref.Split for the path and tag, its defined in internal/imageref/imageref.go
	path, tag := imageref.Split(img)
	// checking if its Calico Enterprise or an Isovalent build, if so its version isnt upstream's and is read as unknown
	if strings.HasSuffix(path, "cnx-node") || strings.Contains(tag, "-cee") {
		return ""
	}
	return release(tag)
}

// release takes a version and gives it back when it reads as a release, like v3.31.4 or 1.36.0-gke.4447000, empty when not, like latest
func release(v string) string {
	// checking if it parses as a release, if not its unknown
	if _, err := version.ParseSemantic(v); err != nil {
		return ""
	}
	return v
}

// vpcCNIAgentOn takes the aws-node DaemonSet and tells if it runs its network policy agent switched on
func vpcCNIAgentOn(o *unstructured.Unstructured) bool {
	cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	// going over the Pod template's containers, looking for the policy agent
	for _, c := range cs {
		cm, _ := c.(map[string]any)
		// checking if its another container, if so its skipped
		if cm["name"] != "aws-network-policy-agent" {
			continue
		}
		as, _ := cm["args"].([]any)
		// going over the agent's args
		for _, a := range as {
			// checking if this arg switches the agent on
			if s, _ := a.(string); s == "--enable-network-policy=true" {
				return true
			}
		}
	}
	return false
}

// kindnetEnforces takes the kindnet DaemonSet and tells if it enforces NetworkPolicies
// kind's kindnetd does from v20240813, kind v0.24.0, and the standalone kindnet does unless started with --network-policy=false
func kindnetEnforces(o *unstructured.Unstructured) bool {
	// checking if its policies are switched off, invoking args for the flags, its defined below
	if slices.ContainsFunc(args(o), func(a string) bool { return a == "--network-policy=false" }) {
		return false
	}
	cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	// going over the Pod template's containers, looking for a kindnetd image, kind's is kindest/kindnetd with a date tag
	for _, c := range cs {
		cm, _ := c.(map[string]any)
		img, _ := cm["image"].(string)
		// invoking imageref.Split for the path and tag, its defined in internal/imageref/imageref.go, it drops the registry and a digest
		path, tag := imageref.Split(img)
		// checking if its a kindnetd image, by the path's last part, if not its skipped
		if path != "kindnetd" && !strings.HasSuffix(path, "/kindnetd") {
			continue
		}
		date, _, _ := strings.Cut(strings.TrimPrefix(tag, "v"), "-")
		// checking if the tag is a date, like kind's v20240813-c6f155d6, if so it enforces only from the first date that does
		if len(date) == len(kindnetPolicySince) && strings.Trim(date, "0123456789") == "" {
			if date < kindnetPolicySince {
				return false
			}
			continue
		}
		// checking if its kind's image with no date to read, like a digest-only pin or latest, if so its taken as only routing, the fail-safe reading
		if path == "kindest/kindnetd" {
			return false
		}
	}
	return true
}

// args takes a DaemonSet and gives back every container's command and args in its Pod template, as one list
func args(o *unstructured.Unstructured) []string {
	var out []string
	cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	// going over each container, then its command and its args
	for _, c := range cs {
		cm, _ := c.(map[string]any)
		for _, f := range []string{"command", "args"} {
			as, _ := cm[f].([]any)
			for _, a := range as {
				// checking if the entry is a string, anything else is skipped
				if s, ok := a.(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// Names gives back every engine Detect can name, sorted, for the capability map's check that its policy table names real engines
func Names() []string {
	out := []string{VPCCNI}
	// adding every DaemonSet engine's name, then sorting and dropping repeats
	for _, e := range engines {
		out = append(out, e)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Engines takes a Detect result and splits it into the engines it names, nil for None or Unknown
// a cluster can run two, like the VPC CNI's agent beside Calico, and each enforces its own kinds
func Engines(e string) []string {
	// invoking Enforced to tell if the result names an engine at all, its defined below
	if !Enforced(e) {
		return nil
	}
	return strings.Split(e, ", ")
}

// Enforced takes a Detect result and tells if it names an engine
func Enforced(e string) bool { return e != None && e != Unknown }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
