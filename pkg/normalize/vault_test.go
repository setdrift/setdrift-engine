// tests removing what Vault's agent injection added to bare Pods, and that what someone sent stays

package normalize

import (
	"fmt"
	"strings"
	"testing"
)

// vaultPod gives back a Pod as Vault's agent injector leaves it, with the given status value, extra annotations and managedFields json, empty for none
func vaultPod(status, extra, managed string) string {
	return `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop"` + managed + `,
	  "labels":{"app":"orders"},
	  "annotations":{"acme.example/owner":"shop","vault.hashicorp.com/agent-inject":"true","vault.hashicorp.com/role":"shop",
	    "vault.hashicorp.com/agent-inject-secret-config":"secret/data/shop/config","vault.hashicorp.com/agent-inject-status":"` + status + `"` + extra + `}},
	  "spec":{"serviceAccountName":"shop","shareProcessNamespace":true,
	    "initContainers":[
	      {"name":"vault-agent-init","image":"hashicorp/vault:2.2.2","volumeMounts":[{"name":"home-init","mountPath":"/home/vault"},{"name":"vault-secrets","mountPath":"/vault/secrets"},{"name":"vault-secrets-custom-0","mountPath":"/etc/shop"}]},
	      {"name":"migrate","image":"ghcr.io/acme/shop-api:1.0","volumeMounts":[{"name":"vault-secrets","mountPath":"/vault/secrets"},{"name":"vault-secrets-custom-0","mountPath":"/etc/shop"}]}],
	    "containers":[
	      {"name":"app","image":"ghcr.io/acme/shop-api:1.0","volumeMounts":[{"name":"data","mountPath":"/data"},{"name":"vault-secrets","mountPath":"/vault/secrets"},{"name":"vault-secrets-custom-0","mountPath":"/etc/shop"}]},
	      {"name":"vault-agent","image":"hashicorp/vault:2.2.2","volumeMounts":[{"name":"home-sidecar","mountPath":"/home/vault"},{"name":"vault-secrets","mountPath":"/vault/secrets"},{"name":"vault-agent-cache","mountPath":"/vault/agent-cache"}]}],
	    "volumes":[{"name":"data","emptyDir":{}},{"name":"home-init","emptyDir":{"medium":"Memory"}},{"name":"home-sidecar","emptyDir":{"medium":"Memory"}},
	      {"name":"vault-secrets","emptyDir":{"medium":"Memory"}},{"name":"vault-secrets-custom-0","emptyDir":{"medium":"Memory"}},{"name":"vault-agent-cache","emptyDir":{"medium":"Memory"}}]}}`
}

// vaultShare is the annotation that asks the injector for shareProcessNamespace, as the extra annotations vaultPod takes
const vaultShare = `,"vault.hashicorp.com/agent-share-process-namespace":"true"`

// vaultApplied is managedFields json for a server-side apply of what the user sent, with agent set, of the container the agent names as well,
// and with extras set, of a secrets mount in migrate, the cache volume and shareProcessNamespace
func vaultApplied(agent string, extras bool) string {
	sidecar, init, mount, cache, share := "", "", "", "", ""
	// checking if the user sent an agent container
	switch agent {
	case vaultSidecar:
		sidecar = `,"k:{\"name\":\"vault-agent\"}":{".":{},"f:name":{},"f:image":{}}`
	case vaultInitContainer:
		init = `,"k:{\"name\":\"vault-agent-init\"}":{".":{},"f:name":{},"f:image":{}}`
	}
	// checking if the user sent the extras too
	if extras {
		mount = `,"f:volumeMounts":{"k:{\"mountPath\":\"/vault/secrets\"}":{".":{},"f:name":{},"f:mountPath":{}}}`
		cache = `,"k:{\"name\":\"vault-agent-cache\"}":{".":{},"f:name":{},"f:emptyDir":{}}`
		share = `,"f:shareProcessNamespace":{}`
	}
	return `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	  "f:metadata":{"f:annotations":{"f:acme.example/owner":{},"f:vault.hashicorp.com/agent-inject":{},"f:vault.hashicorp.com/role":{},"f:vault.hashicorp.com/agent-inject-secret-config":{}},"f:labels":{"f:app":{}}},
	  "f:spec":{"f:serviceAccountName":{}` + share + `,"f:initContainers":{"k:{\"name\":\"migrate\"}":{".":{},"f:name":{},"f:image":{}` + mount + `}` + init + `},
	    "f:containers":{"k:{\"name\":\"app\"}":{".":{},"f:name":{},"f:image":{},"f:volumeMounts":{"k:{\"mountPath\":\"/data\"}":{".":{},"f:name":{},"f:mountPath":{}}}}` + sidecar + `},
	    "f:volumes":{"k:{\"name\":\"data\"}":{".":{},"f:name":{},"f:emptyDir":{}}` + cache + `}}}}]`
}

// check that what the injector added to a bare Pod is removed, with managedFields showing the user's apply, and the user's vault.hashicorp.com annotations stay
func TestVaultAgentRemoved(t *testing.T) {
	o := parse(t, vaultPod("injected", vaultShare, vaultApplied("", false)))
	got := run(t, o)
	want := `{"apiVersion":"v1","kind":"Pod","metadata":{"annotations":{"acme.example/owner":"shop","vault.hashicorp.com/agent-inject":"true",` +
		`"vault.hashicorp.com/agent-inject-secret-config":"secret/data/shop/config","vault.hashicorp.com/agent-share-process-namespace":"true","vault.hashicorp.com/role":"shop"},` +
		`"labels":{"app":"orders"},"name":"orders","namespace":"shop"},` +
		`"spec":{"containers":[{"image":"ghcr.io/acme/shop-api:1.0","name":"app","volumeMounts":[{"mountPath":"/data","name":"data"}]}],` +
		`"initContainers":[{"image":"ghcr.io/acme/shop-api:1.0","name":"migrate"}],"serviceAccountName":"shop","volumes":[{"emptyDir":{},"name":"data"}]}}`
	// checking if only what the Pod was sent with is left
	if s := jsonOf(got); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	// checking if a finding says what was left out
	if len(o.Findings) != 1 || o.Findings[0].Code != VaultAgentRemoved || !strings.Contains(o.Findings[0].Message, "4 secrets mounts") {
		t.Errorf("findings %v", o.Findings)
	}
}

// check that a Pod from files without managedFields loses what the injector added too, the status annotation is the record
func TestVaultAgentRemovedFromFiles(t *testing.T) {
	o := parse(t, vaultPod("injected", vaultShare, ""))
	got := run(t, o)
	// checking if only the user's containers, volume and mount are left, and the status annotation went
	if len(items(got, "spec", "containers")) != 1 || len(items(got, "spec", "initContainers")) != 1 || len(items(got, "spec", "volumes")) != 1 {
		t.Errorf("spec %s", jsonOf(got["spec"]))
	}
	if _, ok := o.GetAnnotations()[VaultStatusAnnotation]; ok {
		t.Errorf("annotations %v", o.GetAnnotations())
	}
}

// check that nothing is removed without the injector's own status annotation
func TestVaultAgentNoEvidence(t *testing.T) {
	cases := map[string]string{
		// someone applied the Pod with the status annotation already set, like one copied from another cluster, so its theirs and the injector skipped it
		"status owned": vaultPod("injected", "", `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:annotations":{"f:vault.hashicorp.com/agent-inject-status":{}}}}}]`),
		// a status the injector never writes, a user sets it to have the Pod injected again
		"another status": vaultPod("update", "", ""),
		// an unreadable entry might own anything
		"unreadable entry": vaultPod("injected", "", `,"managedFields":[{"manager":"x","operation":"Update","fieldsType":"FieldsV1","fieldsV1":{"not a path":{}}}]`),
	}
	for name, doc := range cases {
		o := parse(t, doc)
		got := run(t, o)
		// checking if the containers and volumes stayed
		if len(items(got, "spec", "containers")) != 2 || len(items(got, "spec", "initContainers")) != 2 || len(items(got, "spec", "volumes")) != 6 {
			t.Errorf("%s: spec %s", name, jsonOf(got["spec"]))
		}
		// checking if no finding was added
		if len(o.Findings) != 0 {
			t.Errorf("%s: findings %v", name, o.Findings)
		}
	}

	// a container named vault-agent in a Pod Vault never injected
	plain := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"legacy","namespace":"shop"},
	  "spec":{"containers":[{"name":"vault-agent","image":"ghcr.io/acme/shop-agent:1.0"}],"volumes":[{"name":"vault-secrets","emptyDir":{}}]}}`)
	run(t, plain)
	// checking if it stayed
	if c := items(plain.Object, "spec", "containers"); len(c) != 1 || len(items(plain.Object, "spec", "volumes")) != 1 {
		t.Errorf("spec %s", jsonOf(plain.Object["spec"]))
	}
}

// check that what a field manager owns stays when the agent goes: a mount, a volume and shareProcessNamespace the user sent
func TestVaultAgentOwnedKept(t *testing.T) {
	// the user sent a secrets mount in migrate, the cache volume and shareProcessNamespace, the injector added the rest
	o := parse(t, vaultPod("injected", vaultShare, vaultApplied("", true)))
	got := run(t, o)
	spec, _ := got["spec"].(map[string]any)
	// checking if both agent containers went
	if len(items(spec, "containers")) != 1 || len(items(spec, "initContainers")) != 1 {
		t.Errorf("containers %s", jsonOf(spec))
	}
	// checking if migrate kept the mount the user sent and lost the other
	if m := items(items(spec, "initContainers")[0], "volumeMounts"); len(m) != 1 || m[0]["mountPath"] != "/vault/secrets" {
		t.Errorf("migrate mounts %v", m)
	}
	// checking if the volumes the user sent stayed, the injector adds its own back
	if vols := volumeNames(spec); vols != "data,vault-agent-cache" {
		t.Errorf("volumes %v", vols)
	}
	// checking if shareProcessNamespace the user sent stayed
	if spec["shareProcessNamespace"] != true {
		t.Errorf("shareProcessNamespace %v", spec["shareProcessNamespace"])
	}
	// checking if the status annotation went, so the injector runs again
	if _, ok := o.GetAnnotations()[VaultStatusAnnotation]; ok {
		t.Errorf("annotations %v", o.GetAnnotations())
	}
}

// check that when the user sent an agent container the whole injected set stays as on the live Pod,
// the status annotation stays with it, so the injector skips the Pod and would add nothing back
func TestVaultAgentSentKeepsSet(t *testing.T) {
	for _, agent := range []string{vaultSidecar, vaultInitContainer} {
		for _, extras := range []bool{false, true} {
			name := fmt.Sprintf("%s extras %v", agent, extras)
			doc := vaultPod("injected", vaultShare, vaultApplied(agent, extras))
			want := jsonOf(parse(t, doc).Object["spec"])
			o := parse(t, doc)
			got := run(t, o)
			// checking if the spec is as on the live Pod, both agent containers, their volumes and every secrets mount
			if s := jsonOf(got["spec"]); s != want {
				t.Errorf("%s: got  %s\nwant %s", name, s, want)
			}
			// checking if the status annotation stayed
			if o.GetAnnotations()[VaultStatusAnnotation] != "injected" {
				t.Errorf("%s: annotations %v", name, o.GetAnnotations())
			}
			// checking if no finding says anything was left out
			for _, f := range o.Findings {
				if f.Code == VaultAgentRemoved {
					t.Errorf("%s: findings %v", name, o.Findings)
				}
			}
		}
	}
}

// check that with the agent gone the injector's volumes go even when a container someone sent mounts one, the injector runs again and appends them without looking for one of the same name
func TestVaultAgentVolumeAddedBack(t *testing.T) {
	// the user sent migrate's secrets mount but neither agent container
	managed := `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{
	  "f:spec":{"f:initContainers":{"k:{\"name\":\"migrate\"}":{".":{},"f:name":{},"f:image":{},"f:volumeMounts":{"k:{\"mountPath\":\"/vault/secrets\"}":{".":{},"f:name":{},"f:mountPath":{}}}}},
	    "f:volumes":{"k:{\"name\":\"data\"}":{".":{},"f:name":{},"f:emptyDir":{}}}}}}]`
	o := parse(t, vaultPod("injected", "", managed))
	got := run(t, o)
	spec, _ := got["spec"].(map[string]any)
	// checking if only the volume the user sent stayed
	if vols := volumeNames(spec); vols != "data" {
		t.Errorf("volumes %v", vols)
	}
	// checking if the mount the user sent stayed, the injector adds its volume back
	if m := items(items(spec, "initContainers")[0], "volumeMounts"); len(m) != 1 || m[0]["name"] != "vault-secrets" {
		t.Errorf("migrate mounts %v", m)
	}
	// checking if the status annotation went, so the injector runs again
	if _, ok := o.GetAnnotations()[VaultStatusAnnotation]; ok {
		t.Errorf("annotations %v", o.GetAnnotations())
	}
}

// check that shareProcessNamespace goes only when the Pod asked the injector for it and the init container went
func TestVaultAgentShareProcessNamespace(t *testing.T) {
	// without the annotation the injector never sets it, so someone else did
	o := parse(t, vaultPod("injected", "", ""))
	got := run(t, o)
	// checking if it stayed
	if v, _ := got["spec"].(map[string]any)["shareProcessNamespace"]; v != true {
		t.Errorf("shareProcessNamespace %v", v)
	}
	// a Pod with only the init container, pre-populate-only, and the annotation
	only := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"orders","namespace":"shop",
	  "annotations":{"vault.hashicorp.com/agent-inject-status":"injected","vault.hashicorp.com/agent-pre-populate-only":"true"`+vaultShare+`}},
	  "spec":{"shareProcessNamespace":true,"initContainers":[{"name":"vault-agent-init","image":"hashicorp/vault:2.2.2"}],
	    "containers":[{"name":"app","image":"ghcr.io/acme/shop-api:1.0","volumeMounts":[{"name":"vault-secrets","mountPath":"/vault/secrets"}]}],
	    "volumes":[{"name":"home-init","emptyDir":{"medium":"Memory"}},{"name":"vault-secrets","emptyDir":{"medium":"Memory"}}]}}`)
	got = run(t, only)
	want := `{"containers":[{"image":"ghcr.io/acme/shop-api:1.0","name":"app"}]}`
	// checking if only the app is left
	if s := jsonOf(got["spec"]); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	// checking if the finding counts the one mount
	if len(only.Findings) != 1 || !strings.Contains(only.Findings[0].Message, "containers vault-agent-init; volumes home-init, vault-secrets; 1 secrets mount)") {
		t.Errorf("findings %v", only.Findings)
	}
}

// volumeNames gives back the names of the pod spec's volumes, joined with commas
func volumeNames(spec map[string]any) string {
	var names []string
	for _, v := range items(spec, "volumes") {
		names = append(names, v["name"].(string))
	}
	return strings.Join(names, ",")
}

// danglingMounts gives back the mounts in the pod spec that name a volume it doesnt have, as container/volume, the API server refuses such a Pod
func danglingMounts(spec map[string]any) []string {
	vols := map[string]bool{}
	for _, v := range items(spec, "volumes") {
		vols[v["name"].(string)] = true
	}
	var out []string
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			for _, m := range items(c, "volumeMounts") {
				// checking if the Pod has the volume
				if name, _ := m["name"].(string); !vols[name] {
					out = append(out, fmt.Sprint(c["name"], "/", name))
				}
			}
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
