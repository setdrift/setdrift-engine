// removes what Dapr's sidecar injector added to a bare Pod when it was created, the same way injection.go does for Istio
// the evidence is the dapr.io/sidecar-injected label, which the injector writes on each Pod it injects and which no field manager owns, together with a daprd container no field manager owns
// with that evidence, only the sidecar, its volumes, the env vars and mounts it gave the app's containers, and its labels go, each only when no field manager owns it, and the user's dapr.io annotations stay
// the names are from dapr/dapr pkg/injector at v1.19.3, consts/consts.go, patcher/sidecar_patcher.go, sidecar_volumes.go, sidecar_components.go and sidecar_container.go

package normalize

import (
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// DaprSidecarRemoved is the code of the finding on a Pod whose Dapr sidecar injection was left out
const DaprSidecarRemoved = "DAPR_SIDECAR_REMOVED"

// DaprInjectedLabel is the label Dapr's sidecar injector writes on each Pod it injects, its value is always true
const DaprInjectedLabel = "dapr.io/sidecar-injected"

// the names the injector gives what it adds, each removed only when no one sent it
const (
	// the sidecar, in the containers or, as a native sidecar, in the init containers
	daprContainer = "daprd"
	// the projected service account token the sidecar shows Sentry
	daprTokenVolume = "dapr-identity-token"
	// the socket the sidecar and the app talk over, asked for with dapr.io/unix-domain-socket-path
	daprSocketVolume = "dapr-unix-domain-socket"
	// the sockets shared with pluggable components, named in dapr.io/pluggable-components
	daprComponentsVolume = "dapr-components-unix-domain-socket"
	// the env var the injector gives each pluggable component, naming where the shared sockets are mounted
	daprComponentsEnv = "DAPR_COMPONENT_SOCKETS_FOLDER"
)

// the annotations that ask the injector for the app's socket mount and name the pluggable component containers
const (
	daprSocketPathAnnotation = "dapr.io/unix-domain-socket-path"
	daprComponentsAnnotation = "dapr.io/pluggable-components"
	// the annotation that asks the injector to add the containers the Pod's Components name in dapr.io/component-container
	daprInjectComponentsAnnotation = "dapr.io/inject-pluggable-components"
)

// daprLabels are the labels the injector adds next to the injected label, naming the app and saying if metrics are on
var daprLabels = []string{DaprInjectedLabel, "dapr.io/app-id", "dapr.io/metrics-enabled"}

// daprSidecar takes a bare Pod and removes what Dapr's sidecar injector added, the daprd container, its volumes,
// the env vars and socket mounts in the app's containers and the pluggable components, and its labels
func daprSidecar(o *resource.Object) {
	labels := o.GetLabels()
	// checking if the injector wrote its label and no one sent it, if not theres nothing Dapr added, invoking injected which is defined in injection.go
	if labels[DaprInjectedLabel] != "true" || !injected(o, "metadata", "labels", DaprInjectedLabel) {
		return
	}
	// checking if the Pod asked for the containers its Components name, if so it stays as it is
	// those containers are named in each Component, not in the Pod, so they cant be told apart, and with daprd gone the injector would add them again as duplicates
	if o.GetAnnotations()[daprInjectComponentsAnnotation] == "true" {
		return
	}
	spec, _, _ := unstructured.NestedMap(o.Object, "spec")
	// checking if the Pod has no spec, if so theres nothing to remove
	if spec == nil {
		return
	}
	var daprd map[string]any
	// removing the sidecar from wherever the injector put it, invoking dropInjected which is defined in injection.go
	for _, field := range []string{"containers", "initContainers"} {
		if removed := dropInjected(o, spec, field, []string{daprContainer}); len(removed) > 0 {
			daprd = removed[0]
		}
	}
	// checking if the sidecar stayed, the injector skips a Pod that has one, so someone sent it and the rest stays as it is
	if daprd == nil {
		return
	}

	ann := o.GetAnnotations()
	// what the injector wrote in the app's containers, read from the sidecar it wrote at the same time, invoking daprPort and daprProtocol which are defined below
	appEnv := map[string]string{
		"DAPR_HTTP_PORT": daprPort(daprd, "dapr-http"),
		"DAPR_GRPC_PORT": daprPort(daprd, "dapr-grpc"),
		"APP_PROTOCOL":   daprProtocol(daprd),
	}
	appMounts := map[string]string{daprSocketVolume: ann[daprSocketPathAnnotation]}
	// and what it wrote in the pluggable component containers, the folder the sidecar mounts the shared sockets at, invoking daprMountPath which is defined below
	componentsPath := daprMountPath(daprd, daprComponentsVolume)
	componentEnv := map[string]string{daprComponentsEnv: componentsPath}
	componentMounts := map[string]string{daprComponentsVolume: componentsPath}
	components := map[string]bool{}
	// reading which containers the Pod names as pluggable components
	for _, n := range strings.Split(ann[daprComponentsAnnotation], ",") {
		components[strings.TrimSpace(n)] = true
	}

	envs, mounts := 0, 0
	// going through each container, the injector gives the app's env vars and socket mount only to the containers, never the init containers
	for _, c := range items(spec, "containers") {
		name, _ := c["name"].(string)
		env, mnt := appEnv, appMounts
		// checking if its a pluggable component, if so it got the components env var and mount instead
		if components[name] {
			env, mnt = componentEnv, componentMounts
		}
		// invoking daprContainerItems to remove them, its defined below
		e, m := daprContainerItems(o, name, c, env, mnt)
		envs += e
		mounts += m
	}

	var vols []string
	// removing the injector's volumes no container still mounts, the injector skips a volume of the same name, so one a container the user sent mounts stays
	for _, v := range []string{daprTokenVolume, daprSocketVolume, daprComponentsVolume} {
		// checking if a container still mounts it, invoking mounted which is defined in eksidentity.go
		if mounted(spec, v) {
			continue
		}
		// invoking dropInjected to remove the volume if no one sent it
		if len(dropInjected(o, spec, "volumes", []string{v})) > 0 {
			vols = append(vols, v)
		}
	}
	o.Object["spec"] = spec

	// removing the labels the injector added that no one sent, the app-id label the user sent stays
	for _, l := range daprLabels {
		if _, ok := labels[l]; ok && injected(o, "metadata", "labels", l) {
			delete(labels, l)
		}
	}
	// invoking setLabels to write them back, its defined in defaults.go
	setLabels(o, labels)

	volumes := "no volumes"
	// checking if volumes went, if so the finding names them
	if len(vols) > 0 {
		volumes = text.Choose(len(vols) == 1, "volume ", "volumes ") + strings.Join(vols, ", ")
	}
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, DaprSidecarRemoved,
		"left out what Dapr's sidecar injection added (container daprd; %s; %s and %s in the app's containers; its labels); "+
			"the Dapr sidecar injector adds them again when the Pod is created with its dapr.io/enabled annotation",
		volumes, daprCount(envs, "env var", "env vars"), daprCount(mounts, "mount", "mounts"))
}

// daprCount says how many there are, or no and the plural when there are none
func daprCount(n int, singular, plural string) string {
	// checking if there are none
	if n == 0 {
		return "no " + plural
	}
	return text.Plural(n, singular, plural)
}

// daprContainerItems takes a Pod and one of its containers, removes the env vars the injector adds there that hold its value, and the mounts of its volumes at its path,
// each only when no field manager owns it, and gives back how many env vars and mounts went
// the injector adds an env var only when the container has none of that name, so one holding another value is the user's and stays
func daprContainerItems(o *resource.Object, name string, c map[string]any, env, mnts map[string]string) (int, int) {
	n := 0
	var kept []any
	// going through each env var, keeping the ones the injector didnt add
	for _, e := range items(c, "env") {
		key, _ := e["name"].(string)
		v, isString := e["value"].(string)
		want, ok := env[key]
		// checking if the injector adds it with this value and no one sent it, invoking containerItem which is defined in eksidentity.go
		if ok && isString && want != "" && v == want && containerItem(o, "containers", name, "env", "name", key) {
			n++
			continue
		}
		kept = append(kept, e)
	}
	// checking if an env var went, if so the rest are written back, invoking setOrDrop which is defined in defaults.go
	if n > 0 {
		setOrDrop(c, "env", kept)
	}

	m := 0
	kept = nil
	// going through each mount, keeping the ones the injector didnt add
	for _, mt := range items(c, "volumeMounts") {
		vol, _ := mt["name"].(string)
		path, _ := mt["mountPath"].(string)
		want, ok := mnts[vol]
		// checking if its the injector's volume at the path it mounts it and no one sent it
		if ok && want != "" && path == want && containerItem(o, "containers", name, "volumeMounts", "mountPath", path) {
			m++
			continue
		}
		kept = append(kept, mt)
	}
	// checking if a mount went, if so the rest are written back
	if m > 0 {
		setOrDrop(c, "volumeMounts", kept)
	}
	return n, m
}

// daprPort gives back the port of that name on the sidecar, as the injector writes it in the app's env, or an empty string
func daprPort(daprd map[string]any, name string) string {
	for _, p := range items(daprd, "ports") {
		// checking if its the port, invoking toInt which is defined in defaults.go
		if p["name"] == name {
			if n, ok := toInt(p["containerPort"]); ok {
				return strconv.FormatInt(n, 10)
			}
		}
	}
	return ""
}

// daprProtocol gives back the APP_PROTOCOL value the injector writes for the sidecar's --app-protocol and --app-ssl args, or an empty string for none
// like the injector's GetAppProtocol, http and grpc become https and grpcs with --app-ssl, no protocol is http, and one it doesnt know gets no env var
func daprProtocol(daprd map[string]any) string {
	args, _, _ := unstructured.NestedStringSlice(daprd, "args")
	proto, ssl := "", false
	for i, a := range args {
		// checking if its the protocol flag, its value is the next arg
		switch {
		case a == "--app-protocol" && i+1 < len(args):
			proto = strings.ToLower(args[i+1])
		case a == "--app-ssl":
			ssl = true
		}
	}
	// checking which protocol it is
	switch proto {
	case "grpcs", "https", "h2c":
		return proto
	case "http", "":
		return text.Choose(ssl, "https", "http")
	case "grpc":
		return text.Choose(ssl, "grpcs", "grpc")
	}
	return ""
}

// daprMountPath gives back where the sidecar mounts the volume, or an empty string when it doesnt
func daprMountPath(daprd map[string]any, vol string) string {
	for _, m := range items(daprd, "volumeMounts") {
		// checking if its the volume
		if m["name"] == vol {
			path, _ := m["mountPath"].(string)
			return path
		}
	}
	return ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
