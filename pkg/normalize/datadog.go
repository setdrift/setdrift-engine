// removes what the Datadog Cluster Agent's admission controller added to a bare Pod when it was created, the same way injection.go does for Istio
// it has three webhooks, config injection (where the Agent is, the Pod's identity, the socket volumes), standard tags (DD_ENV, DD_SERVICE and DD_VERSION from the Pod's labels)
// and APM library injection (the injector and library init containers or the CSI or image volumes of its csi and image_volume modes, their mounts, LD_PRELOAD,
// the injection env vars, and the library config and single step instrumentation env vars)
// library injection writes its own record, the internal.apm.datadoghq.com/injection-status and injected-libraries annotations, which no field manager owns
// the agent sidecar webhook, as on EKS Fargate, is in datadogsidecar.go
// config injection and standard tags keep no record, so like eksidentity.go the evidence is that the Pod has managedFields, no field manager owns the field, and it holds exactly what the webhook writes
// the names and values are from DataDog/datadog-agent 7.87.0 (commit 7d66a4fa6be579f7c955dc79080675b0665f6e51), pkg/clusteragent/admission/mutate,
// config/config.go and config/mutator.go, tagsfromlabels/mutator.go, common/common.go and common/lib_config.go, and autoinstrumentation's mutator_core.go, env_vars.go,
// injection_sources.go, lib_config.go, target_mutator.go, annotation/annotation.go, libraryinjection/mutator.go, init_container.go, csi.go, image_volume.go,
// library_image.go, volumes.go and pod_patcher.go

package normalize

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"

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

// what library injection adds in csi and image_volume mode, from libraryinjection/csi.go and image_volume.go
const (
	// the injection modes, the mode annotation adds " (auto)" when the Cluster Agent picked it
	ddCSI          = "csi"
	ddImageVolume  = "image_volume"
	ddAutoSuffix   = " (auto)"
	ddCSIDriver    = "k8s.csi.datadoghq.com"
	ddPreloadInit  = "datadog-apm-inject-preload"
	ddLangVolume   = "dd-lib-%s"
	ddImageLibPath = "datadog-init/package"
)

// what library injection adds from the Pod's annotations and its single step instrumentation targets, from lib_config.go and target_mutator.go
const (
	// the Pod annotation holding a library's config as JSON, by language, "all" for every language
	ddLibConfigFormat = "admission.datadoghq.com/%s-lib.config.v1"
	// the target single step instrumentation applied, as JSON, also in the DD_INSTRUMENTATION_APPLIED_TARGET env var
	ddAppliedAnnotation = "internal.apm.datadoghq.com/applied-config"
	ddAppliedTargetEnv  = "DD_INSTRUMENTATION_APPLIED_TARGET"
	ddSingleStep        = "k8s_single_step"
)

// ddSingleStepDefaults are the library config env vars single step instrumentation adds to every container, from lib_config.go's basicConfig
var ddSingleStepDefaults = []string{"DD_TRACE_ENABLED", "DD_LOGS_INJECTION", "DD_TRACE_HEALTH_METRICS_ENABLED", "DD_RUNTIME_METRICS_ENABLED"}

// ddAPMMount is one mount library injection gives the app's containers, keyed below by its path
type ddAPMMount struct {
	volume, subPath string
	// required tells if every container library injection touched has it, the others it can leave out
	required bool
}

// ddLayout is what library injection adds in one mode, the init containers by name with their images, the volumes by name with a check of their shape,
// and the mounts it gives the app's containers by path
type ddLayout struct {
	inits   map[string]string
	volumes map[string]func(map[string]any) bool
	mounts  map[string]ddAPMMount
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
	inits, containers, volumes []string
	envs, mounts, annotations  int
	// unlisted are volumes the autoscaler annotation lists that the Pod no longer has, the agent sidecar's fargate provider removes config injection's
	unlisted []string
	// fargate tells the agent sidecar's fargate provider was used, its socket env vars point at its socket volume, see datadogsidecar.go
	fargate bool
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
	// invoking datadogSidecar to remove what the agent sidecar webhook added, its defined in datadogsidecar.go, it runs before the rest since the other webhooks inject its containers too, so they go with it
	datadogSidecar(o, spec, &r)
	// invoking datadogAPM to remove what library injection added, its defined below, it runs before config injection and standard tags since its init containers carry their env vars too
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
	if len(r.inits) == 0 && len(r.containers) == 0 && len(r.volumes) == 0 && r.envs == 0 && r.mounts == 0 && r.annotations == 0 {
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
			if !containsName(r.volumes, name) && !containsName(r.unlisted, name) {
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
	// checking if the agent sidecar went, if so the finding names it
	if len(r.containers) > 0 {
		parts = append(parts, "container "+strings.Join(r.containers, ", "))
	}
	// checking if volumes went, if so the finding names them
	if len(r.volumes) > 0 {
		parts = append(parts, text.Choose(len(r.volumes) == 1, "volume ", "volumes ")+strings.Join(r.volumes, ", "))
	}
	// checking if env vars or mounts went, or nothing else did, if so the finding counts them
	if r.envs > 0 || r.mounts > 0 || len(parts) == 0 {
		parts = append(parts, daprCount(r.envs, "env var", "env vars")+" and "+daprCount(r.mounts, "mount", "mounts")+" in the Pod's containers")
	}
	// checking if the agent sidecar's record of a skip went
	if r.annotations > 0 {
		parts = append(parts, "the agent sidecar's record of a skip")
	}
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, DatadogInjectionRemoved,
		"left out what the Datadog admission controller added (%s); "+
			"the Datadog Cluster Agent adds them again when the Pod is created with its %s label set to \"true\", or in a cluster that mutates unlabeled Pods%s",
		strings.Join(parts, "; "), ddEnabledLabel, text.Choose(len(r.containers) > 0, ", and the agent sidecar when the Pod matches its selector", ""))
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
	var libs []ddLibrary
	// reading which components it injected, an annotation that doesnt parse is no evidence
	if err := json.Unmarshal([]byte(ann[ddLibrariesAnnotation]), &libs); err != nil {
		return false
	}
	// invoking ddLayoutFor to work out what the mode it used adds, its defined below
	layout, ok := ddLayoutFor(strings.TrimSuffix(ann[ddModeAnnotation], ddAutoSuffix), libs)
	if !ok {
		return false
	}
	var inits []string
	// checking if each init container the layout names is there, with its image, and no one sent it, invoking injectedItem which is defined in injection.go
	for _, c := range items(spec, "initContainers") {
		name, _ := c["name"].(string)
		if image, ok := layout.inits[name]; ok {
			if c["image"] != image || !injectedItem(o, "initContainers", name) {
				return false
			}
			inits = append(inits, name)
		}
	}
	// checking if any named init container is missing
	if len(inits) != len(layout.inits) {
		return false
	}
	// checking if each volume the layout names is there with the shape library injection writes, if not the Pod isnt as it left it, invoking ddVolume which is defined below
	for name, valid := range layout.volumes {
		if v := ddVolume(spec, name); v == nil || !valid(v) {
			return false
		}
	}
	debug := ann[ddDebugAnnotation] == "true"
	// checking each app container, every one library injection touched must hold its whole set, invoking ddAPMContainer which is defined below
	type plan struct {
		c           map[string]any
		env, mounts map[string]bool
	}
	var plans []plan
	for _, c := range items(spec, "containers") {
		env, mounts, ok := ddAPMContainer(o, layout, c, debug)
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
	// removing the env vars library injection adds to every container, the user's init containers too, invoking ddExtraEnv and ddKPI which are defined below
	extra := ddExtraEnv(ann, libs)
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			r.envs += ddKPI(o, field, c, extra)
		}
	}
	// removing its volumes, unless a container still mounts one
	var names []string
	for v := range layout.volumes {
		names = append(names, v)
	}
	sort.Strings(names)
	for _, v := range names {
		// checking if a container still mounts it
		if mounted(spec, v) {
			continue
		}
		if len(dropInjected(o, spec, "volumes", []string{v})) > 0 {
			r.volumes = append(r.volumes, v)
		}
	}
	return true
}

// ddLayoutFor takes the injection mode library injection used and its record of what it injected, and gives back what it adds in that mode
// a library it skipped added nothing; ok is false for a mode it doesnt know or a record without the injector
func ddLayoutFor(mode string, libs []ddLibrary) (ddLayout, bool) {
	injector := ""
	langs := map[string]string{}
	for _, l := range libs {
		// checking if its the injector or a library that was injected
		switch {
		case l.Name == "injector":
			injector = l.Image
		case l.Status == "injected":
			langs[l.Name] = l.Image
		}
	}
	// checking if the injector is in the record
	if injector == "" {
		return ddLayout{}, false
	}
	layout := ddLayout{inits: map[string]string{}, volumes: map[string]func(map[string]any) bool{}, mounts: map[string]ddAPMMount{}}
	// checking which mode it used, each writes its volumes and mounts its own way
	switch mode {
	case ddInitContainers:
		// init containers copy the injector and each library into empty dirs
		layout.inits[ddInjectorInit] = injector
		for lang, image := range langs {
			layout.inits[fmt.Sprintf(ddLibInitFormat, lang)] = image
		}
		layout.volumes[ddLibVolume] = ddEmptyDir
		layout.volumes[ddEtcVolume] = ddEmptyDir
		layout.mounts = ddAPMMounts
	case ddCSI:
		// the Datadog CSI driver serves the injector, the ld.so.preload file and each library, with no init containers, invoking ddCSIVolume which is defined below
		layout.volumes[ddLibVolume] = ddCSIVolume(ddCSILibrary(injector))
		layout.volumes[ddEtcVolume] = ddCSIVolume(map[string]any{"type": "DatadogInjectorPreload"})
		layout.mounts["/"+ddInjectDir] = ddAPMMount{ddLibVolume, "", true}
		layout.mounts[ddLdSoPreload] = ddAPMMount{ddEtcVolume, "", false}
		for lang, image := range langs {
			vol := fmt.Sprintf(ddLangVolume, lang)
			layout.volumes[vol] = ddCSIVolume(ddCSILibrary(image))
			layout.mounts["/"+ddLibraryDir+"/"+lang] = ddAPMMount{vol, "", false}
		}
	case ddImageVolume:
		// image volumes hold the injector and each library, one init container writes ld.so.preload into an empty dir, invoking ddImageVolumeOf which is defined below
		layout.inits[ddPreloadInit] = injector
		layout.volumes[ddLibVolume] = ddImageVolumeOf(injector)
		layout.volumes[ddEtcVolume] = ddEmptyDir
		layout.mounts["/"+ddInjectDir] = ddAPMMount{ddLibVolume, ddInjectDir, true}
		layout.mounts[ddLdSoPreload] = ddAPMMount{ddEtcVolume, "ld.so.preload", false}
		for lang, image := range langs {
			vol := fmt.Sprintf(ddLangVolume, lang)
			layout.volumes[vol] = ddImageVolumeOf(image)
			layout.mounts["/"+ddLibraryDir+"/"+lang] = ddAPMMount{vol, ddImageLibPath, false}
		}
	default:
		return ddLayout{}, false
	}
	return layout, true
}

// ddCSILibrary gives back the volume attributes library injection asks the CSI driver for to serve an image, its registry, name and version split the way library_image.go splits them
func ddCSILibrary(image string) map[string]any {
	registry, name := "", image
	// checking if it names a registry
	if i := strings.LastIndex(image, "/"); i != -1 {
		registry, name = image[:i], image[i+1:]
	}
	version := ""
	// checking if it has a digest or a tag
	if i := strings.LastIndex(name, "@"); i != -1 {
		name, version = name[:i], name[i+1:]
	} else if i := strings.LastIndex(name, ":"); i != -1 {
		name, version = name[:i], name[i+1:]
	}
	return map[string]any{"type": "DatadogLibrary", "dd.csi.datadog.com/library.package": name,
		"dd.csi.datadog.com/library.registry": registry, "dd.csi.datadog.com/library.version": version}
}

// ddCSIVolume gives back a check that a volume is a read only volume of the Datadog CSI driver with exactly the given attributes
func ddCSIVolume(attrs map[string]any) func(map[string]any) bool {
	return func(v map[string]any) bool {
		csi, ok := v["csi"].(map[string]any)
		// checking if its a CSI volume of the driver, read only, with nothing else set
		if !ok || len(v) != 2 || len(csi) != 3 || csi["driver"] != ddCSIDriver || csi["readOnly"] != true {
			return false
		}
		got, _ := csi["volumeAttributes"].(map[string]any)
		// checking if it has exactly the attributes
		if len(got) != len(attrs) {
			return false
		}
		for k, want := range attrs {
			// checking if the attribute holds the value
			if got[k] != want {
				return false
			}
		}
		return true
	}
}

// ddImageVolumeOf gives back a check that a volume is an image volume of the image, pulled if not present, as library injection writes it
func ddImageVolumeOf(image string) func(map[string]any) bool {
	return func(v map[string]any) bool {
		img, ok := v["image"].(map[string]any)
		return ok && len(v) == 2 && len(img) == 2 && img["reference"] == image && img["pullPolicy"] == "IfNotPresent"
	}
}

// ddExtraEnv takes the Pod's annotations and library injection's record, and gives back the env vars beyond the install ones it adds to every container, by name with the values it may hold
// the tracer configs annotation's, the applied target's tracer configs and its record, and each injected language's library config with the one for all languages
func ddExtraEnv(ann map[string]string, libs []ddLibrary) map[string][]string {
	extra := map[string][]string{}
	add := func(name, value string) {
		// checking if the value is already there
		if !containsName(extra[name], value) {
			extra[name] = append(extra[name], value)
		}
	}
	// invoking ddTracerConfigs to read the tracer configs, its defined below
	for name, value := range ddTracerConfigs(ann[ddTracerConfigsAnnotation]) {
		add(name, value)
	}
	// checking if single step instrumentation applied a target, if so its env var holds the target and its tracer configs are added too
	if applied := ann[ddAppliedAnnotation]; applied != "" {
		add(ddAppliedTargetEnv, applied)
		var target struct {
			Configs json.RawMessage `json:"ddTraceConfigs"`
		}
		// reading the target, one that doesnt parse names no tracer configs
		if json.Unmarshal([]byte(applied), &target) == nil && len(target.Configs) > 0 {
			for name, value := range ddTracerConfigs(string(target.Configs)) {
				add(name, value)
			}
		}
	}
	// going through each language library injection was asked for and all languages, invoking ddLibConfigEnv which is defined below
	langs := []string{}
	for _, l := range libs {
		if l.Name != "injector" {
			langs = append(langs, l.Name)
		}
	}
	for _, lang := range append(langs, "all") {
		for _, e := range ddLibConfigEnv(ann[fmt.Sprintf(ddLibConfigFormat, lang)]) {
			add(e[0], e[1])
		}
	}
	return extra
}

// ddLibConfig is a library config annotation, the fields lib_config.go turns into env vars
type ddLibConfig struct {
	ServiceName    *string  `json:"service_name"`
	Env            *string  `json:"env"`
	Tracing        *bool    `json:"tracing_enabled"`
	LogInjection   *bool    `json:"log_injection_enabled"`
	HealthMetrics  *bool    `json:"health_metrics_enabled"`
	RuntimeMetrics *bool    `json:"runtime_metrics_enabled"`
	SamplingRate   *float64 `json:"tracing_sampling_rate"`
	RateLimit      *int     `json:"tracing_rate_limit"`
	Tags           []string `json:"tracing_tags"`
	ServiceMapping []struct {
		From string `json:"from_key"`
		To   string `json:"to_name"`
	} `json:"tracing_service_mapping"`
	AgentTimeout *int `json:"tracing_agent_timeout"`
	HeaderTags   []struct {
		Header string `json:"header"`
		Tag    string `json:"tag_name"`
	} `json:"tracing_header_tags"`
	PartialFlushMinSpans *int     `json:"tracing_partial_flush_min_spans"`
	Debug                *bool    `json:"tracing_debug"`
	LogLevel             *string  `json:"tracing_log_level"`
	Methods              []string `json:"tracing_methods"`
	PropagationInject    []string `json:"tracing_propagation_style_inject"`
	PropagationExtract   []string `json:"tracing_propagation_style_extract"`
	DataStreams          *bool    `json:"data_streams_enabled"`
}

// ddLibConfigEnv reads a library config annotation into the env vars library injection adds for it, names and values in its order, one that isnt there or doesnt parse gives none
func ddLibConfigEnv(raw string) [][2]string {
	var c ddLibConfig
	// reading the annotation
	if raw == "" || json.Unmarshal([]byte(raw), &c) != nil {
		return nil
	}
	var out [][2]string
	str := func(name string, v *string) {
		if v != nil {
			out = append(out, [2]string{name, *v})
		}
	}
	boolean := func(name string, v *bool) {
		if v != nil {
			out = append(out, [2]string{name, strconv.FormatBool(*v)})
		}
	}
	integer := func(name string, v *int) {
		if v != nil {
			out = append(out, [2]string{name, strconv.Itoa(*v)})
		}
	}
	list := func(name string, v []string, sep string) {
		if v != nil {
			out = append(out, [2]string{name, strings.Join(v, sep)})
		}
	}
	str("DD_SERVICE", c.ServiceName)
	str("DD_ENV", c.Env)
	boolean("DD_TRACE_ENABLED", c.Tracing)
	boolean("DD_LOGS_INJECTION", c.LogInjection)
	boolean("DD_TRACE_HEALTH_METRICS_ENABLED", c.HealthMetrics)
	boolean("DD_RUNTIME_METRICS_ENABLED", c.RuntimeMetrics)
	// the sample rate is written with two decimals
	if c.SamplingRate != nil {
		out = append(out, [2]string{"DD_TRACE_SAMPLE_RATE", fmt.Sprintf("%.2f", *c.SamplingRate)})
	}
	integer("DD_TRACE_RATE_LIMIT", c.RateLimit)
	list("DD_TAGS", c.Tags, ",")
	// checking if theres a service mapping, its pairs are joined from:to
	if c.ServiceMapping != nil {
		var pairs []string
		for _, m := range c.ServiceMapping {
			pairs = append(pairs, m.From+":"+m.To)
		}
		out = append(out, [2]string{"DD_TRACE_SERVICE_MAPPING", strings.Join(pairs, ", ")})
	}
	integer("DD_TRACE_AGENT_TIMEOUT", c.AgentTimeout)
	// checking if theres header tags, its pairs are joined header:tag
	if c.HeaderTags != nil {
		var pairs []string
		for _, m := range c.HeaderTags {
			pairs = append(pairs, m.Header+":"+m.Tag)
		}
		out = append(out, [2]string{"DD_TRACE_HEADER_TAGS", strings.Join(pairs, ", ")})
	}
	integer("DD_TRACE_PARTIAL_FLUSH_MIN_SPANS", c.PartialFlushMinSpans)
	boolean("DD_TRACE_DEBUG", c.Debug)
	str("DD_TRACE_LOG_LEVEL", c.LogLevel)
	list("DD_TRACE_METHODS", c.Methods, ";")
	list("DD_PROPAGATION_STYLE_INJECT", c.PropagationInject, ",")
	list("DD_PROPAGATION_STYLE_EXTRACT", c.PropagationExtract, ",")
	boolean("DD_DATA_STREAMS_ENABLED", c.DataStreams)
	return out
}

// ddAPMContainer takes a Pod and one of its containers, and gives back the env vars and mount paths library injection added to it, by name and path
// a container it never touched, like istio-proxy, gives back none; one it touched must have the injector mount and LD_PRELOAD as it writes them, owned by no one,
// and every other mount and env var of its own that no one owns must hold its value, if not ok is false
func ddAPMContainer(o *resource.Object, layout ddLayout, c map[string]any, debug bool) (map[string]bool, map[string]bool, bool) {
	name, _ := c["name"].(string)
	env, mounts := map[string]bool{}, map[string]bool{}
	// going through each mount of library injection's volumes
	for _, m := range items(c, "volumeMounts") {
		vol, _ := m["name"].(string)
		// checking if its one of its volumes
		if _, ok := layout.volumes[vol]; !ok {
			continue
		}
		p, _ := m["mountPath"].(string)
		want, ok := layout.mounts[p]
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
	for p, m := range layout.mounts {
		if m.required && !mounts[p] {
			return nil, nil, false
		}
	}
	return env, mounts, env["LD_PRELOAD"]
}

// ddKPI takes a Pod, one of its containers and the other env vars library injection adds to every container with the values each may hold, and removes the install env vars,
// those others, and in single step instrumentation its default library config, each only when no field manager owns it and it holds library injection's value, and gives back how many went
// they go together or not at all, an unowned one holding another value means none are library injection's
func ddKPI(o *resource.Object, field string, c map[string]any, extra map[string][]string) int {
	name, _ := c["name"].(string)
	// checking if single step instrumentation injected the container, if so its default library config, language detection and service name source are library injection's too
	allowed := extra
	ssi := false
	for _, e := range items(c, "env") {
		if e["name"] == "DD_INSTRUMENTATION_INSTALL_TYPE" && e["value"] == ddSingleStep {
			ssi = true
			allowed = map[string][]string{}
			for k, v := range extra {
				allowed[k] = v
			}
			for _, k := range ddSingleStepDefaults {
				// checking if the value is already there
				if !containsName(allowed[k], "true") {
					allowed[k] = append(allowed[k], "true")
				}
			}
		}
	}
	labels := o.GetLabels()
	drop := map[string]bool{}
	// going through each env var, looking for the ones library injection adds
	for _, e := range items(c, "env") {
		key, _ := e["name"].(string)
		v, _ := e["value"].(string)
		var valid bool
		// checking which it is and if it holds what library injection writes
		switch want, ok := allowed[key]; {
		case key == "DD_INSTRUMENTATION_INSTALL_TYPE":
			valid = containsName(ddInstallTypes, v)
		case key == "DD_INSTRUMENTATION_INSTALL_TIME":
			valid = ddDigits(v)
		case key == "DD_INSTRUMENTATION_INSTALL_ID":
			valid = v != ""
		case ssi && key == "DD_INSTRUMENTATION_LANGUAGES_DETECTED":
			// the languages detected in the container, a comma separated list, empty for none, invoking ddLanguages which is defined below
			valid = ddLanguages(v)
		case ssi && key == "DD_INSTRUMENTATION_LANGUAGE_DETECTION_INJECTION_ENABLED":
			valid = v == "true" || v == "false"
		case ssi && key == "DD_SERVICE_K8S_ENV_SOURCE":
			// where DD_SERVICE came from, with its value after an equals sign when it has one, from service_name.go, invoking ddServiceSource which is defined below
			valid = ddServiceSource(v)
		case ok:
			valid = containsName(want, v)
			// checking if its a standard tag holding its label's value, if so standard tags may have added it first, and datadogTags decides
			if label, tag := ddTagLabels[key]; tag && !valid && labels[label] == v && e["valueFrom"] == nil {
				continue
			}
		default:
			continue
		}
		// checking if someone sent it, if so its theirs and stays
		if !containerItem(o, field, name, "env", "name", key) {
			continue
		}
		// checking if it holds another value
		if !valid || e["valueFrom"] != nil {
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
	// checking if the agent sidecar's fargate provider was used, if so the socket env vars point at its socket volume, whose mounts datadogSidecar removed
	if r.fargate {
		sockets = append(sockets, ddFargateSocketDir)
	}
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
			// the hostip mode, the node's IP, or the service mode, the node Agent's Service in the Cluster Agent's namespace, invoking ddServiceHost which is defined below
			valid = ddFieldRef(e, "status.hostIP") || (e["valueFrom"] == nil && ddServiceHost(v))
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

// ddVolume gives back the Pod's volume of that name, nil if theres none
func ddVolume(spec map[string]any, name string) map[string]any {
	for _, v := range items(spec, "volumes") {
		// checking if its the volume
		if v["name"] == name {
			return v
		}
	}
	return nil
}

// ddEmptyDir tells if the volume is an empty dir with no options, as library injection writes it
func ddEmptyDir(v map[string]any) bool {
	ed, ok := v["emptyDir"].(map[string]any)
	return ok && len(ed) == 0 && len(v) == 2
}

// ddServiceHost tells if v is the host name config injection writes in service mode, a Service and namespace in the cluster's DNS, <service>.<namespace>.svc.cluster.local
func ddServiceHost(v string) bool {
	rest, ok := strings.CutSuffix(v, ".svc.cluster.local")
	parts := strings.Split(rest, ".")
	// checking if its two DNS labels before the suffix
	if !ok || len(parts) != 2 {
		return false
	}
	for _, p := range parts {
		// checking if its a DNS label, invoking validation.IsDNS1123Label
		if len(validation.IsDNS1123Label(p)) > 0 {
			return false
		}
	}
	return true
}

// ddLanguages tells if v is a list of languages as language detection writes it, names joined by commas, or empty
func ddLanguages(v string) bool {
	// checking if its empty, no language was detected
	if v == "" {
		return true
	}
	for _, lang := range strings.Split(v, ",") {
		// checking if its a language name, lowercase letters
		if lang == "" || strings.Trim(lang, "abcdefghijklmnopqrstuvwxyz") != "" {
			return false
		}
	}
	return true
}

// ddServiceSource tells if v is a service name source as single step instrumentation writes it, the source alone or with the service after an equals sign
func ddServiceSource(v string) bool {
	src, _, _ := strings.Cut(v, "=")
	return containsName([]string{"existing", "owner", "labels_as_tags", "annotations_as_tags"}, src)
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
