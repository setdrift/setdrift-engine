// tests removing what the Datadog admission controller added to bare Pods, and that what someone sent stays

package normalize

import (
	"strings"
	"testing"
)

// ddConfigEnv gives back the env vars config injection writes in socket mode for a container, json list items, with a comma after
func ddConfigEnv(init bool, name string) string {
	it := "false"
	// checking if its an init container, its DD_EXTERNAL_ENV says so
	if init {
		it = "true"
	}
	return `{"name":"DD_INTERNAL_POD_UID","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.uid"}}},
	  {"name":"DD_EXTERNAL_ENV","value":"it-` + it + `,cn-` + name + `,pu-$(DD_INTERNAL_POD_UID)"},
	  {"name":"DD_ENTITY_ID","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.uid"}}},
	  {"name":"DD_DOGSTATSD_URL","value":"unix:///var/run/datadog/dsd.socket"},
	  {"name":"DD_TRACE_AGENT_URL","value":"unix:///var/run/datadog/apm.socket"},`
}

// ddTagEnv and ddKPIEnv are the env vars standard tags and library injection write in every container, with a comma after
const (
	ddTagEnv = `{"name":"DD_VERSION","value":"1.2"},{"name":"DD_SERVICE","value":"shop"},{"name":"DD_ENV","value":"prod"},`
	ddKPIEnv = `{"name":"DD_INSTRUMENTATION_INSTALL_TYPE","value":"k8s_lib_injection"},{"name":"DD_INSTRUMENTATION_INSTALL_ID","value":"a0000000-0000-0000-0000-000000000001"},
	  {"name":"DD_INSTRUMENTATION_INSTALL_TIME","value":"1798200000"},`
	ddSocketMount = `{"mountPath":"/var/run/datadog","name":"datadog","readOnly":true}`
)

// ddPod gives back a Pod as the three webhooks leave it, in socket mode with the Python library, with the given managedFields json, empty for none
func ddPod(managed string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop"` + managed + `,
	  "labels":{"app":"orders","admission.datadoghq.com/enabled":"true","tags.datadoghq.com/env":"prod","tags.datadoghq.com/service":"shop","tags.datadoghq.com/version":"1.2"},
	  "annotations":{"acme.example/owner":"shop","admission.datadoghq.com/python-lib.version":"v3",
	    "cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes":"datadog,datadog-auto-instrumentation,datadog-auto-instrumentation-etc",
	    "internal.apm.datadoghq.com/effective-injection-mode":"init_container (auto)","internal.apm.datadoghq.com/injection-source":"annotation",
	    "internal.apm.datadoghq.com/injected-libraries":"[{\"name\":\"injector\",\"image\":\"registry.datadoghq.com/apm-inject:0\",\"status\":\"injected\"},{\"name\":\"python\",\"image\":\"registry.datadoghq.com/dd-lib-python-init:v3\",\"status\":\"injected\"}]",
	    "internal.apm.datadoghq.com/injection-status":"injected"}},
	  "spec":{
	    "initContainers":[
	      {"name":"datadog-lib-python-init","image":"registry.datadoghq.com/dd-lib-python-init:v3","command":["/bin/sh","-c","--"],"env":[` + ddTagEnv + ddConfigEnv(true, "datadog-lib-python-init") + `{"name":"X","value":"y"}],
	        "volumeMounts":[{"mountPath":"/datadog-lib","name":"datadog-auto-instrumentation","subPath":"opt/datadog/apm/library/python"},` + ddSocketMount + `]},
	      {"name":"datadog-init-apm-inject","image":"registry.datadoghq.com/apm-inject:0","command":["/bin/sh","-c","--"],
	        "volumeMounts":[{"mountPath":"/datadog-inject","name":"datadog-auto-instrumentation","subPath":"opt/datadog-packages/datadog-apm-inject"},{"mountPath":"/datadog-etc","name":"datadog-auto-instrumentation-etc"}]},
	      {"name":"setup","image":"ghcr.io/acme/shop-setup:1.0","env":[` + ddKPIEnv + ddTagEnv + ddConfigEnv(true, "setup") + `{"name":"SETUP","value":"1"}],"volumeMounts":[` + ddSocketMount + `]}],
	    "containers":[
	      {"name":"app","image":"ghcr.io/acme/shop-api:1.0","env":[{"name":"DD_INJECT_START_TIME","value":"1798200060"},{"name":"DD_INJECT_SENDER_TYPE","value":"k8s"},
	          {"name":"LD_PRELOAD","value":"/opt/datadog-packages/datadog-apm-inject/stable/inject/launcher.preload.so"},` + ddKPIEnv + ddTagEnv + ddConfigEnv(false, "app") + `{"name":"SHOP_MODE","value":"live"}],
	        "volumeMounts":[{"mountPath":"/opt/datadog/apm/library","name":"datadog-auto-instrumentation","readOnly":true,"subPath":"opt/datadog/apm/library"},
	          {"mountPath":"/opt/datadog-packages/datadog-apm-inject","name":"datadog-auto-instrumentation","readOnly":true,"subPath":"opt/datadog-packages/datadog-apm-inject"},
	          {"mountPath":"/etc/ld.so.preload","name":"datadog-auto-instrumentation-etc","readOnly":true,"subPath":"ld.so.preload"},
	          {"mountPath":"/data","name":"data"},` + ddSocketMount + `]}],
	    "volumes":[{"name":"data","emptyDir":{}},{"name":"datadog","hostPath":{"path":"/var/run/datadog","type":"DirectoryOrCreate"}},
	      {"name":"datadog-auto-instrumentation","emptyDir":{}},{"name":"datadog-auto-instrumentation-etc","emptyDir":{}}]}}`
}

// ddApplied is managedFields json for a server-side apply of what the user sent, plus extra fields json among the annotations, the containers, and app's env vars and mounts, empty for none
func ddApplied(annotations, spec, env, mounts string) string {
	return `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	  "f:metadata":{"f:annotations":{"f:acme.example/owner":{},"f:admission.datadoghq.com/python-lib.version":{}` + annotations + `},
	    "f:labels":{"f:app":{},"f:admission.datadoghq.com/enabled":{},"f:tags.datadoghq.com/env":{},"f:tags.datadoghq.com/service":{},"f:tags.datadoghq.com/version":{}}},
	  "f:spec":{
	    "f:initContainers":{"k:{\"name\":\"setup\"}":{".":{},"f:name":{},"f:image":{},"f:env":{"k:{\"name\":\"SETUP\"}":{".":{},"f:name":{},"f:value":{}}}}},
	    "f:containers":{
	      "k:{\"name\":\"app\"}":{".":{},"f:name":{},"f:image":{},"f:env":{"k:{\"name\":\"SHOP_MODE\"}":{".":{},"f:name":{},"f:value":{}}` + env + `},"f:volumeMounts":{"k:{\"mountPath\":\"/data\"}":{".":{},"f:name":{},"f:mountPath":{}}` + mounts + `}}` + spec + `},
	    "f:volumes":{"k:{\"name\":\"data\"}":{".":{},"f:name":{},"f:emptyDir":{}}}}}}]`
}

// ddSent is the spec the user sent, what ddPod must come back to
const ddSent = `{"containers":[{"env":[{"name":"SHOP_MODE","value":"live"}],"image":"ghcr.io/acme/shop-api:1.0","name":"app","volumeMounts":[{"mountPath":"/data","name":"data"}]}],` +
	`"initContainers":[{"env":[{"name":"SETUP","value":"1"}],"image":"ghcr.io/acme/shop-setup:1.0","name":"setup"}],"volumes":[{"emptyDir":{},"name":"data"}]}`

// check that what the three webhooks added to a bare Pod is removed, with managedFields showing the user's apply, and the user's labels and annotations stay
func TestDatadogInjectionRemoved(t *testing.T) {
	o := parse(t, ddPod(ddApplied("", "", "", "")))
	got := run(t, o)
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got["spec"]); s != ddSent {
		t.Errorf("got  %s\nwant %s", s, ddSent)
	}
	if s := jsonOf(o.GetAnnotations()); s != `{"acme.example/owner":"shop","admission.datadoghq.com/python-lib.version":"v3"}` {
		t.Errorf("annotations %s", s)
	}
	if l := o.GetLabels(); len(l) != 5 {
		t.Errorf("labels %v", l)
	}
	// checking if one finding says what was left out
	msg := "init containers datadog-lib-python-init, datadog-init-apm-inject; volumes datadog-auto-instrumentation, datadog-auto-instrumentation-etc, datadog; 25 env vars and 5 mounts in the Pod's containers"
	if len(o.Findings) != 1 || o.Findings[0].Code != DatadogInjectionRemoved || !strings.Contains(o.Findings[0].Message, msg) {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that a Pod from files without managedFields loses only what library injection added, its record is the evidence, config injection and standard tags keep none
func TestDatadogInjectionFromFiles(t *testing.T) {
	o := parse(t, ddPod(""))
	got := run(t, o)
	// checking if the library's init containers and volumes went, and the socket volume and the setup container stayed
	if n := len(items(got, "spec", "initContainers")); n != 1 {
		t.Errorf("init containers %s", jsonOf(got["spec"]))
	}
	if v := jsonOf(items(got, "spec", "volumes")); v != `[{"emptyDir":{},"name":"data"},{"hostPath":{"path":"/var/run/datadog","type":"DirectoryOrCreate"},"name":"datadog"}]` {
		t.Errorf("volumes %s", v)
	}
	app := items(got, "spec", "containers")[0]
	// checking if app keeps the tags and config env vars and the socket mount, and lost the library's
	if n, m := len(items(app, "env")), len(items(app, "volumeMounts")); n != 9 || m != 2 {
		t.Errorf("app %s", jsonOf(app))
	}
	// checking if the record went and the autoscaler annotation lists only the socket volume
	if s := jsonOf(o.GetAnnotations()); s != `{"acme.example/owner":"shop","admission.datadoghq.com/python-lib.version":"v3","cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes":"datadog"}` {
		t.Errorf("annotations %s", s)
	}
}

// check that library injection's part stays whole when its record or one of its pieces isnt what it writes, config and tags still go
func TestDatadogLibraryNoEvidence(t *testing.T) {
	cases := map[string]string{
		// someone applied the Pod with the record already set, like one copied from another cluster
		"record owned": ddPod(ddApplied(`,"f:internal.apm.datadoghq.com/injection-status":{}`, "", "", "")),
		// injection was skipped, it added nothing
		"skipped": strings.Replace(ddPod(ddApplied("", "", "", "")), `injection-status":"injected"`, `injection-status":"skipped"`, 1),
		// the csi mode adds other volumes
		"csi mode": strings.Replace(ddPod(ddApplied("", "", "", "")), `init_container (auto)`, `csi`, 1),
		// an init container with another image than the record names
		"another image": strings.Replace(ddPod(ddApplied("", "", "", "")), `"image":"registry.datadoghq.com/apm-inject:0","command"`, `"image":"registry.datadoghq.com/apm-inject:1","command"`, 1),
		// someone sent LD_PRELOAD, library injection added its path to it, so the user's value cant be told apart
		"LD_PRELOAD owned": ddPod(ddApplied("", "", `,"k:{\"name\":\"LD_PRELOAD\"}":{".":{},"f:name":{},"f:value":{}}`, "")),
		// a library mount at another path
		"another mount": strings.Replace(ddPod(ddApplied("", "", "", "")), `"mountPath":"/opt/datadog/apm/library"`, `"mountPath":"/opt/lib"`, 1),
		// a record that doesnt parse
		"bad record": strings.Replace(ddPod(ddApplied("", "", "", "")), `"internal.apm.datadoghq.com/injected-libraries":"[`, `"internal.apm.datadoghq.com/injected-libraries":"x[`, 1),
	}
	for name, doc := range cases {
		o := parse(t, doc)
		got := run(t, o)
		// checking if the library's init containers and volumes stayed
		if n, v := len(items(got, "spec", "initContainers")), len(items(got, "spec", "volumes")); n != 3 || v != 3 {
			t.Errorf("%s: spec %s", name, jsonOf(got["spec"]))
		}
		// checking if the socket volume went, config injection's evidence is its own
		if strings.Contains(jsonOf(got["spec"]), `"hostPath"`) {
			t.Errorf("%s: socket volume stayed", name)
		}
	}
}

// check that config injection's and standard tags' env vars in a container stay together when one isnt what they write, or someone sent it
func TestDatadogConfigNoEvidence(t *testing.T) {
	cases := map[string]struct {
		doc  string
		keep []string
	}{
		// an unowned DD_EXTERNAL_ENV naming another container, so none of app's config env vars or its mount are config injection's
		"another value": {strings.Replace(ddPod(ddApplied("", "", "", "")), "cn-app,", "cn-web,", 1),
			[]string{"DD_EXTERNAL_ENV", "DD_ENTITY_ID", "DD_TRACE_AGENT_URL", "/var/run/datadog"}},
		// DD_AGENT_HOST naming a host that isnt a Service in the cluster's DNS, so its not service mode's
		"another host": {strings.Replace(ddPod(ddApplied("", "", "", "")), `{"name":"SHOP_MODE"`, `{"name":"DD_AGENT_HOST","value":"agent.shop"},{"name":"SHOP_MODE"`, 1),
			[]string{"DD_AGENT_HOST", "DD_ENTITY_ID"}},
		// a DD_ENV that isnt the label's, so app's tags arent standard tags'
		"tag value": {strings.Replace(ddPod(ddApplied("", "", "", "")), `{"name":"SHOP_MODE"`, `{"name":"DD_ENV","value":"staging"},{"name":"SHOP_MODE"`, 1),
			[]string{"DD_ENV", "DD_SERVICE", "DD_VERSION"}},
		// the user sent DD_ENTITY_ID, it stays, the rest go
		"owned": {ddPod(ddApplied("", "", `,"k:{\"name\":\"DD_ENTITY_ID\"}":{".":{},"f:name":{},"f:valueFrom":{}}`, "")), []string{"DD_ENTITY_ID"}},
	}
	for name, c := range cases {
		o := parse(t, c.doc)
		got := run(t, o)
		app := jsonOf(items(got, "spec", "containers")[0])
		for _, k := range c.keep {
			// checking if it stayed in app
			if !strings.Contains(app, k) {
				t.Errorf("%s: app lost %s, %s", name, k, app)
			}
		}
		// checking if what library injection added went anyway
		if strings.Contains(app, "LD_PRELOAD") {
			t.Errorf("%s: app kept LD_PRELOAD", name)
		}
	}
	// checking if the owned DD_ENTITY_ID was the only config env var left
	o := parse(t, ddPod(ddApplied("", "", `,"k:{\"name\":\"DD_ENTITY_ID\"}":{".":{},"f:name":{},"f:valueFrom":{}}`, "")))
	got := run(t, o)
	if n := len(items(items(got, "spec", "containers")[0], "env")); n != 2 {
		t.Errorf("app env %s", jsonOf(items(got, "spec", "containers")[0]))
	}
}

// check that a DD_EXTERNAL_ENV someone sent keeps the DD_INTERNAL_POD_UID it names as $(DD_INTERNAL_POD_UID), and the rest of config injection still goes
func TestDatadogExternalEnvKeepsPodUID(t *testing.T) {
	o := parse(t, ddPod(ddApplied("", "", `,"k:{\"name\":\"DD_EXTERNAL_ENV\"}":{".":{},"f:name":{},"f:value":{}}`, "")))
	got := run(t, o)
	app := jsonOf(items(got, "spec", "containers")[0])
	// checking if both stayed together
	if !strings.Contains(app, `"DD_EXTERNAL_ENV"`) || !strings.Contains(app, `"DD_INTERNAL_POD_UID"`) {
		t.Errorf("app kept DD_EXTERNAL_ENV without the DD_INTERNAL_POD_UID it names, %s", app)
	}
	// checking if the other config env vars went anyway
	if strings.Contains(app, "DD_ENTITY_ID") || strings.Contains(app, "DD_TRACE_AGENT_URL") {
		t.Errorf("app kept config injection's other env vars, %s", app)
	}
}

// check that nothing is removed from a Pod that turned the admission controller off
func TestDatadogDisabled(t *testing.T) {
	o := parse(t, strings.Replace(ddPod(ddApplied("", "", "", "")), `"admission.datadoghq.com/enabled":"true"`, `"admission.datadoghq.com/enabled":"false"`, 1))
	got := run(t, o)
	// checking if the containers and volumes stayed
	if n, v := len(items(got, "spec", "initContainers")), len(items(got, "spec", "volumes")); n != 3 || v != 4 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
	if len(o.Findings) != 0 {
		t.Errorf("findings %v", o.Findings)
	}
}

// check the other socket volume shapes, a socket each, and a CSI volume, and that a volume of another shape stays
func TestDatadogSocketVolumes(t *testing.T) {
	pod := func(vol string) string {
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop","labels":{"admission.datadoghq.com/enabled":"true"},` +
			`"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":{".":{},"f:name":{}}}}}}]},` +
			`"spec":{"containers":[{"name":"app","env":[{"name":"DD_TRACE_AGENT_URL","value":"unix:///var/run/datadog/apm.socket"},` +
			`{"name":"DD_ENTITY_ID","valueFrom":{"fieldRef":{"fieldPath":"metadata.uid"}}},{"name":"DD_AGENT_HOST","valueFrom":{"fieldRef":{"fieldPath":"status.hostIP"}}}],` +
			`"volumeMounts":[{"mountPath":"/var/run/datadog/apm.socket","name":"datadog-trace-agent","readOnly":true}]}],"volumes":[` + vol + `]}}`
	}
	for _, vol := range []string{
		`{"name":"datadog-trace-agent","hostPath":{"path":"/var/run/datadog/apm.socket","type":"Socket"}}`,
		`{"name":"datadog-trace-agent","csi":{"driver":"k8s.csi.datadoghq.com","readOnly":true,"volumeAttributes":{"type":"APMSocket"}}}`,
	} {
		o := parse(t, pod(vol))
		got := run(t, o)
		// checking if only app is left
		if s := jsonOf(got["spec"]); s != `{"containers":[{"name":"app"}]}` {
			t.Errorf("%s: got %s", vol, s)
		}
	}
	// a host path of a type config injection never writes is someone else's, so the mount and the URL in it stay
	o := parse(t, pod(`{"name":"datadog-trace-agent","hostPath":{"path":"/run/x","type":"File"}}`))
	got := run(t, o)
	if s := jsonOf(got["spec"]); !strings.Contains(s, "DD_TRACE_AGENT_URL") || !strings.Contains(s, "hostPath") {
		t.Errorf("got %s", s)
	}
}

// check that the tracer configs the Pod's annotation names, and the debug env vars it asks for, go with library injection
func TestDatadogTracerConfigs(t *testing.T) {
	doc := strings.Replace(ddPod(ddApplied(`,"f:admission.datadoghq.com/apm-inject.debug":{},"f:admission.datadoghq.com/apm-inject.tracer-configs":{}`, "", "", "")),
		`"acme.example/owner":"shop",`, `"acme.example/owner":"shop","admission.datadoghq.com/apm-inject.debug":"true",`+
			`"admission.datadoghq.com/apm-inject.tracer-configs":"[{\"name\":\"DD_PROFILING_ENABLED\",\"value\":\"true\"}]",`, 1)
	doc = strings.Replace(doc, `{"name":"DD_INJECT_START_TIME"`, `{"name":"DD_TRACE_DEBUG","value":"true"},{"name":"DD_PROFILING_ENABLED","value":"true"},{"name":"DD_INJECT_START_TIME"`, 1)
	doc = strings.Replace(doc, `{"name":"SETUP"`, `{"name":"DD_PROFILING_ENABLED","value":"true"},{"name":"SETUP"`, 1)
	o := parse(t, doc)
	got := run(t, o)
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got["spec"]); s != ddSent {
		t.Errorf("got  %s\nwant %s", s, ddSent)
	}
}

// ddModePod gives back a Pod as library injection leaves it in csi or image_volume mode with the Python library, with the user's apply as managedFields
// config injection and standard tags are left out, they're the same in every mode
func ddModePod(mode string) string {
	var inits, mounts, vols string
	// checking which mode, each writes its own init containers, mounts and volumes
	switch mode {
	case "csi":
		mounts = `{"mountPath":"/opt/datadog/apm/library/python","name":"dd-lib-python","readOnly":true},{"mountPath":"/etc/ld.so.preload","name":"datadog-auto-instrumentation-etc","readOnly":true},` +
			`{"mountPath":"/opt/datadog-packages/datadog-apm-inject","name":"datadog-auto-instrumentation","readOnly":true},`
		vols = `,{"name":"datadog-auto-instrumentation","csi":{"driver":"k8s.csi.datadoghq.com","readOnly":true,"volumeAttributes":{"dd.csi.datadog.com/library.package":"apm-inject",` +
			`"dd.csi.datadog.com/library.registry":"registry.datadoghq.com","dd.csi.datadog.com/library.version":"0","type":"DatadogLibrary"}}},` +
			`{"name":"datadog-auto-instrumentation-etc","csi":{"driver":"k8s.csi.datadoghq.com","readOnly":true,"volumeAttributes":{"type":"DatadogInjectorPreload"}}},` +
			`{"name":"dd-lib-python","csi":{"driver":"k8s.csi.datadoghq.com","readOnly":true,"volumeAttributes":{"dd.csi.datadog.com/library.package":"dd-lib-python-init",` +
			`"dd.csi.datadog.com/library.registry":"registry.datadoghq.com","dd.csi.datadog.com/library.version":"v3","type":"DatadogLibrary"}}}`
	case "image_volume":
		inits = `{"name":"datadog-apm-inject-preload","image":"registry.datadoghq.com/apm-inject:0","command":["/bin/sh","-c","--"],` +
			`"volumeMounts":[{"mountPath":"/opt/datadog-packages/datadog-apm-inject","name":"datadog-auto-instrumentation","readOnly":true,"subPath":"opt/datadog-packages/datadog-apm-inject"},` +
			`{"mountPath":"/datadog-etc","name":"datadog-auto-instrumentation-etc"}]},`
		mounts = `{"mountPath":"/opt/datadog/apm/library/python","name":"dd-lib-python","readOnly":true,"subPath":"datadog-init/package"},` +
			`{"mountPath":"/etc/ld.so.preload","name":"datadog-auto-instrumentation-etc","readOnly":true,"subPath":"ld.so.preload"},` +
			`{"mountPath":"/opt/datadog-packages/datadog-apm-inject","name":"datadog-auto-instrumentation","readOnly":true,"subPath":"opt/datadog-packages/datadog-apm-inject"},`
		vols = `,{"name":"datadog-auto-instrumentation","image":{"pullPolicy":"IfNotPresent","reference":"registry.datadoghq.com/apm-inject:0"}},` +
			`{"name":"datadog-auto-instrumentation-etc","emptyDir":{}},{"name":"dd-lib-python","image":{"pullPolicy":"IfNotPresent","reference":"registry.datadoghq.com/dd-lib-python-init:v3"}}`
	}
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop"` + ddApplied(`,"f:admission.datadoghq.com/apm-inject.injection-mode":{}`, "", "", "") + `,
	  "labels":{"app":"orders","admission.datadoghq.com/enabled":"true","tags.datadoghq.com/env":"prod","tags.datadoghq.com/service":"shop","tags.datadoghq.com/version":"1.2"},
	  "annotations":{"acme.example/owner":"shop","admission.datadoghq.com/python-lib.version":"v3","admission.datadoghq.com/apm-inject.injection-mode":"` + mode + `",
	    "cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes":"datadog-auto-instrumentation,datadog-auto-instrumentation-etc,dd-lib-python",
	    "internal.apm.datadoghq.com/effective-injection-mode":"` + mode + `","internal.apm.datadoghq.com/injection-source":"annotation",
	    "internal.apm.datadoghq.com/injected-libraries":"[{\"name\":\"injector\",\"image\":\"registry.datadoghq.com/apm-inject:0\",\"status\":\"injected\"},{\"name\":\"python\",\"image\":\"registry.datadoghq.com/dd-lib-python-init:v3\",\"status\":\"injected\"}]",
	    "internal.apm.datadoghq.com/injection-status":"injected"}},
	  "spec":{
	    "initContainers":[` + inits + `{"name":"setup","image":"ghcr.io/acme/shop-setup:1.0","env":[` + ddKPIEnv + `{"name":"SETUP","value":"1"}]}],
	    "containers":[
	      {"name":"app","image":"ghcr.io/acme/shop-api:1.0","env":[{"name":"DD_INJECT_START_TIME","value":"1798200060"},{"name":"DD_INJECT_SENDER_TYPE","value":"k8s"},
	          {"name":"LD_PRELOAD","value":"/opt/datadog-packages/datadog-apm-inject/stable/inject/launcher.preload.so"},` + ddKPIEnv + `{"name":"SHOP_MODE","value":"live"}],
	        "volumeMounts":[` + mounts + `{"mountPath":"/data","name":"data"}]}],
	    "volumes":[{"name":"data","emptyDir":{}}` + vols + `]}}`
}

// check that what library injection added in csi and image_volume mode is removed, its CSI or image volumes, mounts, env vars and the image volume mode's init container
func TestDatadogInjectionModes(t *testing.T) {
	for mode, msg := range map[string]string{
		"csi":          "volumes datadog-auto-instrumentation, datadog-auto-instrumentation-etc, dd-lib-python; 9 env vars and 3 mounts",
		"image_volume": "init container datadog-apm-inject-preload; volumes datadog-auto-instrumentation, datadog-auto-instrumentation-etc, dd-lib-python; 9 env vars and 3 mounts",
	} {
		o := parse(t, ddModePod(mode))
		got := run(t, o)
		// checking if only what the Pod was sent with is left, the mode annotation is the user's and stays
		if s := jsonOf(got["spec"]); s != ddSent {
			t.Errorf("%s: got  %s\nwant %s", mode, s, ddSent)
		}
		if s := jsonOf(o.GetAnnotations()); s != `{"acme.example/owner":"shop","admission.datadoghq.com/apm-inject.injection-mode":"`+mode+`","admission.datadoghq.com/python-lib.version":"v3"}` {
			t.Errorf("%s: annotations %s", mode, s)
		}
		// checking if the finding names what went
		if len(o.Findings) != 1 || !strings.Contains(o.Findings[0].Message, msg) {
			t.Errorf("%s: findings %v", mode, o.Findings)
		}
	}
}

// check that library injection's part stays whole in csi and image_volume mode when one of its volumes or mounts isnt what it writes
func TestDatadogModesNoEvidence(t *testing.T) {
	cases := map[string]string{
		// a CSI volume of another driver
		"csi driver": strings.Replace(ddModePod("csi"), `"driver":"k8s.csi.datadoghq.com","readOnly":true,"volumeAttributes":{"type":"DatadogInjectorPreload"}`,
			`"driver":"csi.acme.example","readOnly":true,"volumeAttributes":{"type":"DatadogInjectorPreload"}`, 1),
		// a CSI volume serving another version than the record names
		"csi version": strings.Replace(ddModePod("csi"), `"dd.csi.datadog.com/library.version":"v3"`, `"dd.csi.datadog.com/library.version":"v2"`, 1),
		// a CSI volume with an attribute library injection never writes
		"csi attribute": strings.Replace(ddModePod("csi"), `{"type":"DatadogInjectorPreload"}`, `{"type":"DatadogInjectorPreload","acme.example/x":"y"}`, 1),
		// the mode the record names doesnt match the volumes, the init_container mode writes empty dirs
		"mode": strings.Replace(ddModePod("csi"), `effective-injection-mode":"csi"`, `effective-injection-mode":"init_container"`, 1),
		// an image volume of another image than the record names
		"image": strings.Replace(ddModePod("image_volume"), `"reference":"registry.datadoghq.com/dd-lib-python-init:v3"`, `"reference":"registry.datadoghq.com/dd-lib-python-init:v2"`, 1),
		// an image volume pulled always, library injection pulls if not present
		"pull policy": strings.Replace(ddModePod("image_volume"), `"pullPolicy":"IfNotPresent","reference":"registry.datadoghq.com/apm-inject:0"`, `"pullPolicy":"Always","reference":"registry.datadoghq.com/apm-inject:0"`, 1),
		// the library mounted from another path in its image
		"subPath": strings.Replace(ddModePod("image_volume"), `"subPath":"datadog-init/package"`, `"subPath":"package"`, 1),
		// the preload init container with another image
		"preload image": strings.Replace(ddModePod("image_volume"), `"name":"datadog-apm-inject-preload","image":"registry.datadoghq.com/apm-inject:0"`, `"name":"datadog-apm-inject-preload","image":"registry.datadoghq.com/apm-inject:1"`, 1),
	}
	for name, doc := range cases {
		o := parse(t, doc)
		got := run(t, o)
		// checking if the library's volumes and LD_PRELOAD stayed
		if v := len(items(got, "spec", "volumes")); v != 4 || !strings.Contains(jsonOf(got["spec"]), "LD_PRELOAD") {
			t.Errorf("%s: spec %s", name, jsonOf(got["spec"]))
		}
		if len(o.Findings) != 0 {
			t.Errorf("%s: findings %v", name, o.Findings)
		}
	}
}

// check that config injection's service mode env vars go, DD_AGENT_HOST naming the node Agent's Service, and a host that isnt a Service stays with the rest of the set
func TestDatadogServiceMode(t *testing.T) {
	pod := func(host string) string {
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop","labels":{"admission.datadoghq.com/enabled":"true"},` +
			`"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":{".":{},"f:name":{}}}}}}]},` +
			`"spec":{"containers":[{"name":"app","env":[{"name":"DD_ENTITY_ID","valueFrom":{"fieldRef":{"fieldPath":"metadata.uid"}}},{"name":"DD_AGENT_HOST","value":"` + host + `"}]}]}}`
	}
	for host, want := range map[string]string{
		"datadog.datadog.svc.cluster.local":          `{"containers":[{"name":"app"}]}`,
		"datadog-agent.monitoring.svc.cluster.local": `{"containers":[{"name":"app"}]}`,
		// not a Service in the cluster's DNS, or not the form config injection writes, so its someone else's
		"agent.shop":                        "DD_ENTITY_ID",
		"datadog.svc.cluster.local":         "DD_ENTITY_ID",
		"a.b.c.svc.cluster.local":           "DD_ENTITY_ID",
		"Datadog.datadog.svc.cluster.local": "DD_ENTITY_ID",
	} {
		o := parse(t, pod(host))
		got := run(t, o)
		// checking if the env vars went, or stayed together
		if s := jsonOf(got["spec"]); !strings.Contains(s, want) {
			t.Errorf("%s: got %s", host, s)
		}
	}
}

// check that a library config annotation's env vars are the ones lib_config.go writes, in its order and format
func TestDatadogLibConfigEnv(t *testing.T) {
	cases := map[string]string{
		`{"library_language":"python","library_version":"v3","tracing_sampling_rate":0.5,"tracing_tags":["team:shop","tier:web"],"runtime_metrics_enabled":true,` +
			`"tracing_service_mapping":[{"from_key":"postgres","to_name":"shop-db"}]}`: "DD_RUNTIME_METRICS_ENABLED=true DD_TRACE_SAMPLE_RATE=0.50 DD_TAGS=team:shop,tier:web DD_TRACE_SERVICE_MAPPING=postgres:shop-db",
		`{"library_language":"all","log_injection_enabled":true,"tracing_rate_limit":100,"runtime_metrics_enabled":false}`: "DD_LOGS_INJECTION=true DD_RUNTIME_METRICS_ENABLED=false DD_TRACE_RATE_LIMIT=100",
		`{"service_name":"shop","env":"prod","tracing_enabled":false,"health_metrics_enabled":true,"tracing_agent_timeout":5,"tracing_header_tags":[{"header":"X-Cart","tag_name":"cart"},{"header":"X-User","tag_name":"user"}],` +
			`"tracing_partial_flush_min_spans":10,"tracing_debug":true,"tracing_log_level":"warn","tracing_methods":["a.b","c.d"],"tracing_propagation_style_inject":["datadog","tracecontext"],` +
			`"tracing_propagation_style_extract":["b3"],"data_streams_enabled":true}`: "DD_SERVICE=shop DD_ENV=prod DD_TRACE_ENABLED=false DD_TRACE_HEALTH_METRICS_ENABLED=true DD_TRACE_AGENT_TIMEOUT=5 " +
			"DD_TRACE_HEADER_TAGS=X-Cart:cart, X-User:user DD_TRACE_PARTIAL_FLUSH_MIN_SPANS=10 DD_TRACE_DEBUG=true DD_TRACE_LOG_LEVEL=warn DD_TRACE_METHODS=a.b;c.d " +
			"DD_PROPAGATION_STYLE_INJECT=datadog,tracecontext DD_PROPAGATION_STYLE_EXTRACT=b3 DD_DATA_STREAMS_ENABLED=true",
		// an empty list is still written, as an empty value
		`{"tracing_tags":[]}`: "DD_TAGS=",
		// one that doesnt parse, or isnt there, gives none
		`{"tracing_rate_limit":"x"}`: "",
		"":                           "",
	}
	for raw, want := range cases {
		var got []string
		for _, e := range ddLibConfigEnv(raw) {
			got = append(got, e[0]+"="+e[1])
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%s:\ngot  %s\nwant %s", raw, s, want)
		}
	}
}

// ddLibConfigPod gives back ddPod with Python and all languages library configs, and their env vars in app and setup, with app's DD_TRACE_SAMPLE_RATE holding rate
func ddLibConfigPod(rate string) string {
	doc := strings.Replace(ddPod(ddApplied(`,"f:admission.datadoghq.com/python-lib.config.v1":{},"f:admission.datadoghq.com/all-lib.config.v1":{}`, "", "", "")),
		`"acme.example/owner":"shop",`, `"acme.example/owner":"shop",`+
			`"admission.datadoghq.com/python-lib.config.v1":"{\"tracing_sampling_rate\":0.5,\"runtime_metrics_enabled\":true}",`+
			`"admission.datadoghq.com/all-lib.config.v1":"{\"tracing_rate_limit\":100,\"runtime_metrics_enabled\":false}",`, 1)
	// the Python config goes first, so its DD_RUNTIME_METRICS_ENABLED wins over the one for all languages
	env := `{"name":"DD_TRACE_RATE_LIMIT","value":"100"},{"name":"DD_TRACE_SAMPLE_RATE","value":"%s"},{"name":"DD_RUNTIME_METRICS_ENABLED","value":"true"},`
	doc = strings.Replace(doc, `{"name":"DD_INJECT_START_TIME"`, strings.Replace(env, "%s", rate, 1)+`{"name":"DD_INJECT_START_TIME"`, 1)
	return strings.Replace(doc, `{"name":"SETUP"`, strings.Replace(env, "%s", "0.50", 1)+`{"name":"SETUP"`, 1)
}

// check that the env vars of the library config annotations go with library injection, and stay with its install env vars when one holds another value
func TestDatadogLibConfig(t *testing.T) {
	o := parse(t, ddLibConfigPod("0.50"))
	got := run(t, o)
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got["spec"]); s != ddSent {
		t.Errorf("got  %s\nwant %s", s, ddSent)
	}
	// a sample rate the annotations dont name, so app's library config and install env vars arent library injection's, setup's still go
	o = parse(t, ddLibConfigPod("0.25"))
	got = run(t, o)
	app := jsonOf(items(got, "spec", "containers")[0])
	for _, k := range []string{"DD_TRACE_SAMPLE_RATE", "DD_TRACE_RATE_LIMIT", "DD_INSTRUMENTATION_INSTALL_TYPE"} {
		// checking if it stayed in app
		if !strings.Contains(app, k) {
			t.Errorf("app lost %s, %s", k, app)
		}
	}
	if setup := jsonOf(items(got, "spec", "initContainers")[0]); strings.Contains(setup, "DD_") {
		t.Errorf("setup kept %s", setup)
	}
}

// ddTarget is the target single step instrumentation applied, as it writes it in its record and env var, escaped for json
const ddTarget = `{\"name\":\"shop-ssi\",\"podSelector\":{\"matchLabels\":{\"acme.example/ssi\":\"true\"}},\"ddTraceVersions\":{\"python\":\"v3\"},` +
	`\"ddTraceConfigs\":[{\"name\":\"DD_PROFILING_ENABLED\",\"value\":\"auto\"}]}`

// ddSingleStepPod gives back ddPod as single step instrumentation leaves it, picked by a target, with the target's env var in app holding target
func ddSingleStepPod(target string) string {
	doc := strings.ReplaceAll(ddPod(ddApplied("", "", "", "")), "k8s_lib_injection", "k8s_single_step")
	doc = strings.Replace(doc, `"internal.apm.datadoghq.com/injection-source":"annotation"`,
		`"internal.apm.datadoghq.com/injection-source":"static","internal.apm.datadoghq.com/applied-config":"`+ddTarget+`"`, 1)
	env := `{"name":"DD_INSTRUMENTATION_APPLIED_TARGET","value":"%s"},{"name":"DD_RUNTIME_METRICS_ENABLED","value":"true"},{"name":"DD_TRACE_HEALTH_METRICS_ENABLED","value":"true"},` +
		`{"name":"DD_LOGS_INJECTION","value":"true"},{"name":"DD_TRACE_ENABLED","value":"true"},{"name":"DD_PROFILING_ENABLED","value":"auto"},`
	doc = strings.Replace(doc, `{"name":"DD_INJECT_START_TIME"`, strings.Replace(env, "%s", target, 1)+`{"name":"DD_INJECT_START_TIME"`, 1)
	// language detection writes app's detected languages, none here, and if it was on
	doc = strings.Replace(doc, `{"name":"SHOP_MODE","value":"live"}`, `{"name":"SHOP_MODE","value":"live"},{"name":"DD_INSTRUMENTATION_LANGUAGES_DETECTED"},`+
		`{"name":"DD_INSTRUMENTATION_LANGUAGE_DETECTION_INJECTION_ENABLED","value":"true"}`, 1)
	return strings.Replace(doc, `{"name":"SETUP"`, strings.Replace(env, "%s", ddTarget, 1)+`{"name":"DD_SERVICE_K8S_ENV_SOURCE","value":"existing=shop"},{"name":"SETUP"`, 1)
}

// check that what single step instrumentation adds goes with library injection, the target's record, tracer configs, default library config, language detection and service source
func TestDatadogSingleStep(t *testing.T) {
	o := parse(t, ddSingleStepPod(ddTarget))
	got := run(t, o)
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got["spec"]); s != ddSent {
		t.Errorf("got  %s\nwant %s", s, ddSent)
	}
	// checking if the record went with the rest of library injection's annotations
	if _, ok := o.GetAnnotations()[ddAppliedAnnotation]; ok {
		t.Errorf("annotations %v", o.GetAnnotations())
	}
	// a target env var that isnt the record's, so app's install and single step env vars arent library injection's
	o = parse(t, ddSingleStepPod(`{\"name\":\"other\"}`))
	got = run(t, o)
	app := jsonOf(items(got, "spec", "containers")[0])
	for _, k := range []string{"DD_INSTRUMENTATION_APPLIED_TARGET", "DD_TRACE_ENABLED", "DD_INSTRUMENTATION_INSTALL_TYPE", "DD_INSTRUMENTATION_LANGUAGES_DETECTED"} {
		// checking if it stayed in app
		if !strings.Contains(app, k) {
			t.Errorf("app lost %s, %s", k, app)
		}
	}
	// the default library config in a Pod library injection was asked for by annotation is someone else's, it stays and the rest goes
	doc := strings.Replace(ddPod(ddApplied("", "", "", "")), `{"name":"SHOP_MODE"`, `{"name":"DD_TRACE_ENABLED","value":"true"},{"name":"SHOP_MODE"`, 1)
	o = parse(t, doc)
	got = run(t, o)
	if s := jsonOf(items(got, "spec", "containers")[0]); !strings.Contains(s, "DD_TRACE_ENABLED") || strings.Contains(s, "DD_INSTRUMENTATION_INSTALL_TYPE") {
		t.Errorf("app %s", s)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
