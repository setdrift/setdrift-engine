// removes what HashiCorp Vault's agent injector (vault-k8s) added to a bare Pod when it was created, the same way injection.go does for Istio
// the evidence is the injector's status annotation, which it writes on each Pod it injects and which no field manager owns
// with that evidence, only the agent's own containers, volumes and mounts go, each only when no field manager owns it, and the user's vault.hashicorp.com annotations stay
// they go only as a whole, with the status annotation, when an agent container someone sent stays the whole injected set stays as on the live Pod
// the names are from vault-k8s agent-inject/agent, container_volume.go, container_init_sidecar.go, container_sidecar.go and agent.go's Patch

package normalize

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// VaultAgentRemoved is the code of the finding on a Pod whose Vault agent injection was left out
const VaultAgentRemoved = "VAULT_AGENT_REMOVED"

// VaultStatusAnnotation is the annotation Vault's agent injector writes on each Pod it injects, its value is always injected
// it also stops the injector from injecting again, so it goes with the agent and never stays behind on its own
const VaultStatusAnnotation = "vault.hashicorp.com/agent-inject-status"

// vaultInjected is the status annotation's value when the injector wrote it
const vaultInjected = "injected"

// vaultShareProcessNamespace is the annotation that asks the injector to set shareProcessNamespace, which it sets only with the init container
const vaultShareProcessNamespace = "vault.hashicorp.com/agent-share-process-namespace"

// the names the injector gives what it adds, each removed only when no one sent it
var (
	// the init container that renders the secrets before the app starts, and the sidecar that keeps them fresh
	vaultInitContainer = "vault-agent-init"
	vaultSidecar       = "vault-agent"
	// the agent's home folders, the shared memory volume the secrets are rendered to, and the volumes for a config map, a secret, TLS and a cache the annotations ask for
	vaultVolumes = []string{"home-init", "home-sidecar", vaultSecretsVolume, "vault-config", "extra-secrets", "vault-tls-secrets", "vault-agent-cache"}
)

// vaultSecretsVolume is the shared memory volume the injector mounts in the app's containers, each secret with its own path gets one named vault-secrets-custom-<n>
const vaultSecretsVolume = "vault-secrets"

// vaultSecretsVolumeName tells if the volume is the shared secrets volume or one of its per path copies
func vaultSecretsVolumeName(name string) bool {
	return name == vaultSecretsVolume || strings.HasPrefix(name, vaultSecretsVolume+"-custom-")
}

// vaultAgent takes a bare Pod and removes what Vault's agent injector added, its init and sidecar containers, the secrets mounts in the app's containers,
// its volumes, shareProcessNamespace when the Pod asked for it, and the status annotation
func vaultAgent(o *resource.Object) {
	ann := o.GetAnnotations()
	// checking if the injector wrote its status annotation and no one sent it, if not theres nothing Vault added, invoking injected which is defined in injection.go
	if ann[VaultStatusAnnotation] != vaultInjected || !injected(o, "metadata", "annotations", VaultStatusAnnotation) {
		return
	}
	spec, _, _ := unstructured.NestedMap(o.Object, "spec")
	// checking if the Pod has no spec, if so theres nothing to remove
	if spec == nil {
		return
	}
	// invoking vaultAgentSent to check if someone sent an agent container, its defined below
	// that container stays, so the status annotation stays too, without it the injector would add a second one,
	// and with it the injector skips the Pod and adds nothing back, so the init container, volumes and secrets mounts stay as on the live Pod
	if vaultAgentSent(o, spec) {
		return
	}
	var removed []string
	// removing the agent's containers, invoking dropInjected which is defined in injection.go
	for _, list := range []struct{ field, name string }{{"initContainers", vaultInitContainer}, {"containers", vaultSidecar}} {
		for _, c := range dropInjected(o, spec, list.field, []string{list.name}) {
			removed = append(removed, fmt.Sprint(c["name"]))
		}
	}
	// invoking vaultMounts to remove the secrets mounts from the containers left, its defined below
	mounts := vaultMounts(o, spec)

	var vols []string
	kept := []any{}
	// going through each volume, keeping the ones the injector didnt add
	// with the status annotation gone the injector runs again and appends its volumes without looking for one of the same name,
	// so its volumes go even when a container someone sent mounts one, a kept one would be refused as a duplicate
	for _, v := range items(spec, "volumes") {
		name, _ := v["name"].(string)
		// checking if the injector names it this way and no one sent it, invoking injectedItem which is defined in injection.go
		if (containsName(vaultVolumes, name) || vaultSecretsVolumeName(name)) && injectedItem(o, "volumes", name) {
			vols = append(vols, name)
			continue
		}
		kept = append(kept, v)
	}
	// checking if a volume went, if so the rest are written back, invoking setOrDrop which is defined in defaults.go
	if len(vols) > 0 {
		setOrDrop(spec, "volumes", kept)
	}

	// the injector sets shareProcessNamespace only with its init container and only when the Pod asks for it with the annotation
	// checking if that holds and no one sent it, if so it goes with the init container
	if _, ok := spec["shareProcessNamespace"]; ok && containsName(removed, vaultInitContainer) {
		// checking if the Pod asked for it and no one sent the field
		if _, asked := ann[vaultShareProcessNamespace]; asked && injected(o, "spec", "shareProcessNamespace") {
			delete(spec, "shareProcessNamespace")
		}
	}
	o.Object["spec"] = spec

	// the status annotation goes with the agent, so the injector adds it again
	delete(ann, VaultStatusAnnotation)
	o.SetAnnotations(ann)

	// checking if anything was removed, if so a finding says what and that Vault adds it again
	if len(removed) == 0 && len(vols) == 0 && mounts == 0 {
		return
	}
	// invoking AddFinding to note the injection was left out, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, VaultAgentRemoved,
		"left out what Vault's agent injection added (containers %s; volumes %s; %s); "+
			"the Vault agent injector adds them again when the Pod is created with its vault.hashicorp.com/agent-inject annotation",
		listOrNone(removed), listOrNone(vols), secretsMounts(mounts))
}

// vaultMounts takes a Pod and its spec, removes the secrets mounts the injector added to the containers left, each only when no field manager owns it, and gives back how many went
// the injector mounts the shared secrets volume in each container the Pod names in vault.hashicorp.com/agent-inject-containers, or in all of them, and in the init containers when it adds its own
func vaultMounts(o *resource.Object, spec map[string]any) int {
	n := 0
	for _, field := range []string{"initContainers", "containers"} {
		for _, c := range items(spec, field) {
			name, _ := c["name"].(string)
			var kept []any
			changed := false
			// going through each mount, keeping the ones the injector didnt add
			for _, m := range items(c, "volumeMounts") {
				vol, _ := m["name"].(string)
				path, _ := m["mountPath"].(string)
				// checking if its a secrets mount and no one sent it, invoking containerItem which is defined in eksidentity.go
				if vaultSecretsVolumeName(vol) && containerItem(o, field, name, "volumeMounts", "mountPath", path) {
					changed = true
					n++
					continue
				}
				kept = append(kept, m)
			}
			// checking if a mount went, if so the rest are written back
			if changed {
				setOrDrop(c, "volumeMounts", kept)
			}
		}
	}
	return n
}

// vaultAgentSent takes a Pod and its spec, and tells if it has the agent's init container or sidecar and a field manager owns it
func vaultAgentSent(o *resource.Object, spec map[string]any) bool {
	for _, list := range []struct{ field, name string }{{"initContainers", vaultInitContainer}, {"containers", vaultSidecar}} {
		for _, c := range items(spec, list.field) {
			// checking if this is the agent container and someone sent it, invoking injectedItem which is defined in injection.go
			if c["name"] == list.name && !injectedItem(o, list.field, list.name) {
				return true
			}
		}
	}
	return false
}

// secretsMounts says how many secrets mounts went
func secretsMounts(n int) string {
	// checking if one or none went, the rest are plural
	switch n {
	case 0:
		return "no secrets mounts"
	case 1:
		return "1 secrets mount"
	}
	return fmt.Sprintf("%d secrets mounts", n)
}

// listOrNone joins the names with commas, or gives back none
func listOrNone(names []string) string {
	// checking if there are none
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
