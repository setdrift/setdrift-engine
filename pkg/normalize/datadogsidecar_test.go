// tests removing what the Datadog agent sidecar webhook added to bare Pods, and that what someone sent stays

package normalize

import (
	"strings"
	"testing"
)

// ddSidecarSockets are the socket env vars config injection writes and the fargate provider writes again in the app's containers, with a comma after
const ddSidecarSockets = `{"name":"DD_DOGSTATSD_URL","value":"unix:///var/run/datadog/dsd.socket"},{"name":"DD_TRACE_AGENT_URL","value":"unix:///var/run/datadog/apm.socket"},`

// ddSidecarMount is the fargate provider's socket mount, in every container
const ddSidecarMount = `{"mountPath":"/var/run/datadog","name":"ddsockets"}`

// ddSidecarPod gives back a Pod as config injection, standard tags and the agent sidecar webhook for fargate with a read only root filesystem leave it,
// as on the kind run of inject-datadog.sh, with the given managedFields json, empty for none
func ddSidecarPod(managed string) string {
	external := func(init bool, name string) string {
		it := "false"
		// checking if its an init container, its DD_EXTERNAL_ENV says so
		if init {
			it = "true"
		}
		return `{"name":"DD_INTERNAL_POD_UID","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.uid"}}},` +
			`{"name":"DD_EXTERNAL_ENV","value":"it-` + it + `,cn-` + name + `,pu-$(DD_INTERNAL_POD_UID)"},` +
			`{"name":"DD_ENTITY_ID","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.uid"}}},` + ddSidecarSockets
	}
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop"` + managed + `,
	  "labels":{"app":"orders","admission.datadoghq.com/enabled":"true","agent.datadoghq.com/sidecar":"fargate","tags.datadoghq.com/env":"prod","tags.datadoghq.com/service":"shop","tags.datadoghq.com/version":"1.2"},
	  "annotations":{"acme.example/owner":"shop","cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes":"datadog,ddsockets"}},
	  "spec":{"shareProcessNamespace":true,
	    "initContainers":[
	      {"name":"setup","image":"ghcr.io/acme/shop-setup:1.0","env":[` + ddTagEnv + external(true, "setup") + `{"name":"SETUP","value":"1"}],"volumeMounts":[` + ddSidecarMount + `]},
	      {"name":"init-copy-agent-config","image":"registry.datadoghq.com/agent:7.87.0","command":["sh","-c","cp -R /etc/datadog-agent/* /agent-config/"],
	        "env":[` + external(true, "init-copy-agent-config") + ddTagEnv + `{"name":"Z","value":"z"}],
	        "volumeMounts":[{"mountPath":"/agent-config","name":"agent-config"},` + ddSidecarMount + `]}],
	    "containers":[
	      {"name":"app","image":"ghcr.io/acme/shop-api:1.0","env":[` + ddTagEnv + external(false, "app") + `{"name":"SHOP_MODE","value":"live"}],
	        "volumeMounts":[{"mountPath":"/data","name":"data"},` + ddSidecarMount + `]},
	      {"name":"datadog-agent-injected","image":"registry.datadoghq.com/agent:7.87.0","env":[` + external(false, "datadog-agent-injected") + ddTagEnv + `
	          {"name":"DD_API_KEY","valueFrom":{"secretKeyRef":{"key":"api-key","name":"datadog-secret"}}},{"name":"DD_SITE","value":"datadoghq.com"},
	          {"name":"DD_EKS_FARGATE","value":"true"},{"name":"DD_APM_RECEIVER_SOCKET","value":"/var/run/datadog/apm.socket"},{"name":"DD_DOGSTATSD_SOCKET","value":"/var/run/datadog/dsd.socket"}],
	        "resources":{"limits":{"cpu":"200m","memory":"256Mi"},"requests":{"cpu":"200m","memory":"256Mi"}},"securityContext":{"readOnlyRootFilesystem":true},
	        "volumeMounts":[{"mountPath":"/etc/datadog-agent","name":"agent-config"},{"mountPath":"/opt/datadog-agent/run","name":"agent-option"},{"mountPath":"/tmp","name":"agent-tmp"},
	          {"mountPath":"/var/log/datadog","name":"agent-log"},{"mountPath":"/etc/datadog-agent/certificates","name":"agent-ca-cert","readOnly":true},` + ddSidecarMount + `]}],
	    "volumes":[{"name":"data","emptyDir":{}},{"name":"agent-config","emptyDir":{}},{"name":"agent-option","emptyDir":{}},{"name":"agent-tmp","emptyDir":{}},{"name":"agent-log","emptyDir":{}},
	      {"name":"agent-ca-cert","configMap":{"name":"datadog-ca-cert"}},{"name":"ddsockets","emptyDir":{}}]}}`
}

// ddSidecarApplied is managedFields json for a server-side apply of what the user sent, plus extra fields json among the spec and app's env vars and mounts, empty for none
func ddSidecarApplied(spec, env, mounts string) string {
	return `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	  "f:metadata":{"f:annotations":{"f:acme.example/owner":{}},
	    "f:labels":{"f:app":{},"f:admission.datadoghq.com/enabled":{},"f:agent.datadoghq.com/sidecar":{},"f:tags.datadoghq.com/env":{},"f:tags.datadoghq.com/service":{},"f:tags.datadoghq.com/version":{}}},
	  "f:spec":{
	    "f:initContainers":{"k:{\"name\":\"setup\"}":{".":{},"f:name":{},"f:image":{},"f:env":{"k:{\"name\":\"SETUP\"}":{".":{},"f:name":{},"f:value":{}}}}},
	    "f:containers":{
	      "k:{\"name\":\"app\"}":{".":{},"f:name":{},"f:image":{},"f:env":{"k:{\"name\":\"SHOP_MODE\"}":{".":{},"f:name":{},"f:value":{}}` + env + `},"f:volumeMounts":{"k:{\"mountPath\":\"/data\"}":{".":{},"f:name":{},"f:mountPath":{}}` + mounts + `}}},
	    "f:volumes":{"k:{\"name\":\"data\"}":{".":{},"f:name":{},"f:emptyDir":{}}}` + spec + `}}}]`
}

// ddSidecarSent is the spec the user sent, what ddSidecarPod must come back to
const ddSidecarSent = `{"containers":[{"env":[{"name":"SHOP_MODE","value":"live"}],"image":"ghcr.io/acme/shop-api:1.0","name":"app","volumeMounts":[{"mountPath":"/data","name":"data"}]}],` +
	`"initContainers":[{"env":[{"name":"SETUP","value":"1"}],"image":"ghcr.io/acme/shop-setup:1.0","name":"setup"}],"volumes":[{"emptyDir":{},"name":"data"}]}`

// check that what the agent sidecar webhook and the others added to a bare Pod is removed, with managedFields showing the user's apply, and the user's labels and annotations stay
func TestDatadogSidecarRemoved(t *testing.T) {
	o := parse(t, ddSidecarPod(ddSidecarApplied("", "", "")))
	got := run(t, o)
	// checking if only what the Pod was sent with is left, shareProcessNamespace gone
	if s := jsonOf(got["spec"]); s != ddSidecarSent {
		t.Errorf("got  %s\nwant %s", s, ddSidecarSent)
	}
	// checking if the autoscaler annotation went, it listed the socket volume and config injection's, which the fargate provider removed
	if s := jsonOf(o.GetAnnotations()); s != `{"acme.example/owner":"shop"}` {
		t.Errorf("annotations %s", s)
	}
	if l := o.GetLabels(); len(l) != 6 {
		t.Errorf("labels %v", l)
	}
	// checking if one finding names the sidecar and its init container
	msg := "init container init-copy-agent-config; container datadog-agent-injected; volumes agent-config, agent-option, agent-tmp, agent-log, ddsockets, agent-ca-cert; 16 env vars and 2 mounts"
	if len(o.Findings) != 1 || o.Findings[0].Code != DatadogInjectionRemoved || !strings.Contains(o.Findings[0].Message, msg) ||
		!strings.Contains(o.Findings[0].Message, "the agent sidecar when the Pod matches its selector") {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that the sidecar stays whole when theres no telling the webhook added it, a Pod from files, or someone sent the container
func TestDatadogSidecarNoEvidence(t *testing.T) {
	cases := map[string]string{
		// a Pod from files has no managedFields, the sidecar keeps no record
		"from files": ddSidecarPod(""),
		// someone applied the Pod with the Agent container already in it, like one copied from another cluster
		"container owned": ddSidecarPod(ddSidecarApplied(`,"f:containers":{"k:{\"name\":\"datadog-agent-injected\"}":{".":{},"f:name":{}}}`, "", "")),
	}
	for name, doc := range cases {
		o := parse(t, doc)
		got := run(t, o)
		spec := jsonOf(got["spec"])
		// checking if the Agent container, its init container, the socket mount and shareProcessNamespace stayed
		for _, keep := range []string{`"name":"datadog-agent-injected"`, `"name":"init-copy-agent-config"`, `"name":"ddsockets"`, `"shareProcessNamespace":true`} {
			if !strings.Contains(spec, keep) {
				t.Errorf("%s: lost %s, %s", name, keep, spec)
			}
		}
	}
}

// check that what someone sent stays, a socket env var and mount of their own, shareProcessNamespace, and an init container of the webhook's name doing something else
func TestDatadogSidecarKeepsSent(t *testing.T) {
	doc := strings.Replace(ddSidecarPod(ddSidecarApplied(`,"f:shareProcessNamespace":{}`,
		`,"k:{\"name\":\"DD_TRACE_AGENT_URL\"}":{".":{},"f:name":{},"f:value":{}}`, `,"k:{\"mountPath\":\"/var/run/datadog\"}":{".":{},"f:name":{},"f:mountPath":{}}`)),
		`"command":["sh","-c","cp -R /etc/datadog-agent/* /agent-config/"]`, `"command":["sh","-c","cp -R /etc/acme/* /agent-config/"]`, 1)
	o := parse(t, doc)
	got := run(t, o)
	spec := jsonOf(got["spec"])
	// checking if the Agent container went anyway
	if strings.Contains(spec, `"name":"datadog-agent-injected"`) {
		t.Errorf("kept the Agent container, %s", spec)
	}
	// checking if shareProcessNamespace and the init container stayed
	if !strings.Contains(spec, `"shareProcessNamespace":true`) || !strings.Contains(spec, `"name":"init-copy-agent-config"`) {
		t.Errorf("lost what was sent, %s", spec)
	}
	app := jsonOf(items(got, "spec", "containers")[0])
	// checking if app kept its socket env var and mount, and the volume they need, and lost the other socket env var
	if !strings.Contains(app, `"DD_TRACE_AGENT_URL"`) || !strings.Contains(app, `"mountPath":"/var/run/datadog"`) || !strings.Contains(spec, `{"emptyDir":{},"name":"ddsockets"}`) {
		t.Errorf("app lost what was sent, %s", app)
	}
	if strings.Contains(app, `"DD_DOGSTATSD_URL"`) || strings.Contains(app, `"DD_ENTITY_ID"`) {
		t.Errorf("app kept config injection's env vars, %s", app)
	}
	// checking if the agent-config volume the kept init container mounts stayed, and the Agent's other volumes went
	if !strings.Contains(spec, `"name":"agent-config"`) || strings.Contains(spec, `"name":"agent-tmp"`) {
		t.Errorf("volumes %s", spec)
	}
}

// check that without the fargate provider the sidecar goes, and a socket volume mounted as the fargate provider does stays, its not the webhook's
func TestDatadogSidecarNotFargate(t *testing.T) {
	doc := strings.Replace(ddSidecarPod(ddSidecarApplied("", "", "")), `{"name":"DD_EKS_FARGATE","value":"true"},`, "", 1)
	o := parse(t, doc)
	got := run(t, o)
	spec := jsonOf(got["spec"])
	// checking if the Agent container went, and the socket mounts, volume and shareProcessNamespace stayed
	if strings.Contains(spec, `"name":"datadog-agent-injected"`) || !strings.Contains(spec, `"shareProcessNamespace":true`) || !strings.Contains(spec, `{"emptyDir":{},"name":"ddsockets"}`) {
		t.Errorf("spec %s", spec)
	}
	// checking if app kept the socket env vars, theres no telling theyre config injection's
	if app := jsonOf(items(got, "spec", "containers")[0]); !strings.Contains(app, `"DD_TRACE_AGENT_URL"`) {
		t.Errorf("app %s", app)
	}
}

// check that the webhook's record of a skip goes when no one sent it, and stays when someone did
func TestDatadogSidecarSkipped(t *testing.T) {
	pod := func(managed string) string {
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop","labels":{"agent.datadoghq.com/sidecar":"fargate"},` +
			`"annotations":{"acme.example/owner":"shop","internal.agent.datadoghq.com/sidecar-injection-status":"skipped",` +
			`"internal.agent.datadoghq.com/sidecar-injection-error":"Agent sidecar Secret datadog-secret was not found"}` + managed + `},` +
			`"spec":{"containers":[{"name":"app","image":"ghcr.io/acme/shop-api:1.0"}]}}`
	}
	for _, managed := range []string{"", `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:annotations":{"f:acme.example/owner":{}}}}}]`} {
		o := parse(t, pod(managed))
		run(t, o)
		// checking if only the user's annotation is left, with a finding
		if s := jsonOf(o.GetAnnotations()); s != `{"acme.example/owner":"shop"}` {
			t.Errorf("annotations %s", s)
		}
		if len(o.Findings) != 1 || !strings.Contains(o.Findings[0].Message, "the agent sidecar's record of a skip") {
			t.Errorf("findings %v", o.Findings)
		}
	}
	// a Pod applied with the record, like one copied from another cluster, keeps it
	o := parse(t, pod(`,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:annotations":{`+
		`"f:acme.example/owner":{},"f:internal.agent.datadoghq.com/sidecar-injection-status":{},"f:internal.agent.datadoghq.com/sidecar-injection-error":{}}}}}]`))
	run(t, o)
	if len(o.GetAnnotations()) != 3 || len(o.Findings) != 0 {
		t.Errorf("annotations %v, findings %v", o.GetAnnotations(), o.Findings)
	}
}

// ddSidecarSkippedPod gives back a Pod the webhook skipped for the fargate provider after config injection and standard tags ran, with the given label and managedFields json,
// the fargate provider took config injection's socket volume and mounts, its socket env vars and the autoscaler annotation stay, as datadog-agent 7.87.0 agent_sidecar.go leaves it
func ddSidecarSkippedPod(label, managed string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop"` + managed + `,
	  "labels":{"app":"orders","admission.datadoghq.com/enabled":"true",` + label + `"tags.datadoghq.com/env":"prod","tags.datadoghq.com/service":"shop","tags.datadoghq.com/version":"1.2"},
	  "annotations":{"acme.example/owner":"shop","cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes":"datadog",
	    "internal.agent.datadoghq.com/sidecar-injection-status":"skipped","internal.agent.datadoghq.com/sidecar-injection-error":"Agent sidecar Secret datadog-secret was not found"}},
	  "spec":{
	    "initContainers":[{"name":"setup","image":"ghcr.io/acme/shop-setup:1.0","env":[` + ddTagEnv + `
	      {"name":"DD_INTERNAL_POD_UID","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.uid"}}},{"name":"DD_EXTERNAL_ENV","value":"it-true,cn-setup,pu-$(DD_INTERNAL_POD_UID)"},
	      {"name":"DD_ENTITY_ID","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.uid"}}},` + ddSidecarSockets + `{"name":"SETUP","value":"1"}]}],
	    "containers":[{"name":"app","image":"ghcr.io/acme/shop-api:1.0","env":[` + ddTagEnv + `
	      {"name":"DD_INTERNAL_POD_UID","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.uid"}}},{"name":"DD_EXTERNAL_ENV","value":"it-false,cn-app,pu-$(DD_INTERNAL_POD_UID)"},
	      {"name":"DD_ENTITY_ID","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.uid"}}},` + ddSidecarSockets + `{"name":"SHOP_MODE","value":"live"}],
	      "volumeMounts":[{"mountPath":"/data","name":"data"}]}],
	    "volumes":[{"name":"data","emptyDir":{}}]}}`
}

// check that a Pod the webhook skipped for the fargate provider loses config injection's socket env vars and the rest, and the autoscaler annotation naming its removed volume
func TestDatadogSidecarSkippedFargate(t *testing.T) {
	o := parse(t, ddSidecarSkippedPod(`"agent.datadoghq.com/sidecar":"fargate",`, ddSidecarApplied("", "", "")))
	got := run(t, o)
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got["spec"]); s != ddSidecarSent {
		t.Errorf("got  %s\nwant %s", s, ddSidecarSent)
	}
	if s := jsonOf(o.GetAnnotations()); s != `{"acme.example/owner":"shop"}` {
		t.Errorf("annotations %s", s)
	}
	if len(o.Findings) != 1 || !strings.Contains(o.Findings[0].Message, "16 env vars and no mounts in the Pod's containers; the agent sidecar's record of a skip") {
		t.Errorf("findings %v", o.Findings)
	}
	// with no fargate label, as with a selector of its own, theres no telling the provider was fargate, so the socket env vars and what holds them stay
	o = parse(t, ddSidecarSkippedPod("", ddSidecarApplied("", "", "")))
	got = run(t, o)
	if app := jsonOf(items(got, "spec", "containers")[0]); !strings.Contains(app, `"DD_TRACE_AGENT_URL"`) || !strings.Contains(app, `"DD_ENTITY_ID"`) {
		t.Errorf("app %s", app)
	}
	// with no managedFields theres no telling what someone sent, so only the record goes
	o = parse(t, ddSidecarSkippedPod(`"agent.datadoghq.com/sidecar":"fargate",`, ""))
	got = run(t, o)
	if app := jsonOf(items(got, "spec", "containers")[0]); !strings.Contains(app, `"DD_TRACE_AGENT_URL"`) {
		t.Errorf("app %s", app)
	}
	if _, ok := o.GetAnnotations()[ddSafeToEvictAnnotation]; !ok {
		t.Errorf("annotations %v", o.GetAnnotations())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
