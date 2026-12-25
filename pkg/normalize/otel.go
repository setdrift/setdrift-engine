// removes what the OpenTelemetry Operator's Pod webhook added to a bare Pod when it was created, for auto-instrumentation and for its collector sidecar, the same way injection.go does for Istio
// the names, paths and values are the ones opentelemetry-operator v0.165.0 (commit b81eb0096276396177a9e843567a08e0c00e3a43) writes, from internal/instrumentation
// (sdk.go, javaagent.go, nodejs.go, python.go, dotnet.go, golang.go, apachehttpd.go, nginx.go, exporter.go), pkg/constants/env.go and pkg/sidecar/pod.go
// auto-instrumentation keeps no record of what it added, so the evidence is the inject annotation, the Pod's own or else its Namespace's as the operator reads them,
// the Pod having managedFields and no field manager owning the field,
// like eksidentity.go, and that the field holds exactly what the operator writes; a container's set goes whole or not at all
// the collector sidecar is recorded by the operator's sidecar.opentelemetry.io/injected label, like Istio's status annotation

package normalize

import (
	"fmt"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// OTelInstrumentationRemoved is the code of the finding on a Pod whose OpenTelemetry auto-instrumentation was left out
const OTelInstrumentationRemoved = "OTEL_INSTRUMENTATION_REMOVED"

// OTelSidecarRemoved is the code of the finding on a Pod whose OpenTelemetry collector sidecar was left out
const OTelSidecarRemoved = "OTEL_SIDECAR_REMOVED"

// otelInjectPrefix starts the annotation that asks the operator to instrument a Pod for a language, its value true, false or an Instrumentation's name
const otelInjectPrefix = "instrumentation.opentelemetry.io/inject-"

// the collector sidecar's annotation, the label the operator writes when it adds the sidecar, and the sidecar's container
const (
	otelSidecarAnnotation = "sidecar.opentelemetry.io/inject"
	otelSidecarLabel      = "sidecar.opentelemetry.io/injected"
	otelSidecarContainer  = "otc-container"
)

// the Go agent, a sidecar sharing the app's process namespace, and the host debug folder it mounts
const (
	otelGoContainer  = "opentelemetry-auto-instrumentation"
	otelGoVolume     = "kernel-debug"
	otelGoVolumePath = "/sys/kernel/debug"
)

// the folders of the Apache and nginx agents in the app's container
const (
	otelWebserverAgent = "/opt/opentelemetry-webserver/agent"
	otelWebserverClone = "otel-agent-source-container-clone"
	otelNginxLibrary   = otelWebserverAgent + "/sdk_lib/lib"
)

// the paths the operator writes for Python and .NET
const (
	otelPythonPrefix = "/otel-auto-instrumentation-python/opentelemetry/instrumentation/auto_instrumentation"
	otelPythonSuffix = "/otel-auto-instrumentation-python"
	otelDotNetHome   = "/otel-auto-instrumentation-dotnet"
	otelDotNetHook   = otelDotNetHome + "/net/OpenTelemetry.AutoInstrumentation.StartupHook.dll"
)

// otelEnv is an env var the operator adds to an instrumented container
type otelEnv struct {
	name string
	// value tells if the env var, as the operator adds it, holds what the operator writes
	value func(e map[string]any) bool
	// strip gives back the user's own value from one the operator added to, and false when v isnt one, nil when the operator never adds to the user's value
	strip func(v string) (string, bool)
	// key says the env var must be there in the operator's form, as added or added to, for the container's set to count
	key bool
}

// otelLang is a language the operator instruments, what it adds to the pod spec and to each container
type otelLang struct {
	// name is the annotation's suffix, inject-<name>
	name string
	// volume is the volume the agent is copied to, and agentMount tells if a mount of it at that path is the one the operator adds to a container named c
	volume     string
	agentMount func(path, c string) bool
	// volumes are the volumes it adds next to it, and initContainers the init containers, prefix says a name starting with it counts too
	volumes        []string
	initContainers []string
	initPrefix     string
	// env gives the env vars the operator adds to the container named c whose agent is mounted at path
	env func(path, c string) []otelEnv
}

// otelLangs are the languages, in the order the operator injects them, Go apart since its agent is a sidecar, see otelGo below
var otelLangs = []otelLang{
	{name: "java", volume: "opentelemetry-auto-instrumentation-java",
		// the operator mounts the agent at a path with the container's name, older ones at the plain path
		agentMount: func(path, c string) bool {
			return path == "/otel-auto-instrumentation-java" || path == "/otel-auto-instrumentation-java-"+c
		},
		initContainers: []string{"opentelemetry-auto-instrumentation-java"}, initPrefix: "opentelemetry-auto-instrumentation-extension-",
		env: func(path, _ string) []otelEnv {
			agent := " -javaagent:" + path + "/javaagent.jar"
			withExt := agent + " -Dotel.javaagent.extensions=" + path + "/extensions"
			return []otelEnv{{name: "JAVA_TOOL_OPTIONS", key: true, value: valueIs(agent, withExt), strip: suffixOf(withExt, agent)}}
		}},
	{name: "nodejs", volume: "opentelemetry-auto-instrumentation-nodejs", agentMount: pathIs("/otel-auto-instrumentation-nodejs"),
		initContainers: []string{"opentelemetry-auto-instrumentation-nodejs"},
		env: func(string, string) []otelEnv {
			require := " --require /otel-auto-instrumentation-nodejs/autoinstrumentation.js"
			return []otelEnv{{name: "NODE_OPTIONS", key: true, value: valueIs(require), strip: suffixOf(require)},
				{name: "OTEL_METRICS_EXPORTER", value: valueIs("otlp")}}
		}},
	{name: "python", volume: "opentelemetry-auto-instrumentation-python", agentMount: pathIs("/otel-auto-instrumentation-python"),
		initContainers: []string{"opentelemetry-auto-instrumentation-python"},
		env: func(string, string) []otelEnv {
			return []otelEnv{{name: "PYTHONPATH", key: true, value: valueIs(otelPythonPrefix + ":" + otelPythonSuffix), strip: pythonPath},
				{name: "OTEL_EXPORTER_OTLP_PROTOCOL", value: valueIs("http/protobuf")},
				{name: "OTEL_TRACES_EXPORTER", value: valueIs("otlp")},
				{name: "OTEL_METRICS_EXPORTER", value: valueIs("otlp")},
				{name: "OTEL_LOGS_EXPORTER", value: valueIs("otlp")}}
		}},
	{name: "dotnet", volume: "opentelemetry-auto-instrumentation-dotnet", agentMount: pathIs(otelDotNetHome),
		initContainers: []string{"opentelemetry-auto-instrumentation-dotnet"},
		env: func(string, string) []otelEnv {
			deps, store := otelDotNetHome+"/AdditionalDeps", otelDotNetHome+"/store"
			return []otelEnv{{name: "DOTNET_STARTUP_HOOKS", key: true, value: valueIs(otelDotNetHook), strip: suffixOf(":" + otelDotNetHook)},
				{name: "CORECLR_ENABLE_PROFILING", value: valueIs("1")},
				{name: "CORECLR_PROFILER", value: valueIs("{918728DD-259F-4A6A-AC2B-B85E1B658318}")},
				{name: "CORECLR_PROFILER_PATH", value: valueIs(otelDotNetHome+"/linux/OpenTelemetry.AutoInstrumentation.Native.so",
					otelDotNetHome+"/linux-musl/OpenTelemetry.AutoInstrumentation.Native.so")},
				{name: "DOTNET_ADDITIONAL_DEPS", value: valueIs(deps), strip: suffixOf(":" + deps)},
				{name: "OTEL_DOTNET_AUTO_HOME", value: valueIs(otelDotNetHome)},
				{name: "DOTNET_SHARED_STORE", value: valueIs(store), strip: suffixOf(":" + store)}}
		}},
	{name: "apache-httpd", volume: "otel-apache-agent", agentMount: pathIs(otelWebserverAgent),
		volumes: []string{"otel-apache-conf-dir"}, initContainers: []string{"otel-agent-attach-apache", otelWebserverClone},
		env: func(string, string) []otelEnv { return nil }},
	{name: "nginx", volume: "otel-nginx-agent", agentMount: pathIs(otelWebserverAgent),
		volumes: []string{"otel-nginx-conf-dir"}, initContainers: []string{"otel-agent-attach-nginx", otelWebserverClone},
		env: func(string, string) []otelEnv {
			return []otelEnv{{name: "LD_LIBRARY_PATH", value: valueIs(otelNginxLibrary), strip: suffixOf(":" + otelNginxLibrary)}}
		}},
	// the SDK alone adds only the env vars every language gets
	{name: "sdk", env: func(string, string) []otelEnv { return nil }},
}

// otelCommon gives the env vars the operator adds to every container it instruments, from injectCommonEnvVar, injectCommonSDKConfig and configureExporter in sdk.go and exporter.go
// the first is the key, the operator always adds the Pod name next to the resource attributes, so a container without it wasnt instrumented
// the exporter, propagator and sampler values come from the Instrumentation, which the Pod doesnt name, so for them no field manager owning them is the evidence
func otelCommon(o *resource.Object, c string) []otelEnv {
	plain := func(e map[string]any) bool {
		v, ok := e["value"].(string)
		return ok && v != ""
	}
	return []otelEnv{
		{name: "OTEL_RESOURCE_ATTRIBUTES_POD_NAME", key: true, value: fieldRefIs("metadata.name")},
		{name: "OTEL_RESOURCE_ATTRIBUTES_POD_UID", value: fieldRefIs("metadata.uid")},
		{name: "OTEL_RESOURCE_ATTRIBUTES_NODE_NAME", value: fieldRefIs("spec.nodeName")},
		{name: "OTEL_POD_IP", value: fieldRefIs("status.podIP")},
		{name: "OTEL_NODE_IP", value: fieldRefIs("status.hostIP")},
		// invoking otelServiceNames for the names the operator picks from, its defined below
		{name: "OTEL_SERVICE_NAME", value: valueIs(otelServiceNames(o, c)...)},
		// the operator always names the Pod in the resource attributes it writes, and adds its own after the user's, invoking resourceAttrs which is defined below
		{name: "OTEL_RESOURCE_ATTRIBUTES", value: func(e map[string]any) bool {
			v, _ := e["value"].(string)
			return strings.Contains(v, otelPodNameAttr)
		}, strip: resourceAttrs(c)},
		{name: "OTEL_EXPORTER_OTLP_ENDPOINT", value: plain},
		{name: "OTEL_PROPAGATORS", value: plain},
		{name: "OTEL_TRACES_SAMPLER", value: plain},
		{name: "OTEL_TRACES_SAMPLER_ARG", value: plain},
		{name: "OTEL_EXPORTER_OTLP_CERTIFICATE", value: plain},
		{name: "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", value: plain},
		{name: "OTEL_EXPORTER_OTLP_CLIENT_KEY", value: plain},
	}
}

// otelPodNameAttr is the resource attribute the operator always writes for the Pod's name, pointing at the env var it adds
const otelPodNameAttr = "k8s.pod.name=$(OTEL_RESOURCE_ATTRIBUTES_POD_NAME)"

// otelResourceKeys are the resource attributes the operator writes for a Pod, from createResourceMap and addParentResourceLabels in sdk.go
// otelResourceAlways are the ones it writes for every container unless the user set them
var (
	otelResourceKeys = []string{"k8s.container.name", "k8s.namespace.name", "k8s.node.name", "k8s.pod.name", "k8s.pod.uid",
		"service.instance.id", "service.namespace", "service.version",
		"k8s.replicaset.name", "k8s.replicaset.uid", "k8s.deployment.name", "k8s.deployment.uid", "k8s.statefulset.name", "k8s.statefulset.uid",
		"k8s.daemonset.name", "k8s.daemonset.uid", "k8s.job.name", "k8s.job.uid", "k8s.cronjob.name", "k8s.cronjob.uid"}
	otelResourceAlways = []string{"k8s.container.name", "k8s.namespace.name", "k8s.node.name", "k8s.pod.name", "service.instance.id", "service.namespace"}
)

// resourceAttrs gives back a strip for the OTEL_RESOURCE_ATTRIBUTES the user set in the container named c, the operator adds its attributes after the user's,
// sorted by key, each one the user didnt set; the longest such tail of attributes the operator writes for a Pod is taken off,
// and a value whose tail has an attribute the operator doesnt write for a Pod, like one from the Instrumentation, stays as it is
func resourceAttrs(c string) func(string) (string, bool) {
	return func(v string) (string, bool) {
		parts := strings.Split(v, ",")
		// going from the start, the first place the rest is the operator's is where its tail starts, invoking otelTail which is defined below
		for i := 1; i < len(parts); i++ {
			if otelTail(parts[:i], parts[i:], c) {
				return strings.Join(parts[:i], ","), true
			}
		}
		return "", false
	}
}

// otelTail tells if tail is what the operator added for the container named c after the user's attributes in user,
// each an attribute it writes for a Pod holding its value, sorted, no key in both, and each attribute it always writes in one of them
func otelTail(user, tail []string, c string) bool {
	keys := map[string]bool{}
	for _, p := range user {
		k, _, _ := strings.Cut(p, "=")
		keys[k] = true
	}
	prev := ""
	for _, p := range tail {
		k, val, _ := strings.Cut(p, "=")
		// checking if the operator writes it, in order, and the user didnt set it too
		if !containsName(otelResourceKeys, k) || k <= prev || keys[k] {
			return false
		}
		// checking if it holds what the operator writes for the Pod and the container
		if (k == "k8s.pod.name" && p != otelPodNameAttr) || (k == "k8s.container.name" && val != c) {
			return false
		}
		keys[k], prev = true, k
	}
	// checking each attribute the operator always writes is there
	for _, k := range otelResourceAlways {
		if !keys[k] {
			return false
		}
	}
	return true
}

// otelServiceNames gives back the names the operator picks the service name from for a bare Pod, chooseServiceName in sdk.go,
// the resource annotation, the app labels, the names of the Pod's owners, the Pod's name and the container's
func otelServiceNames(o *resource.Object, c string) []string {
	names := []string{o.GetName(), c, o.GetAnnotations()["resource.opentelemetry.io/service.name"]}
	labels := o.GetLabels()
	names = append(names, labels["app.kubernetes.io/instance"], labels["app.kubernetes.io/name"])
	// adding the owners' names, a Pod made by a workload is named after it
	for _, ref := range o.GetOwnerReferences() {
		names = append(names, ref.Name)
	}
	var out []string
	// keeping the names that arent empty
	for _, n := range names {
		// checking if its empty
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// otelTLSVolume tells if a volume is one configureExporter adds for the exporter's TLS secret or config map
func otelTLSVolume(name string) bool {
	return strings.HasPrefix(name, "otel-auto-secret-") || strings.HasPrefix(name, "otel-auto-configmap-")
}

// otelSidecar takes a bare Pod and removes the collector sidecar the operator added, its container, the volumes only it mounted and the injected label
// the label is the evidence and it must be owned by no field manager, the container and volumes go only when no field manager owns them either
func otelSidecar(o *resource.Object) {
	// checking if the operator wrote its label and no one sent it, invoking injected which is defined in injection.go
	if _, ok := o.GetLabels()[otelSidecarLabel]; !ok || !injected(o, "metadata", "labels", otelSidecarLabel) {
		return
	}
	spec, _ := o.Object["spec"].(map[string]any)
	// checking if the Pod has no spec
	if spec == nil {
		return
	}
	var removed []map[string]any
	// removing the sidecar, from the containers, or the init containers when the operator adds it as a native sidecar, invoking dropInjected which is defined in injection.go
	for _, field := range []string{"containers", "initContainers"} {
		removed = append(removed, dropInjected(o, spec, field, []string{otelSidecarContainer})...)
	}
	// checking if the sidecar is still there, someone sent it, so the label stays too
	if len(removed) == 0 {
		return
	}
	var names []string
	// naming the volumes the sidecar mounted, which come from the collector's spec
	for _, c := range removed {
		for _, m := range items(c, "volumeMounts") {
			// checking if no container left mounts it, invoking mounted which is defined in eksidentity.go
			if name, _ := m["name"].(string); name != "" && !mounted(spec, name) {
				names = append(names, name)
			}
		}
	}
	vols := dropInjected(o, spec, "volumes", names)
	labels := o.GetLabels()
	delete(labels, otelSidecarLabel)
	// invoking setLabels to write them back, its defined in defaults.go
	setLabels(o, labels)
	// invoking AddFinding to note the sidecar was left out, its defined in pkg/resource/resource.go
	what := "container " + otelSidecarContainer
	// checking if volumes went with it, if so the finding names them
	if len(vols) > 0 {
		names = nil
		for _, v := range vols {
			names = append(names, fmt.Sprint(v["name"]))
		}
		what += ", volumes " + listOrNone(names)
	}
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, OTelSidecarRemoved,
		"left out the collector sidecar the OpenTelemetry Operator added (%s and its %s label); "+
			"the operator adds it again when the Pod is created with its %s annotation", what, otelSidecarLabel, otelSidecarAnnotation)
}

// otelNamespaces takes the collected objects and gives back each Namespace's annotations keyed by its name, a Namespace without annotations is there with none
// the operator reads a Namespace's inject annotation for a Pod that doesnt set its own, so otelInstrumentation needs them
func otelNamespaces(objs []*resource.Object) map[string]map[string]string {
	out := map[string]map[string]string{}
	// going through each object, looking for Namespaces
	for _, o := range objs {
		// checking if its a Namespace, namespaceGK is defined in defaults.go
		if o.GroupVersionKind().GroupKind() != namespaceGK {
			continue
		}
		ann := o.GetAnnotations()
		// checking if it has no annotations, if so its kept with an empty map, the Namespace is still in the export
		if ann == nil {
			ann = map[string]string{}
		}
		out[o.GetName()] = ann
	}
	return out
}

// otelRequest tells if the Pod asks for the language key names, and if the ask is its Namespace's, the way annotationValue in the operator's annotation.go reads them
// the Pod's own value wins, false included; when it sets none the Namespace's counts, and only when the export has the Namespace, ns is nil when it doesnt
func otelRequest(pod, ns map[string]string, key string) (bool, bool) {
	// checking if the Pod sets the annotation, if so its value decides
	if v := pod[key]; v != "" {
		return !strings.EqualFold(v, "false"), false
	}
	v := ns[key]
	return v != "" && !strings.EqualFold(v, "false"), true
}

// otelInstrumentation takes a bare Pod and the annotations of each Namespace in the export, otelNamespaces gives them, and removes what the operator's
// auto-instrumentation added for each language the Pod's annotations, or its Namespace's, ask for,
// the init containers and volumes it copies the agent with, and in each instrumented container the agent's mount and the env vars pointing the app at it
// an env var the user set that the operator added to goes back to the user's value, one the user set that the operator kept stays as it is
func otelInstrumentation(o *resource.Object, namespaces map[string]map[string]string) {
	// checking if the Pod has managedFields, without them theres no telling what someone sent, and the user may have set the same env vars by hand
	if len(o.GetManagedFields()) == 0 {
		return
	}
	spec, _ := o.Object["spec"].(map[string]any)
	// checking if the Pod has no spec
	if spec == nil {
		return
	}
	ann, ns := o.GetAnnotations(), namespaces[o.GetNamespace()]
	var langs, containers, vols []string
	// fromNS tells, for each language that went, if the ask was the Namespace's
	fromNS := map[string]bool{}
	envs, mounts, kept := 0, 0, 0
	for _, l := range otelLangs {
		// checking if the Pod or its Namespace asks for this language, invoking otelRequest which is defined above
		ask, inNS := otelRequest(ann, ns, otelInjectPrefix+l.name)
		if !ask {
			continue
		}
		// invoking otelLangContainers to remove the language's set from the containers it instrumented, it's defined below
		done, e, m, k := otelLangContainers(o, spec, l)
		envs, mounts, kept = envs+e, mounts+m, kept+k
		// checking if no container's set went, if so the init containers and volumes stay, the containers left still need them
		if !done {
			continue
		}
		langs = append(langs, l.name)
		fromNS[l.name] = inNS
		// invoking otelDropLang to remove the language's init containers and volumes, it's defined below
		cs, vs := otelDropLang(o, spec, l)
		containers, vols = append(containers, cs...), append(vols, vs...)
	}
	// invoking otelGo to remove the Go agent, its defined below
	if ask, inNS := otelRequest(ann, ns, otelInjectPrefix+"go"); ask {
		if ok, goVols := otelGo(o, spec); ok {
			langs = append(langs, "go")
			fromNS["go"] = inNS
			containers = append(containers, otelGoContainer)
			vols = append(vols, goVols...)
		}
	}
	// checking if anything was removed
	if len(langs) == 0 {
		return
	}
	// removing the exporter's TLS volumes no container left mounts
	var tls []string
	for _, v := range items(spec, "volumes") {
		// checking if its a TLS volume and no container mounts it
		if name, _ := v["name"].(string); otelTLSVolume(name) && !mounted(spec, name) {
			tls = append(tls, name)
		}
	}
	for _, v := range dropInjected(o, spec, "volumes", tls) {
		vols = append(vols, fmt.Sprint(v["name"]))
	}
	o.Object["spec"] = spec
	// invoking listOrNone to name them, its defined in vault.go
	what := fmt.Sprintf("containers %s; volumes %s", listOrNone(containers), listOrNone(vols))
	// checking if env vars or mounts went from the app's containers, if so the finding counts them
	if envs+mounts > 0 {
		what += fmt.Sprintf("; %s and %s", text.Plural(envs, "env var", "env vars"), text.Plural(mounts, "mount", "mounts"))
	}
	// invoking otelWhen to name the annotations that asked, it's defined below
	msg := fmt.Sprintf("left out what the OpenTelemetry Operator's auto-instrumentation added for %s (%s); "+
		"the operator adds them again when the Pod is created %s",
		strings.Join(langs, ", "), what, otelWhen(o.GetNamespace(), langs, fromNS))
	// checking if an env var the user set went back to the user's value, if so the finding says so
	if kept > 0 {
		msg += fmt.Sprintf(". %s the user set %s back to the user's value", text.Plural(kept, "env var", "env vars"), text.Word(kept, "is", "are"))
	}
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, OTelInstrumentationRemoved, "%s", msg)
}

// otelLangContainers takes a bare Pod's spec and a language, and removes the language's set from each container it instrumented
// it gives back whether any container's set went, and the env vars and mounts that went and the user's env vars put back, otelContainer counts them
func otelLangContainers(o *resource.Object, spec map[string]any, l otelLang) (done bool, envs, mounts, kept int) {
	// going through each container, invoking otelContainer which is defined below
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			// checking if its one of the operator's own init containers
			if field == "initContainers" && otelOwnInit(l, c) {
				continue
			}
			// checking if the container's set went, if so its counts are added
			if e, m, k, ok := otelContainer(o, spec, field, c, l); ok {
				done = true
				envs, mounts, kept = envs+e, mounts+m, kept+k
			}
		}
	}
	return done, envs, mounts, kept
}

// otelDropLang takes a bare Pod's spec and a language whose set went, and removes the init containers that copy its agent and the volumes no container left mounts
// it gives back the names of the init containers and volumes removed, for the finding
func otelDropLang(o *resource.Object, spec map[string]any, l otelLang) (containers, vols []string) {
	// removing the init containers that copy the agent, invoking dropInjected which is defined in injection.go
	var names []string
	for _, c := range items(spec, "initContainers") {
		// checking if its one of the language's
		if otelOwnInit(l, c) {
			names = append(names, fmt.Sprint(c["name"]))
		}
	}
	for _, c := range dropInjected(o, spec, "initContainers", names) {
		containers = append(containers, fmt.Sprint(c["name"]))
	}
	// removing the language's volumes no container left mounts
	names = nil
	for _, v := range append([]string{l.volume}, l.volumes...) {
		// checking if a container still mounts it, invoking mounted which is defined in eksidentity.go
		if v != "" && !mounted(spec, v) {
			names = append(names, v)
		}
	}
	for _, v := range dropInjected(o, spec, "volumes", names) {
		vols = append(vols, fmt.Sprint(v["name"]))
	}
	return containers, vols
}

// otelWhen takes the Pod's Namespace, the languages removed and whether each ask was the Namespace's, and says when the operator adds them again
// the Pod's annotations and the Namespace's are named apart, joined with "and" when there are both
func otelWhen(namespace string, langs []string, fromNS map[string]bool) string {
	var podAnns, nsAnns []string
	// naming the annotation of each language, apart by where the ask was
	for _, l := range langs {
		// checking if the ask was the Namespace's
		if fromNS[l] {
			nsAnns = append(nsAnns, otelInjectPrefix+l)
		} else {
			podAnns = append(podAnns, otelInjectPrefix+l)
		}
	}
	var when []string
	// checking if the Pod asked for some, if so the finding names its annotations
	if len(podAnns) > 0 {
		when = append(when, fmt.Sprintf("with its %s %s", strings.Join(podAnns, ", "), text.Word(len(podAnns), "annotation", "annotations")))
	}
	// checking if the Namespace asked for some, if so the finding names it and its annotations
	if len(nsAnns) > 0 {
		when = append(when, fmt.Sprintf("in Namespace %s with the %s %s", namespace, strings.Join(nsAnns, ", "), text.Word(len(nsAnns), "annotation", "annotations")))
	}
	return strings.Join(when, " and ")
}

// otelOwnInit tells if the init container is one the operator adds for the language
func otelOwnInit(l otelLang, c map[string]any) bool {
	name, _ := c["name"].(string)
	return containsName(l.initContainers, name) || (l.initPrefix != "" && strings.HasPrefix(name, l.initPrefix))
}

// otelContainer takes a Pod, its spec, a container and a language, and removes the language's set from the container when the operator added it
// the set is the agent's mount, the language's env vars and the common ones; it goes only when the mount, each key env var and the Pod name env var
// are there as the operator writes them and no field manager owns them, then each other env var of the set goes when it holds the operator's value and no one sent it
// it gives back how many env vars and mounts went, how many env vars went back to the user's value, and if the set went
func otelContainer(o *resource.Object, spec map[string]any, field string, c map[string]any, l otelLang) (int, int, int, bool) {
	name, _ := c["name"].(string)
	path := ""
	// checking if the language has an agent volume, if so the container must mount it where the operator does and no one sent the mount
	if l.volume != "" {
		for _, m := range items(c, "volumeMounts") {
			p, _ := m["mountPath"].(string)
			// checking if its the agent's mount, invoking containerItem which is defined in eksidentity.go
			if m["name"] == l.volume && l.agentMount(p, name) && containerItem(o, field, name, "volumeMounts", "mountPath", p) {
				path = p
			}
		}
		// checking if the mount isnt there
		if path == "" {
			return 0, 0, 0, false
		}
	}
	set := append(l.env(path, name), otelCommon(o, name)...)
	// checking each key env var is there in the operator's form, invoking otelEnvState which is defined below
	for _, e := range set {
		// checking if its a key that isnt the operator's
		if st, _ := otelEnvState(o, field, name, c, e); e.key && st == "" {
			return 0, 0, 0, false
		}
	}
	kept := 0
	all := items(c, "env")
	gone := make([]bool, len(all))
	var env []any
	// going through each env var, marking the set's ones the operator added and taking its part off the ones it added to
	for i, item := range all {
		key, _ := item["name"].(string)
		var st, user string
		for _, e := range set {
			// checking if its this env var of the set
			if e.name == key {
				st, user = otelEnvState(o, field, name, c, e)
			}
		}
		switch st {
		case "added":
			gone[i] = true
			continue
		case "added to":
			item["value"] = user
			kept++
		}
		env = append(env, item)
	}
	var out []any
	envs := 0
	// removing the marked ones, keeping in its place each one a kept env var still points at with $(NAME), like the Pod name in resource attributes the user set
	for i, item := range all {
		// checking if it goes and nothing kept points at it, invoking otelReferenced which is defined below
		if gone[i] && !otelReferenced(env, fmt.Sprint(item["name"])) {
			envs++
			continue
		}
		out = append(out, item)
	}
	setOrDrop(c, "env", out)
	mounts := 0
	var keptMounts []any
	// going through each mount, removing the language's and the exporter's TLS mounts no one sent
	for _, m := range items(c, "volumeMounts") {
		vol, _ := m["name"].(string)
		p, _ := m["mountPath"].(string)
		// checking if its the agent's mount or another volume of the language or a TLS one, and no one sent it
		if (vol == l.volume || containsName(l.volumes, vol) || otelTLSVolume(vol)) && vol != "" && containerItem(o, field, name, "volumeMounts", "mountPath", p) {
			mounts++
			continue
		}
		keptMounts = append(keptMounts, m)
	}
	// invoking otelCloneMounts to put back the mounts the operator took off for Apache or nginx, its defined below
	keptMounts = append(keptMounts, otelCloneMounts(o, spec, field, c, l, keptMounts)...)
	setOrDrop(c, "volumeMounts", keptMounts)
	return envs, mounts, kept, true
}

// otelReferenced tells if one of the env vars points at the env var name with $(name) in its value
func otelReferenced(env []any, name string) bool {
	for _, e := range env {
		m, _ := e.(map[string]any)
		v, _ := m["value"].(string)
		// checking if it points at the env var
		if strings.Contains(v, "$("+name+")") {
			return true
		}
	}
	return false
}

// otelEnvState tells what the operator did with an env var of the set in a container, "added" when it holds the operator's value and no one sent it,
// "added to" with the user's value when someone sent it and the operator added its part, and "" otherwise
func otelEnvState(o *resource.Object, field, container string, c map[string]any, e otelEnv) (string, string) {
	for _, item := range items(c, "env") {
		// checking if its this env var
		if item["name"] != e.name {
			continue
		}
		// checking if no one sent it, if so it must hold the operator's value, invoking containerItem which is defined in eksidentity.go
		if containerItem(o, field, container, "env", "name", e.name) {
			if e.value(item) {
				return "added", ""
			}
			return "", ""
		}
		v, ok := item["value"].(string)
		// checking if the operator adds to the user's value and this one has its part
		if ok && e.strip != nil {
			if user, ok := e.strip(v); ok {
				return "added to", user
			}
		}
		return "", ""
	}
	return "", ""
}

// otelCloneMounts gives back the mounts to put back in an Apache or nginx container, the operator takes off the user's mounts under the config folder
// and keeps them in the clone init container it copies the config with; a mount goes back when the clone has it, the container doesnt,
// and a field manager owns it in the container, so the user sent it there
func otelCloneMounts(o *resource.Object, spec map[string]any, field string, c map[string]any, l otelLang, have []any) []any {
	// checking if the language clones the container
	if !containsName(l.initContainers, otelWebserverClone) {
		return nil
	}
	name, _ := c["name"].(string)
	paths := map[string]bool{}
	for _, m := range have {
		mm, _ := m.(map[string]any)
		p, _ := mm["mountPath"].(string)
		paths[p] = true
	}
	var out []any
	for _, clone := range items(spec, "initContainers") {
		// checking if its the clone of this container, the operator clones the container's image
		if clone["name"] != otelWebserverClone || clone["image"] != c["image"] {
			continue
		}
		for _, m := range items(clone, "volumeMounts") {
			p, _ := m["mountPath"].(string)
			vol, _ := m["name"].(string)
			// checking if the container doesnt have it, its not the operator's, and someone sent it in the container
			if !paths[p] && !containsName(l.volumes, vol) && !containerItem(o, field, name, "volumeMounts", "mountPath", p) {
				out = append(out, m)
				paths[p] = true
			}
		}
	}
	return out
}

// otelGo takes a Pod and its spec, removes the Go agent sidecar, its debug volume and the shareProcessNamespace the operator sets for it, tells if it did and gives back the volumes that went
// each goes only when no field manager owns it, and the sidecar must mount the debug folder as the operator writes it
func otelGo(o *resource.Object, spec map[string]any) (bool, []string) {
	found := false
	for _, c := range items(spec, "containers") {
		// checking if its the agent and it mounts the debug folder
		if c["name"] == otelGoContainer {
			for _, m := range items(c, "volumeMounts") {
				// checking if its the debug mount
				if m["name"] == otelGoVolume && m["mountPath"] == otelGoVolumePath {
					found = true
				}
			}
		}
	}
	// checking if the agent is there as the operator writes it, and no one sent it, invoking dropInjected which is defined in injection.go
	if !found || len(dropInjected(o, spec, "containers", []string{otelGoContainer})) == 0 {
		return false, nil
	}
	var vols []string
	// checking if no container left mounts the debug volume, if so it goes when no one sent it
	if !mounted(spec, otelGoVolume) && len(dropInjected(o, spec, "volumes", []string{otelGoVolume})) > 0 {
		vols = append(vols, otelGoVolume)
	}
	// checking if the operator set shareProcessNamespace and no one sent it
	if spec["shareProcessNamespace"] == true && injected(o, "spec", "shareProcessNamespace") {
		delete(spec, "shareProcessNamespace")
	}
	return true, vols
}

// valueIs gives back a check that an env var holds one of the values as a plain value
func valueIs(values ...string) func(map[string]any) bool {
	return func(e map[string]any) bool {
		v, ok := e["value"].(string)
		return ok && e["valueFrom"] == nil && containsName(values, v)
	}
}

// fieldRefIs gives back a check that an env var takes its value from the Pod's field at path
func fieldRefIs(path string) func(map[string]any) bool {
	return func(e map[string]any) bool {
		from, _ := e["valueFrom"].(map[string]any)
		ref, _ := from["fieldRef"].(map[string]any)
		return ref != nil && ref["fieldPath"] == path
	}
}

// pathIs gives back a check that the agent is mounted at path
func pathIs(path string) func(string, string) bool {
	return func(p, _ string) bool { return p == path }
}

// suffixOf gives back a strip that takes the first of the suffixes the value ends with off it
func suffixOf(suffixes ...string) func(string) (string, bool) {
	return func(v string) (string, bool) {
		for _, s := range suffixes {
			// checking if the value ends with it
			if strings.HasSuffix(v, s) {
				return strings.TrimSuffix(v, s), true
			}
		}
		return "", false
	}
}

// pythonPath gives back the user's PYTHONPATH from the one the operator wrote around it, prefix:user:suffix
func pythonPath(v string) (string, bool) {
	p, s := otelPythonPrefix+":", ":"+otelPythonSuffix
	// checking if the operator wrote both ends
	if !strings.HasPrefix(v, p) || !strings.HasSuffix(v, s) || len(v) < len(p)+len(s) {
		return "", false
	}
	return v[len(p) : len(v)-len(s)], true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
