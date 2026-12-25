// tests removing what Linkerd's proxy injection added to bare Pods, and that what someone sent stays

package normalize

import (
	"strings"
	"testing"
)

// linkerdPod gives back a Pod as Linkerd's proxy injector leaves it, with the given created-by value and managedFields json, empty for none
func linkerdPod(createdBy, managed string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop"` + managed + `,
	  "labels":{"app":"api","linkerd.io/control-plane-ns":"linkerd","linkerd.io/workload-ns":"shop","linkerd.io/proxy-deployment":"api"},
	  "annotations":{"linkerd.io/inject":"enabled","linkerd.io/created-by":"` + createdBy + `","linkerd.io/proxy-version":"edge-26.12.1",
	    "linkerd.io/trust-root-sha256":"0f2a","linkerd.io/identity-mode":"default"}},
	  "spec":{
	    "initContainers":[{"name":"linkerd-init","image":"cr.l5d.io/linkerd/proxy-init:v2.4.3"}],
	    "containers":[
	      {"name":"linkerd-proxy","image":"cr.l5d.io/linkerd/proxy:edge-26.12.1"},
	      {"name":"api","image":"ghcr.io/acme/shop-api:1.0"}],
	    "volumes":[{"name":"data","emptyDir":{}},{"name":"linkerd-proxy-init-xtables-lock","emptyDir":{}},
	      {"name":"linkerd-identity-end-entity","emptyDir":{"medium":"Memory"}},{"name":"linkerd-identity-token","projected":{}}]}}`
}

// check that what Linkerd's injector added to a bare Pod is removed, from files without managedFields, and the user's inject annotation stays
func TestLinkerdProxyRemoved(t *testing.T) {
	o := parse(t, linkerdPod("linkerd/proxy-injector edge-26.12.1", ""))
	got := run(t, o)
	want := `{"apiVersion":"v1","kind":"Pod","metadata":{"annotations":{"linkerd.io/inject":"enabled"},"labels":{"app":"api"},"name":"api","namespace":"shop"},` +
		`"spec":{"containers":[{"image":"ghcr.io/acme/shop-api:1.0","name":"api"}],"volumes":[{"emptyDir":{},"name":"data"}]}}`
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	// checking if a finding says what was left out
	if len(o.Findings) != 1 || o.Findings[0].Code != LinkerdProxyRemoved {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that the proxy as a native sidecar, among the init containers, is removed too
func TestLinkerdNativeSidecarRemoved(t *testing.T) {
	o := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
	  "annotations":{"linkerd.io/created-by":"linkerd/proxy-injector edge-26.12.1"}},
	  "spec":{"initContainers":[{"name":"linkerd-network-validator","image":"cr.l5d.io/linkerd/proxy:edge-26.12.1"},
	    {"name":"linkerd-proxy","image":"cr.l5d.io/linkerd/proxy:edge-26.12.1","restartPolicy":"Always"}],
	  "containers":[{"name":"api","image":"ghcr.io/acme/shop-api:1.0"}]}}`)
	got := run(t, o)
	// checking if both init containers went and the app stayed
	if len(items(got, "spec", "initContainers")) != 0 || len(items(got, "spec", "containers")) != 1 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
}

// check that what a field manager owns stays, that the injector's labels and annotations stay with a proxy someone sent, and that without the injector's own created-by annotation nothing is removed
func TestLinkerdProxyOwnedKept(t *testing.T) {
	// the user sent linkerd-proxy and the owner label, the injector added the rest
	owned := parse(t, linkerdPod("linkerd/proxy-injector edge-26.12.1", `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	  "f:metadata":{"f:annotations":{"f:linkerd.io/inject":{}},"f:labels":{"f:app":{},"f:linkerd.io/proxy-deployment":{}}},
	  "f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{}},"k:{\"name\":\"linkerd-proxy\"}":{".":{},"f:name":{},"f:image":{}}}}}}]`))
	got := run(t, owned)
	// checking if the container the user sent stayed, while the injector's init container and volumes went
	if len(items(got, "spec", "containers")) != 2 || len(items(got, "spec", "initContainers")) != 0 || len(items(got, "spec", "volumes")) != 1 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
	// checking if the injector's labels and annotations stayed with the proxy, the injector skips a Pod with one so it wouldnt add them back
	if l := owned.GetLabels(); len(l) != 4 || l["linkerd.io/control-plane-ns"] != "linkerd" || l["linkerd.io/proxy-deployment"] != "api" {
		t.Errorf("labels %v", l)
	}
	if a := owned.GetAnnotations(); len(a) != 5 || a[LinkerdCreatedByAnnotation] == "" || a["linkerd.io/proxy-version"] != "edge-26.12.1" {
		t.Errorf("annotations %v", a)
	}
	// checking if the finding doesnt say the labels and annotations were left out
	if len(owned.Findings) != 1 || strings.Contains(owned.Findings[0].Message, "labels") {
		t.Errorf("findings %v", owned.Findings)
	}

	cases := map[string]*struct{ createdBy, managed string }{
		// someone applied the Pod with the created-by annotation already set, so its theirs
		"created-by owned": {"linkerd/proxy-injector edge-26.12.1", `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:annotations":{"f:linkerd.io/created-by":{}}}}}]`},
		// linkerd inject from the CLI writes the proxy into the manifest the user then applies
		"injected by the CLI": {"linkerd/cli edge-26.12.1", ""},
		// an unreadable entry might own anything
		"unreadable entry": {"linkerd/proxy-injector edge-26.12.1", `,"managedFields":[{"manager":"x","operation":"Update","fieldsType":"FieldsV1","fieldsV1":{"not a path":{}}}]`},
	}
	for name, c := range cases {
		o := parse(t, linkerdPod(c.createdBy, c.managed))
		run(t, o)
		// checking if the containers stayed
		if n := len(items(o.Object, "spec", "containers")); n != 2 {
			t.Errorf("%s: %d containers left", name, n)
		}
	}

	// a container named linkerd-proxy in a Pod Linkerd never injected
	plain := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"proxy","namespace":"shop"},
	  "spec":{"containers":[{"name":"linkerd-proxy","image":"ghcr.io/acme/shop-proxy:1.0"}]}}`)
	run(t, plain)
	// checking if it stayed
	if c := items(plain.Object, "spec", "containers"); len(c) != 1 || c[0]["name"] != "linkerd-proxy" {
		t.Errorf("containers %v", c)
	}
}

// check that a volume stays while a proxy someone sent mounts it, the injector skips a Pod with a proxy, and goes once the proxy is gone, the injector appends it again
func TestLinkerdMountedVolume(t *testing.T) {
	// mountPod gives back a Pod the injector injected, the user sent the api container's mount and, with proxySent set, the proxy too
	mountPod := func(proxySent bool) string {
		proxy := ""
		// checking if the user sent the proxy
		if proxySent {
			proxy = `,"k:{\"name\":\"linkerd-proxy\"}":{".":{},"f:name":{},"f:image":{}}`
		}
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
		  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
		    "f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{},"f:volumeMounts":{"k:{\"mountPath\":\"/var/run/linkerd/identity/end-entity\"}":{".":{},"f:name":{},"f:mountPath":{}}}}` + proxy + `}}}}],
		  "annotations":{"linkerd.io/created-by":"linkerd/proxy-injector edge-26.12.1"}},
		  "spec":{"initContainers":[{"name":"linkerd-init","image":"cr.l5d.io/linkerd/proxy-init:v2.4.3","volumeMounts":[{"name":"linkerd-proxy-init-xtables-lock","mountPath":"/run"}]}],
		    "containers":[
		      {"name":"linkerd-proxy","image":"cr.l5d.io/linkerd/proxy:edge-26.12.1","volumeMounts":[{"name":"linkerd-identity-end-entity","mountPath":"/var/run/linkerd/identity/end-entity"},{"name":"linkerd-identity-token","mountPath":"/var/run/secrets/tokens"}]},
		      {"name":"api","image":"ghcr.io/acme/shop-api:1.0","volumeMounts":[{"name":"linkerd-identity-end-entity","mountPath":"/var/run/linkerd/identity/end-entity"}]}],
		    "volumes":[{"name":"linkerd-proxy-init-xtables-lock","emptyDir":{}},{"name":"linkerd-identity-end-entity","emptyDir":{"medium":"Memory"}},{"name":"linkerd-identity-token","projected":{}}]}}`
	}

	kept := parse(t, mountPod(true))
	got := run(t, kept)
	spec, _ := got["spec"].(map[string]any)
	// checking if the volumes the proxy and api mount stayed, and the init container's went with it, invoking volumeNames which is defined in vault_test.go
	if vols := volumeNames(spec); vols != "linkerd-identity-end-entity,linkerd-identity-token" {
		t.Errorf("proxy sent: volumes %v", vols)
	}
	// checking if every mount left names a volume the Pod has, invoking danglingMounts which is defined in vault_test.go
	if d := danglingMounts(spec); len(d) != 0 {
		t.Errorf("proxy sent: mounts without a volume %v", d)
	}

	gone := parse(t, mountPod(false))
	got = run(t, gone)
	spec, _ = got["spec"].(map[string]any)
	// checking if all the injector's volumes went, it adds them back with the proxy, and the api's mount stayed as sent
	if vols := volumeNames(spec); vols != "" || len(items(spec, "containers")) != 1 || len(items(items(spec, "containers")[0], "volumeMounts")) != 1 {
		t.Errorf("proxy gone: spec %s", jsonOf(spec))
	}
}

// check that the debug container and the podinfo volume tracing adds go with the proxy, leaving no mount without its volume
func TestLinkerdDebugAndPodinfoRemoved(t *testing.T) {
	o := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
	  "annotations":{"linkerd.io/created-by":"linkerd/proxy-injector edge-26.12.5","config.linkerd.io/enable-debug-sidecar":"true"}},
	  "spec":{"initContainers":[{"name":"linkerd-init","image":"cr.l5d.io/linkerd/proxy-init:v2.4.3"}],
	    "containers":[
	      {"name":"api","image":"ghcr.io/acme/shop-api:1.0"},
	      {"name":"linkerd-debug","image":"cr.l5d.io/linkerd/debug:edge-26.12.5"},
	      {"name":"linkerd-proxy","image":"cr.l5d.io/linkerd/proxy:edge-26.12.5","volumeMounts":[{"name":"linkerd-identity-end-entity","mountPath":"/var/run/linkerd/identity/end-entity"},{"name":"linkerd-podinfo","mountPath":"/var/run/linkerd/podinfo"}]}],
	    "volumes":[{"name":"linkerd-identity-end-entity","emptyDir":{"medium":"Memory"}},
	      {"name":"linkerd-podinfo","downwardAPI":{"items":[{"path":"labels","fieldRef":{"fieldPath":"metadata.labels"}}]}}]}}`)
	got := run(t, o)
	spec, _ := got["spec"].(map[string]any)
	// checking if only the app is left, with none of the injector's volumes, invoking volumeNames which is defined in vault_test.go
	if c := items(spec, "containers"); len(c) != 1 || c[0]["name"] != "api" || volumeNames(spec) != "" {
		t.Errorf("spec %s", jsonOf(spec))
	}
	// checking if the finding names the debug container
	if len(o.Findings) != 1 || !strings.Contains(o.Findings[0].Message, "linkerd-debug") {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that the config annotations the injector copied from the namespace or added go, while one someone sent stays,
// that they stay while a proxy someone sent keeps the injector from adding them back, and that without managedFields theres no proof
func TestLinkerdConfigAnnotations(t *testing.T) {
	// configPod gives back a Pod the injector injected, the user sent the api container and the cpu limit and, with proxySent set, the proxy too
	configPod := func(proxySent bool) string {
		proxy := ""
		// checking if the user sent the proxy
		if proxySent {
			proxy = `,"k:{\"name\":\"linkerd-proxy\"}":{".":{},"f:name":{},"f:image":{}}`
		}
		return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api","namespace":"shop",
		  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
		    "f:metadata":{"f:annotations":{"f:config.linkerd.io/proxy-cpu-limit":{}}},
		    "f:spec":{"f:containers":{"k:{\"name\":\"api\"}":{".":{},"f:name":{}}` + proxy + `}}}}],
		  "annotations":{"linkerd.io/created-by":"linkerd/proxy-injector edge-26.12.5","linkerd.io/inject":"enabled",
		    "config.linkerd.io/opaque-ports":"5432","config.alpha.linkerd.io/proxy-wait-before-exit-seconds":"5","config.linkerd.io/proxy-cpu-limit":"1"}},
		  "spec":{"containers":[{"name":"linkerd-proxy","image":"cr.l5d.io/linkerd/proxy:edge-26.12.5"},
		    {"name":"api","image":"ghcr.io/acme/shop-api:1.0","ports":[{"containerPort":5432}]}]}}`
	}

	gone := parse(t, configPod(false))
	run(t, gone)
	// checking if only the annotation the user sent is left
	if a := gone.GetAnnotations(); len(a) != 1 || a["config.linkerd.io/proxy-cpu-limit"] != "1" {
		t.Errorf("proxy gone: annotations %v", a)
	}

	kept := parse(t, configPod(true))
	run(t, kept)
	// checking if the copied annotations stayed, the injector skips a Pod with a proxy so it wouldnt add them back
	if a := kept.GetAnnotations(); len(a) != 5 || a["config.linkerd.io/opaque-ports"] != "5432" || a["linkerd.io/inject"] != "enabled" || a[LinkerdCreatedByAnnotation] == "" {
		t.Errorf("proxy sent: annotations %v", a)
	}

	// from files without managedFields, someone might have set them on the Pod
	files := parse(t, linkerdPod("linkerd/proxy-injector edge-26.12.5", ""))
	run(t, files)
	// checking if the inject annotation stayed
	if a := files.GetAnnotations(); a["linkerd.io/inject"] != "enabled" {
		t.Errorf("files: annotations %v", a)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
