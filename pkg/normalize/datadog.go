// removes what the Datadog Cluster Agent's admission controller added to a bare Pod when it was created, the same way injection.go does for Istio
// it has three webhooks, config injection (where the Agent is, the Pod's identity, the socket volumes), standard tags (DD_ENV, DD_SERVICE and DD_VERSION from the Pod's labels)
// and APM library injection (the injector and library init containers, their volumes and mounts, LD_PRELOAD and the injection env vars)
// library injection writes its own record, the internal.apm.datadoghq.com/injection-status and injected-libraries annotations, which no field manager owns
// config injection and standard tags keep no record, so like eksidentity.go the evidence is that the Pod has managedFields, no field manager owns the field, and it holds exactly what the webhook writes
// the names and values are from DataDog/datadog-agent 7.87.0 (commit 7d66a4fa6be579f7c955dc79080675b0665f6e51), pkg/clusteragent/admission/mutate,
// config/config.go and config/mutator.go, tagsfromlabels/mutator.go, common/common.go, and autoinstrumentation's mutator_core.go, env_vars.go, injection_sources.go,
// annotation/annotation.go, libraryinjection/mutator.go, init_container.go, volumes.go and pod_patcher.go

package normalize

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// DatadogInjectionRemoved is the code of the finding on a Pod whose Datadog admission controller injection was left out
const DatadogInjectionRemoved = "DATADOG_INJECTION_REMOVED"

// the label and annotations the user sets to ask for injection, and the ones library injection writes as its record
const (
	// the Pod label that turns the admission controller on or off for the Pod, the user's, it always stays
	ddEnabledLabel = "admission.datadoghq.com/enabled"
	// the Pod annotation that asks library injection for its debug env vars
	ddDebugAnnotation = "admission.datadoghq.com/apm-inject.debug"
	// the Pod annotation holding tracer configs as a JSON list of env vars, which library injection adds to each container
	ddTracerConfigsAnnotation = "admission.datadoghq.com/apm-inject.tracer-configs"
	// library injection's record, the outcome, the components it injected with their images, and the injection mode it used
	ddStatusAnnotation    = "internal.apm.datadoghq.com/injection-status"
	ddLibrariesAnnotation = "internal.apm.datadoghq.com/injected-libraries"
	ddModeAnnotation      = "internal.apm.datadoghq.com/effective-injection-mode"
	// every annotation library injection writes starts with this
	ddInternalPrefix = "internal.apm.datadoghq.com/"
	// the annotation both webhooks list their volumes in, for the cluster autoscaler
	ddSafeToEvictAnnotation = "cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes"
)

// what library injection adds in init_container mode, from libraryinjection/init_container.go and volumes.go
const (
	ddInjectorInit   = "datadog-init-apm-inject"
	ddLibInitFormat  = "datadog-lib-%s-init"
	ddLibVolume      = "datadog-auto-instrumentation"
	ddEtcVolume      = "datadog-auto-instrumentation-etc"
	ddInjectDir      = "opt/datadog-packages/datadog-apm-inject"
	ddLibraryDir     = "opt/datadog/apm/library"
	ddPreload        = "/" + ddInjectDir + "/stable/inject/launcher.preload.so"
	ddLdSoPreload    = "/etc/ld.so.preload"
	ddInitContainers = "init_container"
)

// ddAPMMount is one mount library injection gives the app's containers, keyed below by its path
type ddAPMMount struct {
	volume, subPath string
	// required tells if every container library injection touched has it, the others it can leave out
	required bool
}

// ddAPMMounts are the mounts library injection gives the app's containers, the library mount goes only to the container a library targets,
// and the ld.so.preload mount is dropped when the container mounts another file there
var ddAPMMounts = map[string]ddAPMMount{
	"/" + ddInjectDir:  {ddLibVolume, ddInjectDir, true},
	"/" + ddLibraryDir: {ddLibVolume, ddLibraryDir, false},
	ddLdSoPreload:      {ddEtcVolume, "ld.so.preload", false},
}

// ddInstallTypes are the values of DD_INSTRUMENTATION_INSTALL_TYPE, for single step instrumentation and for library injection asked for by annotation
var ddInstallTypes = []string{"k8s_single_step", "k8s_lib_injection"}

// ddSocketVolumes are the volumes config injection adds in socket and csi mode, one directory for both sockets, a directory each, or a socket each
var ddSocketVolumes = []string{"datadog", "datadog-dsd", "datadog-apm", "datadog-dogstatsd", "datadog-trace-agent"}

// ddCSITypes are the volume types config injection asks the Datadog CSI driver for
var ddCSITypes = []string{"APMSocket", "APMSocketDirectory", "DSDSocket", "DSDSocketDirectory"}

// ddTagLabels maps each env var standard tags adds to the Pod label its value comes from
var ddTagLabels = map[string]string{
	"DD_ENV":     "tags.datadoghq.com/env",
	"DD_SERVICE": "tags.datadoghq.com/service",
	"DD_VERSION": "tags.datadoghq.com/version",
}

// ddRemoved counts what went from one Pod, for its finding
type ddRemoved struct {
	inits   []string
	volumes []string
	envs    int
	mounts  int
}

// datadogInjection takes a bare Pod and removes what the Datadog admission controller added, library injection's init containers, volumes, mounts, env vars and annotations,
// config injection's env vars, socket mounts and volumes, and the standard tags env vars, each only when no field manager owns it
func datadogInjection(o *resource.Object) {
	// checking if the Pod turned the admission controller off, if so nothing unowned is Datadog's
	if o.GetLabels()[ddEnabledLabel] == "false" {
		return
	}
	spec, _ := o.Object["spec"].(map[string]any)
	// checking if the Pod has no spec
	if spec == nil {
		return
	}
	var r ddRemoved
	// invoking datadogAPM to remove what library injection added, its defined below, it goes first since its init containers carry the other webhooks' env vars too
	apm := datadogAPM(o, spec, &r)
	// checking if the Pod has managedFields, config injection and standard tags keep no record, so without them theres no telling what someone sent
	if len(o.GetManagedFields()) > 0 {
		for _, field := range []string{"initContainers", "containers"} {
			for _, c := range items(spec, field) {
				// invoking datadogConfig and datadogTags to remove what each added to the container, they're defined below
				datadogConfig(o, spec, field, c, &r)
				datadogTags(o, field, c, &r)
			}
		}
		// removing the socket volumes no container still mounts, invoking mounted which is defined in eksidentity.go
		for _, v := range ddSocketVolumes {
			// checking if a container still mounts it, or its not the shape config injection writes
			if mounted(spec, v) || !ddSocketVolume(spec, v) {
				continue
			}
			// invoking dropInjected to remove the volume if no one sent it, its defined in injection.go
			if len(dropInjected(o, spec, "volumes", []string{v})) > 0 {
				r.volumes = append(r.volumes, v)
			}
		}
	}
	// checking if anything was removed, if not the Pod stays as it is
	if len(r.inits) == 0 && len(r.volumes) == 0 && r.envs == 0 && r.mounts == 0 {
		return
	}
	o.Object["spec"] = spec

	ann := o.GetAnnotations()
	// removing the annotations library injection wrote, when its injection went, each only when no one sent it
	if apm {
		for a := range ann {
			// checking if its one of library injection's and no one sent it
			if strings.HasPrefix(a, ddInternalPrefix) && injected(o, "metadata", "annotations", a) {
				delete(ann, a)
			}
		}
	}
	// taking the removed volumes out of the autoscaler annotation both webhooks list them in, when no one sent it
	if v, ok := ann[ddSafeToEvictAnnotation]; ok && injected(o, "metadata", "annotations", ddSafeToEvictAnnotation) {
		var kept []string
		for _, name := range strings.Split(v, ",") {
			// checking if the volume was removed
			if !containsName(r.volumes, name) {
				kept = append(kept, name)
			}
		}
		// checking if any volume is still listed, if not the annotation goes
		if len(kept) == 0 {
			delete(ann, ddSafeToEvictAnnotation)
		} else {
			ann[ddSafeToEvictAnnotation] = strings.Join(kept, ",")
		}
	}
	o.SetAnnotations(ann)

	var parts []string
	// checking if init containers went, if so the finding names them
	if len(r.inits) > 0 {
		parts = append(parts, text.Choose(len(r.inits) == 1, "init container ", "init containers ")+strings.Join(r.inits, ", "))
	}
	// checking if volumes went, if so the finding names them
	if len(r.volumes) > 0 {
		parts = append(parts, text.Choose(len(r.volumes) == 1, "volume ", "volumes ")+strings.Join(r.volumes, ", "))
	}
	parts = append(parts, daprCount(r.envs, "env var", "env vars")+" and "+daprCount(r.mounts, "mount", "mounts")+" in the Pod's containers")
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, DatadogInjectionRemoved,
		"left out what the Datadog admission controller added (%s); "+
			"the Datadog Cluster Agent adds them again when the Pod is created with its %s label set to \"true\", or in a cluster that mutates unlabeled Pods",
		strings.Join(parts, "; "), ddEnabledLabel)
}

// ddLibrary is one entry of the injected-libraries annotation
type ddLibrary struct {
	Name   string `json:"name"`
	Image  string `json:"image"`
	Status string `json:"status"`
}

// datadogAPM takes a Pod and its spec and removes what library injection added in init_container mode, and tells if it did
// the record must be there and owned by no one, and every init container it names must be there with the image it names, owned by no one
// it goes for the whole Pod or not at all, the webhook skips a Pod that still has its volume or an init container, so a Pod left half injected would never be injected again
func datadogAPM(o *resource.Object, spec map[string]any, r *ddRemoved) bool {
	ann := o.GetAnnotations()
	status := ann[ddStatusAnnotation]
	// checking if library injection wrote its record and injected the injector, and no one sent the record, invoking injected which is defined in injection.go
	if (status != "injected" && status != "partial") || !injected(o, "metadata", "annotations", ddStatusAnnotation) {
		return false
	}
	// checking if it used init containers, the csi and image volume modes add other volumes, which stay
	if !strings.HasPrefix(ann[ddModeAnnotation], ddInitContainers) {
		return false
	}
	var libs []ddLibrary
	// reading which components it injected, an annotation that doesnt parse is no evidence
	if err := json.Unmarshal([]byte(ann[ddLibrariesAnnotation]), &libs); err != nil {
		return false
	}
	images := map[string]string{}
	for _, l := range libs {
		// checking if its the injector or a library that was injected, a skipped library added nothing
		switch {
		case l.Name == "injector":
			images[ddInjectorInit] = l.Image
		case l.Status == "injected":
			images[fmt.Sprintf(ddLibInitFormat, l.Name)] = l.Image
		}
	}
	// checking if the injector is in the record
	if images[ddInjectorInit] == "" {
		return false
	}
	var inits []string
	// checking if each init container the record names is there, with its image, and no one sent it, invoking injectedItem which is defined in injection.go
	for _, c := range items(spec, "initContainers") {
		name, _ := c["name"].(string)
		if image, ok := images[name]; ok {
			if c["image"] != image || !injectedItem(o, "initContainers", name) {
				return false
			}
			inits = append(inits, name)
		}
	}
	// checking if any named init container is missing
	if len(inits) != len(images) {
		return false
	}
	debug := ann[ddDebugAnnotation] == "true"
	// checking each app container, every one library injection touched must hold its whole set, invoking ddAPMContainer which is defined below
	type plan struct {
		c           map[string]any
		env, mounts map[string]bool
	}
	var plans []plan
	for _, c := range items(spec, "containers") {
		env, mounts, ok := ddAPMContainer(o, c, debug)
		if !ok {
			return false
		}
		plans = append(plans, plan{c, env, mounts})
	}

	// removing the init containers, invoking dropInjected which is defined in injection.go
	dropInjected(o, spec, "initContainers", inits)
	r.inits = append(r.inits, inits...)
	// removing each container's env vars and mounts, invoking ddDrop which is defined below
	for _, p := range plans {
		r.envs += ddDrop(p.c, "env", "name", p.env)
		r.mounts += ddDrop(p.c, "volumeMounts", "mountPath", p.mounts)
	}
	// removing the env vars library injection adds to every container, the user's init containers too, invoking ddKPI which is defined below
	extra := ddTracerConfigs(ann[ddTracerConfigsAnnotation])
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			r.envs += ddKPI(o, field, c, extra)
		}
	}
	// removing its volumes, unless a container still mounts one
	for _, v := range []string{ddLibVolume, ddEtcVolume} {
		// checking if a container still mounts it, or its not the empty dir library injection writes
		if mounted(spec, v) || !ddEmptyDir(spec, v) {
			continue
		}
		if len(dropInjected(o, spec, "volumes", []string{v})) > 0 {
			r.volumes = append(r.volumes, v)
		}
	}
	return true
}

// ddAPMContainer takes a Pod and one of its containers, and gives back the env vars and mount paths library injection added to it, by name and path
// a container it never touched, like istio-proxy, gives back none; one it touched must have the injector mount and LD_PRELOAD as it writes them, owned by no one,
// and every other mount and env var of its own that no one owns must hold its value, if not ok is false
func ddAPMContainer(o *resource.Object, c map[string]any, debug bool) (map[string]bool, map[string]bool, bool) {
	name, _ := c["name"].(string)
	env, mounts := map[string]bool{}, map[string]bool{}
	// going through each mount of library injection's volumes
	for _, m := range items(c, "volumeMounts") {
		vol, _ := m["name"].(string)
		// checking if its one of its volumes
		if vol != ddLibVolume && vol != ddEtcVolume {
			continue
		}
		p, _ := m["mountPath"].(string)
		want, ok := ddAPMMounts[p]
		sub, _ := m["subPath"].(string)
		// checking if its at one of the paths it uses, with its volume and subPath, read only, and no one sent it, invoking containerItem which is defined in eksidentity.go
		if !ok || vol != want.volume || sub != want.subPath || m["readOnly"] != true || !containerItem(o, "containers", name, "volumeMounts", "mountPath", p) {
			return nil, nil, false
		}
		mounts[p] = true
	}
	// going through each env var library injection adds to the app's containers
	for _, e := range items(c, "env") {
		key, _ := e["name"].(string)
		v, _ := e["value"].(string)
		var valid bool
		// checking which it is and if it holds what library injection writes
		switch key {
		case "LD_PRELOAD":
			valid = v == ddPreload
		case "DD_INJECT_SENDER_TYPE":
			valid = v == "k8s"
		case "DD_INJECT_START_TIME":
			valid = ddDigits(v)
		case "DD_APM_INSTRUMENTATION_DEBUG", "DD_TRACE_STARTUP_LOGS", "DD_TRACE_DEBUG":
			// checking if the Pod asked for debug, if not these are someone else's
			if !debug {
				continue
			}
			valid = v == "true"
		default:
			continue
		}
		// checking if someone sent it, library injection skips an env var the container has, except LD_PRELOAD, which it adds its path to
		if !containerItem(o, "containers", name, "env", "name", key) {
			if key == "LD_PRELOAD" {
				return nil, nil, false
			}
			continue
		}
		// checking if it holds another value, if so its not library injection's
		if !valid || e["valueFrom"] != nil {
			return nil, nil, false
		}
		env[key] = true
	}
	// checking if library injection touched the container, if not theres nothing to remove
	if len(env) == 0 && len(mounts) == 0 {
		return env, mounts, true
	}
	// checking if the container holds what library injection always writes, the injector mount and LD_PRELOAD
	for p, m := range ddAPMMounts {
		if m.required && !mounts[p] {
			return nil, nil, false
		}
	}
	return env, mounts, env["LD_PRELOAD"]
}

// ddKPI takes a Pod, one of its containers and the tracer configs the Pod's annotation names, and removes the install env vars library injection adds to every container
// and the tracer configs, each only when no field manager owns it and it holds library injection's value, and gives back how many went
// they go together or not at all, an unowned one holding another value means none are library injection's
func ddKPI(o *resource.Object, field string, c map[string]any, extra map[string]string) int {
	name, _ := c["name"].(string)
	drop := map[string]bool{}
	// going through each env var, looking for the ones library injection adds
	for _, e := range items(c, "env") {
		key, _ := e["name"].(string)
		v, isString := e["value"].(string)
		var valid bool
		// checking which it is and if it holds what library injection writes
		switch want, ok := extra[key]; {
		case key == "DD_INSTRUMENTATION_INSTALL_TYPE":
			valid = containsName(ddInstallTypes, v)
		case key == "DD_INSTRUMENTATION_INSTALL_TIME":
			valid = ddDigits(v)
		case key == "DD_INSTRUMENTATION_INSTALL_ID":
			valid = true
		case ok:
			valid = v == want
		default:
			continue
		}
		// checking if someone sent it, if so its theirs and stays
		if !containerItem(o, field, name, "env", "name", key) {
			continue
		}
		// checking if it holds another value
		if !valid || !isString || e["valueFrom"] != nil {
			return 0
		}
		drop[key] = true
	}
	// invoking ddDrop to remove them, its defined below
	return ddDrop(c, "env", "name", drop)
}

// ddTracerConfigs reads the tracer-configs annotation into the env vars it names and their values, the ones with a plain value
func ddTracerConfigs(raw string) map[string]string {
	var list []struct {
		Name      string `json:"name"`
		Value     string `json:"value"`
		ValueFrom any    `json:"valueFrom"`
	}
	out := map[string]string{}
	// reading the annotation, one that isnt there or doesnt parse names none
	if raw == "" || json.Unmarshal([]byte(raw), &list) != nil {
		return out
	}
	for _, tc := range list {
		// checking if its a plain value with a prefix library injection allows, the others it skips or writes from elsewhere
		if tc.ValueFrom == nil && tc.Value != "" && (strings.HasPrefix(tc.Name, "DD_") || strings.HasPrefix(tc.Name, "OTEL_")) {
			out[tc.Name] = tc.Value
		}
	}
	return out
}

// datadogConfig takes a Pod, its spec and one of its containers, and removes what config injection added to it, the env vars naming the Agent and the Pod and the socket mounts
// each only when no field manager owns it and it holds exactly what config injection writes; they go together or not at all, an unowned one holding another value means none are config injection's
// config injection skips an env var or mount the container already has, so one someone sent stays
func datadogConfig(o *resource.Object, spec map[string]any, field string, c map[string]any, r *ddRemoved) {
	name, _ := c["name"].(string)
	env, mounts := map[string]bool{}, map[string]bool{}
	var sockets []string
	// going through each mount of a socket volume
	for _, m := range items(c, "volumeMounts") {
		vol, _ := m["name"].(string)
		// checking if its a socket volume config injection writes
		if !containsName(ddSocketVolumes, vol) || !ddSocketVolume(spec, vol) {
			continue
		}
		p, _ := m["mountPath"].(string)
		sockets = append(sockets, p)
		// checking if someone sent it, if so its theirs and stays
		if !containerItem(o, field, name, "volumeMounts", "mountPath", p) {
			continue
		}
		// checking if its read only, as config injection mounts it
		if m["readOnly"] != true {
			return
		}
		mounts[p] = true
	}
	external := fmt.Sprintf("it-%t,cn-%s,pu-$(DD_INTERNAL_POD_UID)", field == "initContainers", name)
	// going through each env var config injection adds
	for _, e := range items(c, "env") {
		key, _ := e["name"].(string)
		v, _ := e["value"].(string)
		var valid bool
		// checking which it is and if it holds what config injection writes, invoking ddFieldRef which is defined below
		switch key {
		case "DD_AGENT_HOST":
			// the hostip mode, the service mode names a Service from the Cluster Agent's config, which cant be checked here
			valid = ddFieldRef(e, "status.hostIP")
		case "DD_ENTITY_ID", "DD_INTERNAL_POD_UID":
			valid = ddFieldRef(e, "metadata.uid")
		case "DD_EXTERNAL_ENV":
			valid = v == external && e["valueFrom"] == nil
		case "DD_TRACE_AGENT_URL", "DD_DOGSTATSD_URL":
			// the socket mode, a socket in a mounted socket volume, invoking ddSocketURL which is defined below
			valid = ddSocketURL(v, sockets) && e["valueFrom"] == nil
		default:
			continue
		}
		// checking if someone sent it, if so its theirs and stays
		if !containerItem(o, field, name, "env", "name", key) {
			continue
		}
		// checking if it holds another value
		if !valid {
			return
		}
		env[key] = true
	}
	// invoking ddDrop to remove them, its defined below
	r.envs += ddDrop(c, "env", "name", env)
	r.mounts += ddDrop(c, "volumeMounts", "mountPath", mounts)
}

// datadogTags takes a Pod and one of its containers, and removes the DD_ENV, DD_SERVICE and DD_VERSION env vars standard tags added from the Pod's labels
// each only when no field manager owns it and it holds its label's value; they go together or not at all
func datadogTags(o *resource.Object, field string, c map[string]any, r *ddRemoved) {
	name, _ := c["name"].(string)
	labels := o.GetLabels()
	drop := map[string]bool{}
	// going through each env var, looking for the tags
	for _, e := range items(c, "env") {
		key, _ := e["name"].(string)
		label, ok := ddTagLabels[key]
		// checking if its a tag no one sent
		if !ok || !containerItem(o, field, name, "env", "name", key) {
			continue
		}
		v, isString := e["value"].(string)
		want, has := labels[label]
		// checking if it holds the label's value, if not its not standard tags'
		if !has || !isString || v != want || e["valueFrom"] != nil {
			return
		}
		drop[key] = true
	}
	// invoking ddDrop to remove them, its defined below
	r.envs += ddDrop(c, "env", "name", drop)
}

// ddDrop takes a container, one of its lists and the key its items are told apart by, removes the items whose key is in drop, and gives back how many went
// for env, an env var that one that stays names as $(NAME) stays too, invoking ddKeepReferenced which is defined below
func ddDrop(c map[string]any, list, key string, drop map[string]bool) int {
	// checking if its the env list, if so the env vars a kept one refers to stay
	if list == "env" {
		ddKeepReferenced(c, drop)
	}
	// checking if theres nothing to remove
	if len(drop) == 0 {
		return 0
	}
	n := 0
	var kept []any
	// going through each item, keeping the ones not dropped
	for _, item := range items(c, list) {
		k, _ := item[key].(string)
		// checking if it goes
		if drop[k] {
			n++
			continue
		}
		kept = append(kept, item)
	}
	// invoking setOrDrop to write back the rest, its defined in defaults.go
	setOrDrop(c, list, kept)
	return n
}

// ddKeepReferenced takes a container and the env vars to drop, and takes out of drop each one an env var that stays names as $(NAME)
// config injection writes DD_EXTERNAL_ENV as it-<init>,cn-<container>,pu-$(DD_INTERNAL_POD_UID) (buildExternalEnv in config/mutator.go), so one someone sent still needs DD_INTERNAL_POD_UID
// Kubernetes leaves a $(NAME) it cant resolve as it is (EnvVar.value, https://kubernetes.io/docs/reference/kubernetes-api/workload-resources/pod-v1/#environment-variables), so dropping the one named would break it
func ddKeepReferenced(c map[string]any, drop map[string]bool) {
	// going round until no env var that stays names one still to drop, an env var kept this round can name another
	for changed := true; changed; {
		changed = false
		for _, e := range items(c, "env") {
			name, _ := e["name"].(string)
			v, _ := e["value"].(string)
			// checking if it stays, if not what it names doesnt matter
			if drop[name] || v == "" {
				continue
			}
			for k := range drop {
				// checking if it names k, if so k stays
				if strings.Contains(v, "$("+k+")") {
					delete(drop, k)
					changed = true
				}
			}
		}
	}
}

// ddFieldRef tells if the env var takes its value from the Pod's field at fieldPath, and has no value of its own
func ddFieldRef(e map[string]any, fieldPath string) bool {
	ref, _, _ := unstructured.NestedString(e, "valueFrom", "fieldRef", "fieldPath")
	v, _ := e["value"].(string)
	return ref == fieldPath && v == ""
}

// ddSocketURL tells if v is a unix socket URL config injection writes, the socket a socket volume is mounted as, or a socket in a directory one is mounted at
func ddSocketURL(v string, mounts []string) bool {
	p, ok := strings.CutPrefix(v, "unix://")
	// checking if its a unix socket URL
	if !ok {
		return false
	}
	// checking if its one of the mounts or a file right in one
	for _, m := range mounts {
		if p == m || path.Dir(p) == strings.TrimSuffix(m, "/") {
			return true
		}
	}
	return false
}

// ddSocketVolume tells if the Pod's volume of that name is as config injection writes it, a host path directory or socket, or a read only Datadog CSI volume
func ddSocketVolume(spec map[string]any, name string) bool {
	for _, v := range items(spec, "volumes") {
		// checking if its the volume
		if v["name"] != name {
			continue
		}
		// checking if its a host path of the types config injection writes
		if hp, ok := v["hostPath"].(map[string]any); ok {
			t, _ := hp["type"].(string)
			return t == "DirectoryOrCreate" || t == "Socket"
		}
		// checking if its a CSI volume of the types config injection asks for
		if csi, ok := v["csi"].(map[string]any); ok {
			t, _, _ := unstructured.NestedString(csi, "volumeAttributes", "type")
			return containsName(ddCSITypes, t) && csi["readOnly"] == true
		}
		return false
	}
	return false
}

// ddEmptyDir tells if the Pod's volume of that name is an empty dir with no options, as library injection writes it
func ddEmptyDir(spec map[string]any, name string) bool {
	for _, v := range items(spec, "volumes") {
		// checking if its the volume
		if v["name"] == name {
			ed, ok := v["emptyDir"].(map[string]any)
			return ok && len(ed) == 0 && len(v) == 2
		}
	}
	return false
}

// ddDigits tells if s is a number of seconds, as library injection writes its times
func ddDigits(s string) bool {
	// checking if its empty
	if s == "" {
		return false
	}
	for _, r := range s {
		// checking if its a digit
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
