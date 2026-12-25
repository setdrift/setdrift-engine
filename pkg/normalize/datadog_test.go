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
		// DD_AGENT_HOST naming a Service, the service mode, which cant be checked
		"service mode": {strings.Replace(ddPod(ddApplied("", "", "", "")), `{"name":"SHOP_MODE"`, `{"name":"DD_AGENT_HOST","value":"datadog-agent.datadog.svc.cluster.local"},{"name":"SHOP_MODE"`, 1),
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
