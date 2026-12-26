// removes what the Datadog Cluster Agent's agent sidecar webhook added to a bare Pod when it was created, as on EKS Fargate, the same way datadog.go does for its other webhooks
// it adds the Agent as the datadog-agent-injected container, with a read only root filesystem an init container and the volumes it mounts, and for the fargate provider
// a socket volume mounted in every container, the socket env vars in the app's containers, and shareProcessNamespace, in place of config injection's host path socket volume
// when it skips a Pod, its namespace has no datadog-secret Secret, it adds nothing but its record, the sidecar-injection-status and -error annotations,
// and for the fargate provider it still removes config injection's socket volumes and mounts, leaving its socket env vars pointing at no mount;
// library injection runs config injection again after it (autoinstrumentation/auto_instrumentation.go), so only a Pod with no library is left that way
// the sidecar keeps no record of what it added, so like datadogConfig the evidence is that the Pod has managedFields, no field manager owns the field, and it holds what the webhook writes
// the names and values are from DataDog/datadog-agent 7.87.0 (commit 7d66a4fa6be579f7c955dc79080675b0665f6e51), pkg/clusteragent/admission/mutate/agent_sidecar,
// agent_sidecar.go, constants.go and providers.go, and common/common.go

package normalize

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// what the agent sidecar webhook adds, from constants.go and agent_sidecar.go
const (
	// the Agent container it adds
	ddSidecarContainer = "datadog-agent-injected"
	// the init container it adds with a read only root filesystem, copying the Agent's config into the agent-config volume, and its command
	ddSidecarInit    = "init-copy-agent-config"
	ddSidecarInitCmd = "cp -R /etc/datadog-agent/* /agent-config/"
	// the volume holding the cluster agent's CA when TLS verification is on, and the ConfigMap it comes from
	ddSidecarCAVolume    = "agent-ca-cert"
	ddSidecarCAConfigMap = "datadog-ca-cert"
	// its record when it skips a Pod, and the status it writes then
	ddSidecarStatusAnnotation = "internal.agent.datadoghq.com/sidecar-injection-status"
	ddSidecarErrorAnnotation  = "internal.agent.datadoghq.com/sidecar-injection-error"
	ddSidecarSkipped          = "skipped"
	// the Pod label the webhook picks Pods by when no selector is set, its value the provider, from labelSelectors in agent_sidecar.go
	ddSidecarLabel = "agent.datadoghq.com/sidecar"
)

// what the fargate provider adds, from providers.go
const (
	// the provider's name, as the label that picks a Pod for it holds it
	ddFargateProvider = "fargate"
	// the env var the Agent container gets for the fargate provider, it tells the provider was used
	ddFargateEnv = "DD_EKS_FARGATE"
	// the empty dir socket volume mounted in every container, and where
	ddFargateVolume    = "ddsockets"
	ddFargateSocketDir = "/var/run/datadog"
)

// ddSidecarVolumes are the empty dir volumes the Agent container mounts, with a read only root filesystem or kubelet API logging
var ddSidecarVolumes = []string{"agent-config", "agent-option", "agent-tmp", "agent-log"}

// datadogSidecar takes a bare Pod and its spec, and removes what the agent sidecar webhook added, the Agent container and its init container,
// for the fargate provider the socket volume's mounts and shareProcessNamespace, and the volumes no container left mounts, each only when no field manager owns it
// the env vars the fargate provider adds to the app's containers are config injection's socket env vars, datadogConfig removes them once r.fargate is set
// its record of a skipped Pod goes whatever the Pod has, when no field manager owns it
func datadogSidecar(o *resource.Object, spec map[string]any, r *ddRemoved) {
	// removing the record of a skip, the webhook writes it again when it skips the Pod in the target, invoking injected which is defined in injection.go
	ann := o.GetAnnotations()
	// checking if the webhook skipped the Pod for the fargate provider, the record is its own and the label picked the Pod with the fargate provider
	skipped := ann[ddSidecarStatusAnnotation] == ddSidecarSkipped && o.GetLabels()[ddSidecarLabel] == ddFargateProvider &&
		injected(o, "metadata", "annotations", ddSidecarStatusAnnotation)
	for _, a := range []string{ddSidecarStatusAnnotation, ddSidecarErrorAnnotation} {
		// checking if its there and no one sent it
		if _, ok := ann[a]; ok && injected(o, "metadata", "annotations", a) {
			delete(ann, a)
			r.annotations++
		}
	}
	o.SetAnnotations(ann)
	// checking if the Pod has managedFields, the sidecar keeps no record, so without them theres no telling what someone sent
	if len(o.GetManagedFields()) == 0 {
		return
	}
	// checking if it was a fargate skip, if so config injection's socket volumes went and its socket env vars point where they were mounted,
	// the default socket path, the one the fargate provider mounts its own socket volume at
	if skipped {
		r.fargate = true
		ddUnlisted(spec, r)
		return
	}
	var agent map[string]any
	for _, c := range items(spec, "containers") {
		// checking if its the Agent container
		if c["name"] == ddSidecarContainer {
			agent = c
		}
	}
	// checking if the Agent container is there and no one sent it, invoking injectedItem which is defined in injection.go
	if agent == nil || !injectedItem(o, "containers", ddSidecarContainer) {
		return
	}
	image, _ := agent["image"].(string)
	r.fargate = envValue(items(agent, "env"), ddFargateEnv) == "true"
	// removing the Agent container, invoking dropInjected which is defined in injection.go
	dropInjected(o, spec, "containers", []string{ddSidecarContainer})
	r.containers = append(r.containers, ddSidecarContainer)
	// removing its init container, when its the webhook's, the Agent's image running its copy command
	for _, c := range items(spec, "initContainers") {
		cmd, _, _ := unstructured.NestedStringSlice(c, "command")
		// checking if its the init container as the webhook writes it
		if c["name"] == ddSidecarInit && c["image"] == image && slices.Equal(cmd, []string{"sh", "-c", ddSidecarInitCmd}) &&
			len(dropInjected(o, spec, "initContainers", []string{ddSidecarInit})) > 0 {
			r.inits = append(r.inits, ddSidecarInit)
		}
	}
	vols := ddSidecarVolumes
	// checking if the fargate provider was used, if so the socket volume's mounts and shareProcessNamespace are the webhook's too
	if r.fargate {
		for _, field := range []string{"initContainers", "containers"} {
			for _, c := range items(spec, field) {
				name, _ := c["name"].(string)
				drop := map[string]bool{}
				for _, m := range items(c, "volumeMounts") {
					// checking if its the socket mount as the webhook writes it, writable, and no one sent it, invoking containerItem which is defined in eksidentity.go
					if m["name"] == ddFargateVolume && m["mountPath"] == ddFargateSocketDir && m["readOnly"] != true &&
						containerItem(o, field, name, "volumeMounts", "mountPath", ddFargateSocketDir) {
						drop[ddFargateSocketDir] = true
					}
				}
				// invoking ddDrop to remove it, its defined in datadog.go
				r.mounts += ddDrop(c, "volumeMounts", "mountPath", drop)
			}
		}
		// checking if the Pod shares its process namespace and no one sent it
		if spec["shareProcessNamespace"] == true && injected(o, "spec", "shareProcessNamespace") {
			delete(spec, "shareProcessNamespace")
		}
		vols = append(slices.Clone(vols), ddFargateVolume)
		ddUnlisted(spec, r)
	}
	// removing the volumes no container still mounts, each only when its the shape the webhook writes, invoking ddVolume, ddEmptyDir and mounted which are defined in datadog.go and eksidentity.go
	for _, v := range append(vols, ddSidecarCAVolume) {
		vol := ddVolume(spec, v)
		// checking if its there, unmounted and the webhook's shape
		if vol == nil || mounted(spec, v) || !ddSidecarVolume(v, vol) {
			continue
		}
		if len(dropInjected(o, spec, "volumes", []string{v})) > 0 {
			r.volumes = append(r.volumes, v)
		}
	}
}

// ddUnlisted notes config injection's socket volumes the Pod no longer has, the fargate provider removes them and the autoscaler annotation still lists them
func ddUnlisted(spec map[string]any, r *ddRemoved) {
	for _, v := range ddSocketVolumes {
		// checking if the Pod has no such volume
		if ddVolume(spec, v) == nil {
			r.unlisted = append(r.unlisted, v)
		}
	}
}

// ddSidecarVolume tells if the volume is as the agent sidecar webhook writes it, the CA from its ConfigMap, the others empty dirs
func ddSidecarVolume(name string, v map[string]any) bool {
	// checking if its the CA volume
	if name == ddSidecarCAVolume {
		cm, _ := v["configMap"].(map[string]any)
		return cm != nil && cm["name"] == ddSidecarCAConfigMap && len(v) == 2
	}
	return ddEmptyDir(v)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
