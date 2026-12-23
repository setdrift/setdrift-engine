// tests that container images are kept as they are, in every kind of container list, while a credential in one is still redacted

package redact_test

import (
	"slices"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

const (
	// cnsV2 and cniV2 are the AKS images #148 redacted, their path words and digits run together read as random
	cnsV2 = "mcr.microsoft.com/containernetworking/v2/azure-cns:v1.8.19-1"
	cniV2 = "mcr.microsoft.com/containernetworking/v2/azure-cni:v1.8.19-1"
	// tokenTag is a GitHub token shape in a tag, its built here so secret scanners dont flag the file
	tokenTag = "ghcr.io/acme/shop:ghp_" + "Ab3dEf5hIj7lMn9pQr1tUv3xYz5bCd7fGh9j"
)

// check that images in containers, initContainers and ephemeralContainers, in a Pod and in pod templates, are kept, and a token in one is redacted
func TestContainerImagesKept(t *testing.T) {
	// a DaemonSet like AKS's azure-cns, a CronJob, and a Pod with an ephemeral container
	for _, c := range []struct {
		name, manifest string
		want           []string
	}{
		{"daemonset", `{"apiVersion": "apps/v1", "kind": "DaemonSet", "metadata": {"name": "azure-cns", "namespace": "kube-system"},
		  "spec": {"template": {"spec": {
		    "initContainers": [{"name": "cni-installer", "image": "` + cniV2 + `"}],
		    "containers": [{"name": "cns-container", "image": "` + cnsV2 + `"}]}}}}`, nil},
		{"cronjob", `{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": {"name": "report", "namespace": "shop"},
		  "spec": {"jobTemplate": {"spec": {"template": {"spec": {"containers": [{"name": "report", "image": "` + cnsV2 + `"}]}}}}}}`, nil},
		{"pod", `{"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "api", "namespace": "shop"},
		  "spec": {"containers": [{"name": "api", "image": "` + cniV2 + `"}],
		    "ephemeralContainers": [{"name": "debug", "image": "` + cnsV2 + `"}]}}`, nil},
		{"token-tag", `{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "api", "namespace": "shop"},
		  "spec": {"template": {"spec": {
		    "initContainers": [{"name": "migrate", "image": "` + tokenTag + `"}],
		    "containers": [{"name": "api", "image": "` + cnsV2 + `"}]}}}}`,
			[]string{"spec.template.spec.initContainers[migrate].image"}},
	} {
		o := process(t, c.manifest)
		// checking if exactly the expected images were redacted
		if got := paths(o); !slices.Equal(got, c.want) {
			t.Errorf("%s: redacted %v, want %v", c.name, got, c.want)
		}
	}
}

// check that FieldValue judges a live container's image the same way the redactor does
func TestFieldValueImage(t *testing.T) {
	for _, c := range []struct{ path, v, want string }{
		{"spec.template.spec.containers[cns-container].image", cnsV2, cnsV2},
		{"spec.template.spec.initContainers[cni-installer].image", cniV2, cniV2},
		{"spec.template.spec.containers[api].image", tokenTag, redact.Placeholder},
	} {
		// invoking FieldValue and checking if it gave back the expected value, its defined in embedded.go
		if got := redact.FieldValue(c.path, c.v); got != c.want {
			t.Errorf("redact.FieldValue(%s) = %v, want %v", c.path, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
