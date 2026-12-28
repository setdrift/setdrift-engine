// tests how translate reads image references and which images RESTORE.md copies to the target's registry

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that images split into host, repository and tag or digest, and only a cloud's private registry has a cloud
func TestParseImage(t *testing.T) {
	m := load(t)
	// going through private registries of each cloud, a public one, a local one and a Docker Hub image
	for _, tc := range []struct{ ref, host, repo, tag, cloud string }{
		{"111122223333.dkr.ecr.us-east-2.amazonaws.com/acme/shop:1.4", "111122223333.dkr.ecr.us-east-2.amazonaws.com", "acme/shop", ":1.4", "aws"},
		{"acmeshop.azurecr.io/acme/shop@sha256:abc", "acmeshop.azurecr.io", "acme/shop", "@sha256:abc", "azure"},
		{"us-central1-docker.pkg.dev/example-project/acme/shop", "us-central1-docker.pkg.dev", "example-project/acme/shop", "", "gcp"},
		{"public.ecr.aws/nginx/nginx:1.27", "public.ecr.aws", "nginx/nginx", ":1.27", ""},
		{"localhost:5000/shop:1", "localhost:5000", "shop", ":1", ""},
		{"nginx:1.27", "", "nginx:1.27", "", ""},
	} {
		// invoking parseImage and cloudOf to split the reference and find its cloud, theyre defined in images.go
		host, repo, tag := parseImage(tc.ref)
		cloud, _ := cloudOf(m, host)
		// checking if any part differs from the expected
		if host != tc.host || repo != tc.repo || tag != tc.tag || cloud != tc.cloud {
			t.Errorf("%s: got %q %q %q %q", tc.ref, host, repo, tag, cloud)
		}
	}
}

// check that only images in another cloud's private registry are copied, once each, and RESTORE.md's step names the target's commands
func TestImagesToCopy(t *testing.T) {
	// deploy builds a Deployment in shop with one container per image
	deploy := func(name string, images ...string) *unstructured.Unstructured {
		var cs []any
		// adding a container for each image
		for _, img := range images {
			cs = append(cs, map[string]any{"name": "c", "image": img})
		}
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"name": name, "namespace": "shop"},
			"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"containers": cs}}}}}
	}
	m := load(t)
	ecr := "111122223333.dkr.ecr.us-east-2.amazonaws.com/acme/shop:1.4"
	// the ECR image twice, a public ECR image, an ACR image and a public Google image
	objs := []*unstructured.Unstructured{
		deploy("web", ecr, "public.ecr.aws/nginx/nginx:1.27"),
		deploy("worker", ecr, "acmeshop.azurecr.io/acme/worker:2", "gcr.io/google-samples/gb-frontend:v5"),
	}
	// invoking imagesToCopy for AKS, its defined in images.go
	imgs := imagesToCopy(m, objs, platform.AKS, "", nil)
	// checking if only the ECR image is copied, once, with its region
	if len(imgs) != 1 || imgs[0].Ref != ecr || imgs[0].Region != "us-east-2" {
		t.Fatalf("to AKS: got %+v, want only the ECR image", imgs)
	}
	var b strings.Builder
	// invoking imagesStep to write RESTORE.md's step for AKS, its defined in images.go
	imagesStep(m, &b, imgs, platform.AKS, "translations/te2a", "", "")
	// checking that the step imports with az acr and rewrites the image name
	for _, want := range []string{
		`az acr import --name "$ACR" --source=` + ecr + ` --image=acme/shop:1.4 --username AWS --password "$(aws ecr get-login-password --region us-east-2)"`,
		"- name: \"111122223333.dkr.ecr.us-east-2.amazonaws.com/acme/shop\"\n  newName: \"<registry>/acme/shop\"",
	} {
		// checking if this line is missing
		if !strings.Contains(b.String(), want) {
			t.Errorf("AKS step lacks %q:\n%s", want, b.String())
		}
	}
	// checking if GKE copies both the ECR and the ACR image
	if got := imagesToCopy(m, objs, platform.GKE, "", nil); len(got) != 2 {
		t.Errorf("to GKE: got %+v, want the ECR and ACR images", got)
	}
	b.Reset()
	// writing the step for GKE
	imagesStep(m, &b, imagesToCopy(m, objs, platform.GKE, "", nil), platform.GKE, "translations/te2g", "", "")
	// checking if the GKE step copies with crane and logs in to the ACR registry
	if !strings.Contains(b.String(), `crane copy `+ecr+` "$REGISTRY"/acme/shop:1.4`) || !strings.Contains(b.String(), "crane auth login acmeshop.azurecr.io") {
		t.Errorf("GKE step:\n%s", b.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
