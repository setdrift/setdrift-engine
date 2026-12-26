// tests the chart's NetworkPolicies take networkPolicy.extraEgress in both topologies: the single agent's policy, and with topology split
// the gatekeeper's, while the collector's stays at the API server and the gatekeeper

package agent

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"
)

// extraEgress is one rule to an in-cluster MinIO, the kind of address the default policy leaves out
const extraEgress = `[{"to":[{"ipBlock":{"cidr":"10.1.2.3/32"}}],"ports":[{"port":9000,"protocol":"TCP"}]}]`

// renderPolicies renders the chart with extraEgress set and gives back its NetworkPolicies by name, skipping the test without helm
func renderPolicies(t *testing.T, args ...string) map[string]networkingv1.NetworkPolicy {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	base := []string{"template", "setdrift-agent", "../../charts/setdrift-agent", "--namespace", "setdrift",
		"--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com", "--set", "rbac.renderedGroupsOnly=true",
		"--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}", "--set-json", "networkPolicy.extraEgress=" + extraEgress}
	out, err := exec.Command("helm", append(base, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	policies := map[string]networkingv1.NetworkPolicy{}
	for _, doc := range bytes.Split(out, []byte("\n---")) {
		var meta struct{ Kind string }
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatal(err)
		}
		if meta.Kind != "NetworkPolicy" {
			continue
		}
		var np networkingv1.NetworkPolicy
		if err := yaml.Unmarshal(doc, &np); err != nil {
			t.Fatal(err)
		}
		policies[np.Name] = np
	}
	return policies
}

// hasExtra reports whether a policy allows the extraEgress rule's address and port
func hasExtra(np networkingv1.NetworkPolicy) bool {
	for _, r := range np.Spec.Egress {
		for _, to := range r.To {
			if to.IPBlock != nil && to.IPBlock.CIDR == "10.1.2.3/32" && len(r.Ports) == 1 && r.Ports[0].Port.IntValue() == 9000 {
				return true
			}
		}
	}
	return false
}

// check that the single agent's policy takes extraEgress
func TestExtraEgressSingle(t *testing.T) {
	policies := renderPolicies(t)
	np, ok := policies["setdrift-agent"]
	if !ok {
		t.Fatal("the chart rendered no setdrift-agent NetworkPolicy")
	}
	if !hasExtra(np) {
		t.Fatal("the agent's NetworkPolicy leaves out networkPolicy.extraEgress")
	}
}

// check that with topology split the gatekeeper's policy takes extraEgress and the collector's doesn't
func TestExtraEgressSplit(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	policies := renderPolicies(t, "--set", "topology=split", "--set-file", "gatekeeper.serviceAccountKeys="+keys)
	gk, ok := policies["setdrift-agent-gatekeeper"]
	if !ok {
		t.Fatal("the chart rendered no gatekeeper NetworkPolicy")
	}
	if !hasExtra(gk) {
		t.Fatal("the gatekeeper's NetworkPolicy leaves out networkPolicy.extraEgress")
	}
	collector, ok := policies["setdrift-agent"]
	if !ok {
		t.Fatal("the chart rendered no collector NetworkPolicy")
	}
	if hasExtra(collector) || len(collector.Spec.Egress) != 2 {
		t.Fatalf("the collector's NetworkPolicy has %d egress rules, want only the API server and the gatekeeper", len(collector.Spec.Egress))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
