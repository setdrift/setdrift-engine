// tests removing what Dapr's sidecar injection added to bare Pods, and that what someone sent stays

package normalize

import (
	"strings"
	"testing"
)

// daprd gives back the sidecar as Dapr's injector writes it, with the given args after its ports and the given mounts
func daprd(args, mounts string) string {
	return `{"name":"daprd","image":"ghcr.io/dapr/daprd:1.19.3","command":["/daprd"],
	  "args":["--dapr-http-port","3500","--dapr-grpc-port","50001","--app-id","orders"` + args + `],
	  "ports":[{"name":"dapr-http","containerPort":3500},{"name":"dapr-grpc","containerPort":50001},{"name":"dapr-internal","containerPort":50002},{"name":"dapr-metrics","containerPort":9090}],
	  "env":[{"name":"NAMESPACE","value":"shop"},{"name":"POD_NAME","valueFrom":{"fieldRef":{"fieldPath":"metadata.name"}}}],
	  "volumeMounts":[{"name":"dapr-identity-token","mountPath":"/var/run/secrets/dapr.io/sentrytoken","readOnly":true}` + mounts + `]}`
}

// daprPod gives back a Pod as Dapr's injector leaves it with the app's socket and a pluggable component, with the given managedFields json, empty for none
func daprPod(managed string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop"` + managed + `,
	  "labels":{"app":"orders","dapr.io/sidecar-injected":"true","dapr.io/app-id":"orders","dapr.io/metrics-enabled":"true"},
	  "annotations":{"acme.example/owner":"shop","dapr.io/enabled":"true","dapr.io/app-id":"orders","dapr.io/app-protocol":"grpc",
	    "dapr.io/unix-domain-socket-path":"/tmp/dapr-sockets","dapr.io/pluggable-components":"store"}},
	  "spec":{
	    "containers":[
	      {"name":"app","image":"ghcr.io/acme/shop-api:1.0","env":[{"name":"SHOP_MODE","value":"live"},{"name":"DAPR_HTTP_PORT","value":"3500"},{"name":"DAPR_GRPC_PORT","value":"50001"},{"name":"APP_PROTOCOL","value":"grpc"}],
	        "volumeMounts":[{"name":"data","mountPath":"/data"},{"name":"dapr-unix-domain-socket","mountPath":"/tmp/dapr-sockets"}]},
	      {"name":"store","image":"ghcr.io/acme/shop-store:1.0","env":[{"name":"DAPR_COMPONENT_SOCKETS_FOLDER","value":"/tmp/dapr-components-sockets"}],
	        "volumeMounts":[{"name":"dapr-components-unix-domain-socket","mountPath":"/tmp/dapr-components-sockets"}]},
	      ` + daprd(`,"--app-protocol","grpc"`, `,{"name":"dapr-unix-domain-socket","mountPath":"/var/run/dapr-sockets"},{"name":"dapr-components-unix-domain-socket","mountPath":"/tmp/dapr-components-sockets"}`) + `],
	    "volumes":[{"name":"data","emptyDir":{}},{"name":"dapr-unix-domain-socket","emptyDir":{"medium":"Memory"}},{"name":"dapr-components-unix-domain-socket","emptyDir":{}},
	      {"name":"dapr-identity-token","projected":{"defaultMode":420,"sources":[{"serviceAccountToken":{"audience":"spiffe://cluster.local/ns/dapr-system/dapr-sentry","expirationSeconds":7200,"path":"token"}}]}}]}}`
}

// daprApplied is managedFields json for a server-side apply of what the user sent, plus extra fields json among the labels, the containers, and app's env vars and mounts, empty for none
func daprApplied(labels, spec, env, mounts string) string {
	return `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	  "f:metadata":{"f:annotations":{"f:acme.example/owner":{},"f:dapr.io/enabled":{},"f:dapr.io/app-id":{},"f:dapr.io/app-protocol":{},"f:dapr.io/unix-domain-socket-path":{},"f:dapr.io/pluggable-components":{}},
	    "f:labels":{"f:app":{}` + labels + `}},
	  "f:spec":{"f:containers":{
	    "k:{\"name\":\"app\"}":{".":{},"f:name":{},"f:image":{},"f:env":{"k:{\"name\":\"SHOP_MODE\"}":{".":{},"f:name":{},"f:value":{}}` + env + `},"f:volumeMounts":{"k:{\"mountPath\":\"/data\"}":{".":{},"f:name":{},"f:mountPath":{}}` + mounts + `}},
	    "k:{\"name\":\"store\"}":{".":{},"f:name":{},"f:image":{}}` + spec + `},
	    "f:volumes":{"k:{\"name\":\"data\"}":{".":{},"f:name":{},"f:emptyDir":{}}}}}}]`
}

// check that what the injector added to a bare Pod is removed, with managedFields showing the user's apply, and the user's dapr.io annotations stay
func TestDaprSidecarRemoved(t *testing.T) {
	o := parse(t, daprPod(daprApplied("", "", "", "")))
	got := run(t, o)
	want := `{"apiVersion":"v1","kind":"Pod","metadata":{"annotations":{"acme.example/owner":"shop","dapr.io/app-id":"orders","dapr.io/app-protocol":"grpc","dapr.io/enabled":"true",` +
		`"dapr.io/pluggable-components":"store","dapr.io/unix-domain-socket-path":"/tmp/dapr-sockets"},"labels":{"app":"orders"},"name":"orders","namespace":"shop"},` +
		`"spec":{"containers":[{"env":[{"name":"SHOP_MODE","value":"live"}],"image":"ghcr.io/acme/shop-api:1.0","name":"app","volumeMounts":[{"mountPath":"/data","name":"data"}]},` +
		`{"image":"ghcr.io/acme/shop-store:1.0","name":"store"}],"volumes":[{"emptyDir":{},"name":"data"}]}}`
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	// checking if a finding says what was left out
	msg := "container daprd; volumes dapr-identity-token, dapr-unix-domain-socket, dapr-components-unix-domain-socket; 4 env vars and 2 mounts in the app's containers"
	if len(o.Findings) != 1 || o.Findings[0].Code != DaprSidecarRemoved || !strings.Contains(o.Findings[0].Message, msg) {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that a Pod from files without managedFields loses what the injector added too, the injected label is the record
func TestDaprSidecarRemovedFromFiles(t *testing.T) {
	o := parse(t, daprPod(""))
	got := run(t, o)
	// checking if only the user's containers, volume, env var and mount are left, and the labels went
	if len(items(got, "spec", "containers")) != 2 || len(items(got, "spec", "volumes")) != 1 || len(items(items(got, "spec", "containers")[0], "env")) != 1 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
	if l := o.GetLabels(); len(l) != 1 {
		t.Errorf("labels %v", l)
	}
}

// check that a native sidecar in the init containers goes, and the http protocol default
func TestDaprSidecarNative(t *testing.T) {
	o := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop",
	  "labels":{"dapr.io/sidecar-injected":"true","dapr.io/app-id":"orders","dapr.io/metrics-enabled":"true"},
	  "annotations":{"dapr.io/enabled":"true","dapr.io/enable-native-sidecar":"true"}},
	  "spec":{"initContainers":[`+daprd(`,"--app-protocol","http"`, "")+`],
	    "containers":[{"name":"app","image":"ghcr.io/acme/shop-api:1.0","env":[{"name":"DAPR_HTTP_PORT","value":"3500"},{"name":"DAPR_GRPC_PORT","value":"50001"},{"name":"APP_PROTOCOL","value":"http"}]}],
	    "volumes":[{"name":"dapr-identity-token","projected":{"sources":[{"serviceAccountToken":{"path":"token"}}]}}]}}`)
	got := run(t, o)
	want := `{"containers":[{"image":"ghcr.io/acme/shop-api:1.0","name":"app"}]}`
	// checking if only the app is left
	if s := jsonOf(got["spec"]); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}

// check that nothing is removed without the injector's own label and an unowned daprd
func TestDaprSidecarNoEvidence(t *testing.T) {
	cases := map[string]string{
		// someone applied the Pod with the label already set, like one copied from another cluster, so its theirs
		"label owned": daprPod(daprApplied(`,"f:dapr.io/sidecar-injected":{}`, "", "", "")),
		// someone sent daprd, the injector skips a Pod that has it
		"daprd owned": daprPod(daprApplied("", `,"k:{\"name\":\"daprd\"}":{".":{},"f:name":{},"f:image":{}}`, "", "")),
		// an unreadable entry might own anything
		"unreadable entry": daprPod(`,"managedFields":[{"manager":"x","operation":"Update","fieldsType":"FieldsV1","fieldsV1":{"not a path":{}}}]`),
		// a label value the injector never writes
		"another value": strings.Replace(daprPod(""), `"dapr.io/sidecar-injected":"true"`, `"dapr.io/sidecar-injected":"false"`, 1),
		// the injector may have added containers the Pod's Components name, which cant be told apart from the user's
		"injected components": strings.Replace(daprPod(""), `"dapr.io/enabled":"true"`, `"dapr.io/enabled":"true","dapr.io/inject-pluggable-components":"true"`, 1),
	}
	for name, doc := range cases {
		o := parse(t, doc)
		got := run(t, o)
		// checking if the containers and volumes stayed
		if len(items(got, "spec", "containers")) != 3 || len(items(got, "spec", "volumes")) != 4 {
			t.Errorf("%s: spec %s", name, jsonOf(got["spec"]))
		}
		// checking if no finding was added
		if len(o.Findings) != 0 {
			t.Errorf("%s: findings %v", name, o.Findings)
		}
	}

	// a container named daprd in a Pod Dapr never injected
	plain := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"legacy","namespace":"shop"},
	  "spec":{"containers":[{"name":"daprd","image":"ghcr.io/acme/shop-daprd:1.0"}],"volumes":[{"name":"dapr-identity-token","emptyDir":{}}]}}`)
	run(t, plain)
	// checking if it stayed
	if len(items(plain.Object, "spec", "containers")) != 1 || len(items(plain.Object, "spec", "volumes")) != 1 {
		t.Errorf("spec %s", jsonOf(plain.Object["spec"]))
	}
}

// check that what a field manager owns, or holds a value the injector doesnt write, stays
func TestDaprSidecarOwnedKept(t *testing.T) {
	// the user sent the app-id label, DAPR_GRPC_PORT and the socket mount in app
	o := parse(t, daprPod(daprApplied(`,"f:dapr.io/app-id":{}`, "",
		`,"k:{\"name\":\"DAPR_GRPC_PORT\"}":{".":{},"f:name":{},"f:value":{}}`, `,"k:{\"mountPath\":\"/tmp/dapr-sockets\"}":{".":{},"f:name":{},"f:mountPath":{}}`)))
	got := run(t, o)
	app := items(got, "spec", "containers")[0]
	var env []string
	for _, e := range items(app, "env") {
		env = append(env, e["name"].(string))
	}
	// checking if the env var the user sent stayed and the injector's went
	if strings.Join(env, ",") != "SHOP_MODE,DAPR_GRPC_PORT" {
		t.Errorf("env %v", env)
	}
	// checking if the socket volume stayed with the mount the user sent
	if len(items(app, "volumeMounts")) != 2 || len(items(got, "spec", "volumes")) != 2 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
	// checking if the app-id label the user sent stayed
	if l := o.GetLabels(); l["dapr.io/app-id"] != "orders" || len(l) != 2 {
		t.Errorf("labels %v", l)
	}

	// an env var the user sent from files with another value than the injector writes
	files := parse(t, strings.Replace(daprPod(""), `{"name":"DAPR_HTTP_PORT","value":"3500"}`, `{"name":"DAPR_HTTP_PORT","value":"3600"}`, 1))
	got = run(t, files)
	// checking if it stayed
	if e := items(items(got, "spec", "containers")[0], "env"); len(e) != 2 || e[1]["value"] != "3600" {
		t.Errorf("env %v", e)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
