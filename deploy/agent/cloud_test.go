// tests the chart's cloud.* values: off by default with nothing added, the identity on the agent's ServiceAccount alone,
// the NetworkPolicy letting in the credential endpoint but never the instance metadata address, and every value the cloud would refuse failing the render

package agent

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"
)

// rendered is the chart's objects this test reads, by name
type rendered struct {
	agent    appsv1.Deployment
	accounts map[string]corev1.ServiceAccount
	policy   networkingv1.NetworkPolicy
}

// helmCloud renders the chart with an ingest destination and the given flags, giving back the output and helm's error
func helmCloud(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	base := []string{"template", "setdrift-agent", "../../charts/setdrift-agent", "--namespace", "setdrift",
		"--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com", "--set", "rbac.renderedGroupsOnly=true",
		"--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}"}
	out, err := exec.Command("helm", append(base, args...)...).CombinedOutput()
	return string(out), err
}

// renderCloud renders the chart and gives back its Deployment, ServiceAccounts and the agent's NetworkPolicy
func renderCloud(t *testing.T, args ...string) rendered {
	t.Helper()
	out, err := helmCloud(t, args...)
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	r := rendered{accounts: map[string]corev1.ServiceAccount{}}
	for _, doc := range bytes.Split([]byte(out), []byte("\n---")) {
		var meta struct {
			Kind     string
			Metadata struct{ Name string }
		}
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatal(err)
		}
		switch {
		case meta.Kind == "Deployment" && meta.Metadata.Name == "setdrift-agent":
			if err := yaml.Unmarshal(doc, &r.agent); err != nil {
				t.Fatal(err)
			}
		case meta.Kind == "ServiceAccount":
			var sa corev1.ServiceAccount
			if err := yaml.Unmarshal(doc, &sa); err != nil {
				t.Fatal(err)
			}
			r.accounts[sa.Name] = sa
		case meta.Kind == "NetworkPolicy" && meta.Metadata.Name == "setdrift-agent":
			if err := yaml.Unmarshal(doc, &r.policy); err != nil {
				t.Fatal(err)
			}
		}
	}
	return r
}

// cloudOn gives the flags for a cloud read on the given cloud, with the values it requires
func cloudOn(provider string, more ...string) []string {
	args := []string{"--set", "cloud.enabled=true", "--set", "cloud.provider=" + provider, "--set", "cloud.cluster=shop"}
	switch provider {
	case "azure":
		args = append(args, "--set", "cloud.resourceGroup=acme-rg", "--set", "cloud.azure.clientId=00000000-0000-0000-0000-000000000000")
	case "gcp":
		args = append(args, "--set", "cloud.location=us-central1")
	}
	return append(args, more...)
}

// args gives the agent container's arguments
func (r rendered) args() []string { return r.agent.Spec.Template.Spec.Containers[0].Args }

// env gives the agent container's environment variable named, and whether it is set
func (r rendered) env(name string) (string, bool) {
	for _, e := range r.agent.Spec.Template.Spec.Containers[0].Env {
		if e.Name == name {
			return e.Value, true
		}
	}
	return "", false
}

// allows reports whether the agent's NetworkPolicy allows the CIDR on the port, by a rule naming that CIDR
func (r rendered) allows(cidr string, port int) bool {
	for _, rule := range r.policy.Spec.Egress {
		for _, to := range rule.To {
			if to.IPBlock == nil || to.IPBlock.CIDR != cidr {
				continue
			}
			for _, p := range rule.Ports {
				if p.Port != nil && p.Port.IntValue() == port {
					return true
				}
			}
		}
	}
	return false
}

// metadataReachable reports whether any egress rule reaches the instance metadata address, 169.254.169.254, on port 80
func (r rendered) metadataReachable() bool {
	for _, rule := range r.policy.Spec.Egress {
		port := len(rule.Ports) == 0
		for _, p := range rule.Ports {
			port = port || (p.Port != nil && p.Port.IntValue() == 80)
		}
		if !port {
			continue
		}
		if len(rule.To) == 0 {
			return true
		}
		for _, to := range rule.To {
			if to.IPBlock == nil {
				continue
			}
			if to.IPBlock.CIDR == "169.254.169.254/32" {
				return true
			}
			if to.IPBlock.CIDR == "0.0.0.0/0" && !contains(to.IPBlock.Except, "169.254.0.0/16") {
				return true
			}
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// check that cloud.enabled is off by default, and the chart adds no argument, annotation, label, variable or egress rule for it
func TestCloudOffByDefault(t *testing.T) {
	r := renderCloud(t)
	for _, a := range r.args() {
		if strings.HasPrefix(a, "--cloud") {
			t.Errorf("the agent got %s with cloud.enabled off", a)
		}
	}
	if len(r.accounts["setdrift-agent"].Annotations) != 0 {
		t.Errorf("the agent's ServiceAccount has annotations %v", r.accounts["setdrift-agent"].Annotations)
	}
	if _, ok := r.agent.Spec.Template.Labels["azure.workload.identity/use"]; ok {
		t.Error("the pod has the workload identity label with cloud.enabled off")
	}
	if _, ok := r.env("AWS_EC2_METADATA_DISABLED"); ok {
		t.Error("AWS_EC2_METADATA_DISABLED is set with cloud.enabled off")
	}
	// DNS, the API server and the destination, as before cloud reads
	if len(r.policy.Spec.Egress) != 3 {
		t.Errorf("the NetworkPolicy has %d egress rules, want 3", len(r.policy.Spec.Egress))
	}
	// values set but cloud.enabled off add nothing either
	off := renderCloud(t, "--set", "cloud.provider=aws", "--set", "cloud.cluster=shop", "--set", "cloud.aws.roleArn=arn:aws:iam::111122223333:role/sd-aws-cloudread-role")
	if len(off.accounts["setdrift-agent"].Annotations) != 0 || len(off.policy.Spec.Egress) != 3 {
		t.Error("cloud values with cloud.enabled off changed the ServiceAccount or the NetworkPolicy")
	}
}

// check that EKS Pod Identity gets the agent's flags, its endpoint and IMDS turned off, and that the instance metadata address stays blocked
func TestCloudAWSPodIdentity(t *testing.T) {
	r := renderCloud(t, cloudOn("aws", "--set", "cloud.location=us-east-1", "--set", "cloud.timeout=90s")...)
	want := []string{"--cloud=true", "--cloud-provider=aws", "--cloud-cluster=shop", "--cloud-location=us-east-1", "--cloud-timeout=90s"}
	for _, w := range want {
		if !contains(r.args(), w) {
			t.Errorf("the agent's arguments leave out %s: %v", w, r.args())
		}
	}
	for _, a := range r.args() {
		if strings.HasPrefix(a, "--cloud-project") || strings.HasPrefix(a, "--cloud-resource-group") {
			t.Errorf("the agent got %s on EKS", a)
		}
	}
	if v, _ := r.env("AWS_EC2_METADATA_DISABLED"); v != "true" {
		t.Error("AWS_EC2_METADATA_DISABLED isn't true")
	}
	if !r.allows("169.254.170.23/32", 80) || !r.allows("fd00:ec2::23/128", 80) {
		t.Error("the NetworkPolicy leaves out the Pod Identity agent")
	}
	if r.metadataReachable() {
		t.Error("the NetworkPolicy lets the pod reach the instance metadata address")
	}
	// Pod Identity's association names the role, so the ServiceAccount gets nothing
	if len(r.accounts["setdrift-agent"].Annotations) != 0 {
		t.Errorf("the ServiceAccount has annotations %v with Pod Identity", r.accounts["setdrift-agent"].Annotations)
	}
	// public 443 is already the destination's, so the cloud adds only the credential endpoint
	if len(r.policy.Spec.Egress) != 4 {
		t.Errorf("the NetworkPolicy has %d egress rules, want 4", len(r.policy.Spec.Egress))
	}
}

// check that IRSA puts the role on the agent's ServiceAccount alone and leaves out the Pod Identity endpoint
func TestCloudAWSIRSA(t *testing.T) {
	role := "arn:aws:iam::111122223333:role/setdrift/sd-aws-cloudread-role"
	r := renderCloud(t, cloudOn("aws", "--set", "cloud.aws.roleArn="+role, "--set", "serviceAccount.annotations.acme\\.example/team=shop")...)
	sa := r.accounts["setdrift-agent"]
	if sa.Annotations["eks.amazonaws.com/role-arn"] != role || sa.Annotations["acme.example/team"] != "shop" {
		t.Errorf("the ServiceAccount's annotations are %v", sa.Annotations)
	}
	if r.allows("169.254.170.23/32", 80) || r.metadataReachable() {
		t.Error("the NetworkPolicy reaches a node endpoint with IRSA")
	}
	// the same role set in both places, the same way, is fine
	renderCloud(t, cloudOn("aws", "--set", "cloud.aws.roleArn="+role, "--set", "serviceAccount.annotations.eks\\.amazonaws\\.com/role-arn="+role)...)
}

// check that Entra Workload ID gets its client id annotation, its pod label and the AKS flags, and no node endpoint
func TestCloudAzure(t *testing.T) {
	r := renderCloud(t, cloudOn("azure", "--set", "cloud.project=11111111-1111-1111-1111-111111111111")...)
	if r.accounts["setdrift-agent"].Annotations["azure.workload.identity/client-id"] != "00000000-0000-0000-0000-000000000000" {
		t.Errorf("the ServiceAccount's annotations are %v", r.accounts["setdrift-agent"].Annotations)
	}
	if r.agent.Spec.Template.Labels["azure.workload.identity/use"] != "true" {
		t.Error("the pod leaves out the azure.workload.identity/use label")
	}
	// the selector can't change on upgrade, so the label is the pod's alone
	if _, ok := r.agent.Spec.Selector.MatchLabels["azure.workload.identity/use"]; ok {
		t.Error("the label is in the Deployment's selector")
	}
	for _, w := range []string{"--cloud-provider=azure", "--cloud-resource-group=acme-rg", "--cloud-project=11111111-1111-1111-1111-111111111111"} {
		if !contains(r.args(), w) {
			t.Errorf("the agent's arguments leave out %s", w)
		}
	}
	if _, ok := r.env("AWS_EC2_METADATA_DISABLED"); ok {
		t.Error("AWS_EC2_METADATA_DISABLED is set on AKS")
	}
	if len(r.policy.Spec.Egress) != 3 || r.metadataReachable() {
		t.Errorf("the NetworkPolicy has %d egress rules on AKS, want 3 and no metadata", len(r.policy.Spec.Egress))
	}
}

// check that GKE gets the metadata server on 988 and Dataplane V2's 169.254.169.254:80, which on GKE is the metadata server's, not the node's
func TestCloudGCP(t *testing.T) {
	r := renderCloud(t, cloudOn("gcp", "--set", "cloud.project=acme-shop")...)
	if !r.allows("169.254.169.252/32", 988) || !r.allows("169.254.169.254/32", 80) {
		t.Error("the NetworkPolicy leaves out the GKE metadata server")
	}
	for _, w := range []string{"--cloud-provider=gcp", "--cloud-location=us-central1", "--cloud-project=acme-shop"} {
		if !contains(r.args(), w) {
			t.Errorf("the agent's arguments leave out %s", w)
		}
	}
	if len(r.accounts["setdrift-agent"].Annotations) != 0 {
		t.Error("the ServiceAccount has annotations on GKE")
	}
}

// check that the cloud gets its own 443 rule when the destination's doesn't cover public addresses, and cloud.egress.cidrs narrows it
func TestCloudEgress(t *testing.T) {
	narrowed := renderCloud(t, cloudOn("azure", "--set", "networkPolicy.destination.cidrs={203.0.113.10/32}")...)
	if !narrowed.allows("0.0.0.0/0", 443) {
		t.Error("with networkPolicy.destination.cidrs set, the cloud's APIs aren't allowed on 443")
	}
	cidrs := renderCloud(t, cloudOn("azure", "--set", "cloud.egress.cidrs={198.51.100.0/24,2001:db8::/32}")...)
	if !cidrs.allows("198.51.100.0/24", 443) || !cidrs.allows("2001:db8::/32", 443) {
		t.Error("cloud.egress.cidrs aren't allowed on 443")
	}
	dir := renderCloud(t, cloudOn("gcp", "--set", "destination.type=dir")...)
	if !dir.allows("0.0.0.0/0", 443) {
		t.Error("with destination.type dir, the cloud's APIs aren't allowed on 443")
	}
}

// check that with destination.type s3 the upload keeps signing in as it does today, and that static S3 keys with a cloud read on AWS are refused
func TestCloudS3(t *testing.T) {
	s3 := []string{"--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots", "--set", "s3.region=us-east-1"}
	r := renderCloud(t, cloudOn("aws", s3...)...)
	if _, ok := r.env("AWS_EC2_METADATA_DISABLED"); ok {
		t.Error("AWS_EC2_METADATA_DISABLED is set with destination.type s3, whose upload may sign in as the node")
	}
	out, err := helmCloud(t, cloudOn("aws", append(s3, "--set", "s3.credentialsSecret=acme-s3")...)...)
	if err == nil || !strings.Contains(out, "refuses static AWS keys") {
		t.Errorf("static S3 keys with a cloud read on AWS rendered: %v\n%s", err, out)
	}
}

// check that the Guarded install refuses a cloud read until the reader ships, and that its ServiceAccounts never get a cloud identity
func TestCloudSplit(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	split := []string{"--set", "topology=split", "--set-file", "gatekeeper.serviceAccountKeys=" + keys}
	out, err := helmCloud(t, cloudOn("azure", split...)...)
	if err == nil || !strings.Contains(out, "cloud reads in the Guarded install come in the next release") {
		t.Errorf("topology split with cloud.enabled rendered: %v\n%s", err, out)
	}
	// the values left in place with cloud.enabled off give the collector and the gatekeeper nothing
	off := append([]string{"--set", "cloud.provider=azure", "--set", "cloud.azure.clientId=00000000-0000-0000-0000-000000000000"}, split...)
	r := renderCloud(t, off...)
	if len(r.accounts) != 1 {
		t.Fatalf("topology split rendered %d ServiceAccounts, want the collector's alone; the gatekeeper runs with no ServiceAccount token", len(r.accounts))
	}
	if _, ok := r.agent.Spec.Template.Labels["azure.workload.identity/use"]; ok {
		t.Error("the collector's pod has the workload identity label")
	}
	for _, a := range r.args() {
		if strings.HasPrefix(a, "--cloud") {
			t.Errorf("the collector got %s", a)
		}
	}
	gk, _ := helmCloud(t, off...)
	if !strings.Contains(gk, "automountServiceAccountToken: false") || strings.Count(gk, "azure.workload.identity") > 0 {
		t.Error("the gatekeeper's pod mounts a ServiceAccount token or carries a workload identity")
	}
	for name, sa := range r.accounts {
		for k := range sa.Annotations {
			if strings.Contains(k, "role-arn") || strings.Contains(k, "workload.identity") || strings.Contains(k, "iam.gke.io") {
				t.Errorf("ServiceAccount %s got %s", name, k)
			}
		}
	}
}

// check that every value a cloud would refuse, or that would leave the read without what it needs, fails the render with what to set
func TestCloudRefusesBadValues(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no provider", []string{"--set", "cloud.enabled=true", "--set", "cloud.cluster=shop"}, "cloud.provider must be"},
		{"odd provider", []string{"--set", "cloud.enabled=true", "--set", "cloud.provider=oci", "--set", "cloud.cluster=shop"}, "cloud.provider must be"},
		{"no cluster", []string{"--set", "cloud.enabled=true", "--set", "cloud.provider=aws"}, "cloud.cluster is required"},
		{"EKS name", cloudOn("aws", "--set", "cloud.cluster=-shop"), "EKS cluster name"},
		{"EKS name too long", cloudOn("aws", "--set", "cloud.cluster="+strings.Repeat("a", 101)), "EKS cluster name"},
		{"AWS region", cloudOn("aws", "--set", "cloud.location=useast1"), "AWS region"},
		{"AWS project", cloudOn("aws", "--set", "cloud.project=acme-shop"), "for AKS and GKE"},
		{"role ARN", cloudOn("aws", "--set", "cloud.aws.roleArn=arn:aws:iam::1111:role/x"), "IAM role ARN"},
		{"role ARN user", cloudOn("aws", "--set", "cloud.aws.roleArn=arn:aws:iam::111122223333:user/shop"), "IAM role ARN"},
		{"AKS name", cloudOn("azure", "--set", "cloud.cluster=shop_"), "AKS cluster name"},
		{"AKS no group", []string{"--set", "cloud.enabled=true", "--set", "cloud.provider=azure", "--set", "cloud.cluster=shop",
			"--set", "cloud.azure.clientId=00000000-0000-0000-0000-000000000000"}, "cloud.resourceGroup is required"},
		{"AKS group dot", cloudOn("azure", "--set", "cloud.resourceGroup=acme-rg."), "resource group name"},
		{"AKS group long", cloudOn("azure", "--set", "cloud.resourceGroup="+strings.Repeat("a", 91)), "resource group name"},
		{"AKS location", cloudOn("azure", "--set", "cloud.location=East US"), "Azure location"},
		{"AKS subscription", cloudOn("azure", "--set", "cloud.project=acme"), "subscription id"},
		{"AKS no client id", []string{"--set", "cloud.enabled=true", "--set", "cloud.provider=azure", "--set", "cloud.cluster=shop",
			"--set", "cloud.resourceGroup=acme-rg"}, "cloud.azure.clientId is required"},
		{"AKS client id", cloudOn("azure", "--set", "cloud.azure.clientId=shop"), "a GUID"},
		{"GKE name", cloudOn("gcp", "--set", "cloud.cluster=Shop"), "GKE cluster name"},
		{"GKE no location", []string{"--set", "cloud.enabled=true", "--set", "cloud.provider=gcp", "--set", "cloud.cluster=shop"}, "cloud.location is required"},
		{"GKE location", cloudOn("gcp", "--set", "cloud.location=us-central"), "GCP region or zone"},
		{"GKE project", cloudOn("gcp", "--set", "cloud.project=Acme"), "GCP project id"},
		{"GKE group", cloudOn("gcp", "--set", "cloud.resourceGroup=acme-rg"), "is for AKS"},
		{"role on GKE", cloudOn("gcp", "--set", "cloud.aws.roleArn=arn:aws:iam::111122223333:role/shop"), "is for EKS"},
		{"client id on EKS", cloudOn("aws", "--set", "cloud.azure.clientId=00000000-0000-0000-0000-000000000000"), "is for AKS"},
		{"zero timeout", cloudOn("aws", "--set", "cloud.timeout=0s"), "more than zero"},
		{"bad timeout", cloudOn("aws", "--set", "cloud.timeout=a minute"), "more than zero"},
		{"bad CIDR", cloudOn("aws", "--set", "cloud.egress.cidrs={api.example.com}"), "isn't a CIDR"},
		{"annotation twice", cloudOn("aws", "--set", "cloud.aws.roleArn=arn:aws:iam::111122223333:role/shop",
			"--set", "serviceAccount.annotations.eks\\.amazonaws\\.com/role-arn=arn:aws:iam::111122223333:role/acme"), "set it in one place"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := helmCloud(t, c.args...)
			if err == nil || !strings.Contains(out, c.want) {
				t.Errorf("rendered without %q: %v\n%s", c.want, err, out)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
