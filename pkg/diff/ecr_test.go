// tests reading a side's account and region from its ECR image hosts, when the cluster's metadata has neither

package diff

import (
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ecrDeploy gives back a snapshot resource, a Deployment of the given name running the given image
func ecrDeploy(name, image string) *snapshotv1alpha1.Resource {
	return res("apps/v1", "Deployment", "shop", name, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"`+name+
		`","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"`+name+`","image":"`+image+`"}]}}}}`, unmanaged, "")
}

// check that ECR hosts differing only by account and region are each cluster's own values, while a tag change still counts
func TestECRHostSides(t *testing.T) {
	east := "111111111111.dkr.ecr.us-east-1.amazonaws.com/shop/"
	west := "222222222222.dkr.ecr.us-west-2.amazonaws.com/shop/"
	for _, tc := range []struct {
		name        string
		webTag      string
		wantDiffer  int
		wantEnvOnly int
	}{
		{"hosts only", "1.4.2", 0, 2},
		{"hosts and a tag change", "1.4.3", 1, 1},
	} {
		a := snap("east", "", "", ecrDeploy("cart", east+"cart:1.4.2"), ecrDeploy("web", east+"web:1.4.2"))
		b := snap("west", "", "", ecrDeploy("cart", west+"cart:1.4.2"), ecrDeploy("web", west+"web:"+tc.webTag))
		r, err := Compare(a, b, Options{})
		if err != nil {
			t.Fatal(err)
		}
		// checking if each side's image hosts were read, apart from the cluster's own account and region
		if r.A.ImageAccount != "111111111111" || r.A.ImageRegion != "us-east-1" || r.B.ImageAccount != "222222222222" || r.B.ImageRegion != "us-west-2" || r.A.Account != "" || r.A.Region != "" {
			t.Errorf("%s: sides %+v %+v", tc.name, r.A, r.B)
		}
		// checking if only the tag change counts
		if differ, envOnly := r.Counts(); differ != tc.wantDiffer || envOnly != tc.wantEnvOnly {
			t.Errorf("%s: counts %d, %d; want %d, %d", tc.name, differ, envOnly, tc.wantDiffer, tc.wantEnvOnly)
		}
	}
}

// check that hosts naming more than one account or region on a side infer nothing, and that the cluster's metadata wins over its hosts
func TestECRHostInference(t *testing.T) {
	// checking if two accounts on one side infer neither
	mixed := snap("east", "", "", ecrDeploy("cart", "111111111111.dkr.ecr.us-east-1.amazonaws.com/cart:1"),
		ecrDeploy("web", "333333333333.dkr.ecr.us-east-1.amazonaws.com/web:1"))
	if sd := side(mixed); sd.ImageAccount != "" || sd.ImageRegion != "" {
		t.Errorf("mixed accounts: got %q %q, want nothing", sd.Account, sd.Region)
	}
	// checking if two regions on one side infer neither
	regions := snap("east", "", "", ecrDeploy("cart", "111111111111.dkr.ecr.us-east-1.amazonaws.com/cart:1"),
		ecrDeploy("web", "111111111111.dkr.ecr.us-west-2.amazonaws.com/web:1"))
	if sd := side(regions); sd.ImageAccount != "" || sd.ImageRegion != "" {
		t.Errorf("mixed regions: got %q %q, want nothing", sd.Account, sd.Region)
	}
	// checking if the EKS ARN wins over the hosts
	arn := snap("east", "arn:aws:eks:eu-west-1:111111111111:cluster/east", "", ecrDeploy("cart", "222222222222.dkr.ecr.us-east-1.amazonaws.com/cart:1"))
	if sd := side(arn); sd.Account != "111111111111" || sd.Region != "eu-west-1" || sd.ImageAccount != "" {
		t.Errorf("metadata: got %q %q %q, want 111111111111 eu-west-1 and no image hosts", sd.Account, sd.Region, sd.ImageAccount)
	}
	// checking if a known region is kept and the hosts are read apart from it
	region := snap("east", "", "eu-west-1", ecrDeploy("cart", "111111111111.dkr.ecr.us-east-1.amazonaws.com/cart:1"))
	if sd := side(region); sd.Account != "" || sd.Region != "eu-west-1" || sd.ImageAccount != "111111111111" || sd.ImageRegion != "us-east-1" {
		t.Errorf("known region: got %+v", sd)
	}
	// checking if the platform's own images, from AWS's accounts, are left out
	platform := snap("east", "", "", ecrDeploy("cart", "111111111111.dkr.ecr.us-east-1.amazonaws.com/cart:1"),
		res("apps/v1", "DaemonSet", "kube-system", "aws-node", `{"image":"602401143452.dkr.ecr.us-east-1.amazonaws.com/amazon-k8s-cni:v1"}`, snapshotv1alpha1.Source_SOURCE_PLATFORM, "eks"))
	if sd := side(platform); sd.ImageAccount != "111111111111" {
		t.Errorf("platform images: got %q, want 111111111111", sd.ImageAccount)
	}
	// checking if AWS's own registries, like the EKS add-on registry, are left out
	market := snap("east", "", "", ecrDeploy("cart", "111111111111.dkr.ecr.us-east-1.amazonaws.com/cart:1"),
		ecrDeploy("agent", "602401143452.dkr.ecr.us-east-1.amazonaws.com/eks/agent:2"))
	if sd := side(market); sd.ImageAccount != "111111111111" {
		t.Errorf("AWS registry image: got %q, want 111111111111", sd.ImageAccount)
	}
	// checking if only AWS's own registries infer nothing
	if sd := side(snap("east", "", "", ecrDeploy("agent", "602401143452.dkr.ecr.us-east-1.amazonaws.com/eks/agent:2"))); sd.ImageAccount != "" {
		t.Errorf("AWS registry only: got %q, want nothing", sd.ImageAccount)
	}
	// checking if the FIPS and China forms are read
	for host, want := range map[string]string{
		"111111111111.dkr.ecr-fips.us-gov-west-1.amazonaws.com": "us-gov-west-1",
		"111111111111.dkr.ecr.cn-north-1.amazonaws.com.cn":      "cn-north-1",
	} {
		if sd := side(snap("east", "", "", ecrDeploy("cart", host+"/cart:1"))); sd.ImageAccount != "111111111111" || sd.ImageRegion != want {
			t.Errorf("%s: got %q %q", host, sd.ImageAccount, sd.ImageRegion)
		}
	}
}

// check that two values bound to their own regions match only when the rest of them does, so an ECR image's tag change counts
func TestRegionBoundRest(t *testing.T) {
	a := "111111111111.dkr.ecr.us-east-1.amazonaws.com/shop/web:1.4.2"
	// checking if the same image in each region matches
	if !regionBound(a, "222222222222.dkr.ecr.us-west-2.amazonaws.com/shop/web:1.4.2") {
		t.Error("same image in each region: want region-bound")
	}
	// checking if another tag doesnt
	if regionBound(a, "222222222222.dkr.ecr.us-west-2.amazonaws.com/shop/web:1.4.3") {
		t.Error("another tag: want it counted")
	}
	// checking if two subnet IDs still match
	if !regionBound("subnet-0a1b2c3d4e5f6a7b8", "subnet-0b2c3d4e5f6a7b8c9") {
		t.Error("subnet IDs: want region-bound")
	}
	// checking if Key Vault IDs in each subscription, named apart, stay set aside
	kvA := "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/shop/providers/Microsoft.KeyVault/vaults/kv-shop-7f3a"
	kvB := "/subscriptions/11111111-1111-1111-1111-111111111111/resourceGroups/shop/providers/Microsoft.KeyVault/vaults/kv-shop-9b2c"
	if !regionBound(kvA, kvB) {
		t.Error("Key Vault IDs: want region-bound")
	}
	// checking if subnet and security group lists of other lengths and spacing stay set aside
	for _, tc := range [][2]string{
		{"subnet-0a1b2c3d4e5f6a7b8,subnet-0b2c3d4e5f6a7b8c9,subnet-0c3d4e5f6a7b8c9d0", "subnet-0d4e5f6a7b8c9d0e1,subnet-0e5f6a7b8c9d0e1f2"},
		{"sg-0a1b2c3d4e5f6a7b8, sg-0b2c3d4e5f6a7b8c9", "sg-0c3d4e5f6a7b8c9d0,sg-0d4e5f6a7b8c9d0e1"},
	} {
		if !regionBound(tc[0], tc[1]) {
			t.Errorf("%q and %q: want region-bound", tc[0], tc[1])
		}
	}
	// checking if an image digest change counts
	if regionBound("111111111111.dkr.ecr.us-east-1.amazonaws.com/web@sha256:aaaa", "222222222222.dkr.ecr.us-west-2.amazonaws.com/web@sha256:bbbb") {
		t.Error("another digest: want it counted")
	}
}

// check that a region the image hosts name doesnt stand for the cluster's, so a central registry doesnt hide a real region difference
func TestECRHostCentralRegistry(t *testing.T) {
	// app gives back a Deployment running the central registry's image with the given AWS_REGION
	app := func(region string) *snapshotv1alpha1.Resource {
		return res("apps/v1", "Deployment", "shop", "web", `{"spec":{"template":{"spec":{"containers":[{"name":"web",`+
			`"image":"333333333333.dkr.ecr.us-east-1.amazonaws.com/shop/web:1.4.2","env":[{"name":"AWS_REGION","value":"`+region+`"}]}]}}}}`, unmanaged, "")
	}
	r, err := Compare(snap("east", "", "", app("us-east-1")), snap("west", "", "", app("us-west-2")), Options{})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the region difference counts
	if differ, _ := r.Counts(); differ != 1 {
		t.Errorf("counts %d, want 1: %+v", differ, r.Changed)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
