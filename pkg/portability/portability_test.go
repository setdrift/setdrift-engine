// tests finding region- and account-bound values, by kind, by comparing two values and by scanning a manifest

package portability

import "testing"

// check that each kind finds its value in the cloud's format, says what its bound to, and leaves look-alikes alone
func TestFind(t *testing.T) {
	// going over a value of each kind with the kind and binding it should get
	for _, tc := range []struct {
		in          string
		kind, bound string
	}{
		{"111122223333.dkr.ecr.us-east-2.amazonaws.com/acme/shop:1.4", "ECR image", "us-east-2, account 111122223333"},
		{"arn:aws:acm:us-east-2:111122223333:certificate/0f2c9a4e-7b1d-4c3a-9e8f-1a2b3c4d5e6f", "AWS ARN (acm)", "us-east-2, account 111122223333"},
		{"arn:aws:kms:us-east-2:111122223333:key/6a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "AWS ARN (kms)", "us-east-2, account 111122223333"},
		{"arn:aws:sqs:us-east-2:111122223333:shop-orders", "AWS ARN (sqs)", "us-east-2, account 111122223333"},
		{"arn:aws:iam::111122223333:role/shop", "AWS ARN (iam)", "account 111122223333"},
		{"subnet-0a1b2c3d4e5f6a7b8", "AWS subnet ID", "one VPC's subnet"},
		{"sg-0c3d4e5f6a7b8c9d0", "AWS security group ID", "one VPC's security group"},
		{"https://oidc.eks.us-east-2.amazonaws.com/id/0123456789ABCDEF0123456789ABCDEF", "EKS OIDC issuer", "one EKS cluster, us-east-2"},
		{"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-shop/providers/Microsoft.ManagedIdentity/userAssignedIdentities/shop", "Azure resource ID", "subscription 00000000-0000-0000-0000-000000000000, resource group acme-shop"},
		{"https://acme-shop-kv.vault.azure.net/", "Azure Key Vault URL", "Key Vault acme-shop-kv"},
		{"us-central1-docker.pkg.dev/example-project/acme/shop:1.4", "Artifact Registry image", "us-central1, project example-project"},
	} {
		ms := Find(tc.in)
		// checking if exactly one value is found, of the expected kind and binding, with its page
		if len(ms) != 1 || ms[0].Kind != tc.kind || ms[0].Bound != tc.bound || ms[0].Doc == "" {
			t.Errorf("%s: got %+v, want one %s bound to %q", tc.in, ms, tc.kind, tc.bound)
		}
	}
	// going over values that look close but arent bound to a region or account
	for _, in := range []string{"public.ecr.aws/docker/library/busybox:1.36", "docker.io/acme/shop:1.4", "subnet-mask", "sg-shop", "acme.vault.example.com", "ghcr.io/acme/shop"} {
		// checking if no value is found in them
		if ms := Find(in); len(ms) != 0 {
			t.Errorf("%s: got %+v, want nothing", in, ms)
		}
	}
}

// check that two values of the same kinds count as each cluster's own, and different kinds or none dont
func TestSameKinds(t *testing.T) {
	// checking if two subnet IDs are the same kinds
	if !SameKinds("subnet-0a1b2c3d4e5f6a7b8", "subnet-0b2c3d4e5f6a7b8c9") {
		t.Error("two subnet IDs: want the same kinds")
	}
	// checking if a subnet and a security group are different kinds
	if SameKinds("subnet-0a1b2c3d4e5f6a7b8", "sg-0c3d4e5f6a7b8c9d0") {
		t.Error("a subnet and a security group: want different kinds")
	}
	// checking if values with no bound value count as different
	if SameKinds("shop", "web") {
		t.Error("no bound values: want false")
	}
}

// check that Scan finds values in nested fields with their paths
func TestScan(t *testing.T) {
	obj := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
		map[string]any{"image": "111122223333.dkr.ecr.us-east-2.amazonaws.com/acme/shop:1.4"}}}}}}
	// invoking Scan on a Deployment with an ECR image, its defined in portability.go
	fs := Scan("Deployment sd-apps/shop-worker", obj)
	// checking if the image is found once, with its path and object
	if len(fs) != 1 || fs[0].Path != "spec.template.spec.containers[0].image" || fs[0].Object != "Deployment sd-apps/shop-worker" {
		t.Errorf("got %+v", fs)
	}
}

// check that an ARN or resource group ends at a backtick, angle bracket or square bracket, none of which they ever hold, and keeps parentheses
func TestFindStopsAtMarkup(t *testing.T) {
	// going over values with markdown after them and what each should be found as
	for _, tc := range []struct{ in, value, bound string }{
		{"arn:aws:iam::111122223333:role/x`[click](https://acme.example/x)<img/src=x>`", "arn:aws:iam::111122223333:role/x", "account 111122223333"},
		{"arn:aws:iam::111122223333:role/x<img>", "arn:aws:iam::111122223333:role/x", "account 111122223333"},
		{"arn:aws:iam::111122223333:role/x[a](b)", "arn:aws:iam::111122223333:role/x", "account 111122223333"},
		{"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-shop`<img>", "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-shop", "subscription 00000000-0000-0000-0000-000000000000, resource group acme-shop"},
		{"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-shop[a]", "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-shop", "subscription 00000000-0000-0000-0000-000000000000, resource group acme-shop"},
		// a resource group may have parentheses in its name, so they stay in it
		{"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-shop(prod)", "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-shop(prod)", "subscription 00000000-0000-0000-0000-000000000000, resource group acme-shop(prod)"},
	} {
		ms := Find(tc.in)
		// checking if exactly one value is found, ending before the markdown
		if len(ms) != 1 || ms[0].Value != tc.value || ms[0].Bound != tc.bound {
			t.Errorf("%s: got %+v, want %q bound to %q", tc.in, ms, tc.value, tc.bound)
		}
	}
	// an S3 object key may have parentheses, so an ARN keeps them, code and cell already make them safe in markdown
	s3 := "arn:aws:s3:::acme-shop/logs/(2026)/report (1).csv"
	// checking if the ARN isnt found whole, up to the space in the key
	if ms := Find(s3); len(ms) != 1 || ms[0].Value != "arn:aws:s3:::acme-shop/logs/(2026)/report" {
		t.Errorf("%s: got %+v, want the key up to its space", s3, ms)
	}
	s3 = "arn:aws:s3:::acme-shop/logs/(2026)/report(1).csv"
	// checking if an ARN whose key has parentheses isnt found whole
	if ms := Find(s3); len(ms) != 1 || ms[0].Value != s3 {
		t.Errorf("%s: got %+v, want it whole", s3, ms)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
