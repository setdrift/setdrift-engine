// tests reading a target profile, the strict checks that refuse one the target platform cant have, and its copy and hash

package targetprofile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// the golden case's AKS to EKS profile, from the plan, with the registry written as its host
const eksFromAKS = `apiVersion: setdrift.io/v1alpha1
kind: TargetProfile
metadata: {name: eks-prod-from-aks}
target:
  platform: eks
  variant: standard
  region: us-east-1
  account: "123456789012"
  storage:
    general-ssd: {class: gp3, default: true}
    shared-file: {class: efs-sc, default: true}
  ingress: {className: alb}
  registry: 123456789012.dkr.ecr.us-east-1.amazonaws.com
map:
  storageClasses:
    default: gp3
  registries:
    acmeprod.azurecr.io: target
  identities:
    shop/orders: role/shop-orders
  nodePools:
    userpool: shop-ng
objects:
  PersistentVolumeClaim/shop/orders-db:
    set: {spec.storageClassName: io2}
`

// capMap reads the capability map, the tests fail at once without it
func capMap(t *testing.T) *capability.Map {
	t.Helper()
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// check that the plan's profile reads, names EKS as its platform and gets a hash of the file as read
func TestParseValid(t *testing.T) {
	m := capMap(t)
	p, err := Parse([]byte(eksFromAKS), m)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Distribution(m); got != "eks" {
		t.Errorf("platform %q, want eks", got)
	}
	if p.Target.Storage["general-ssd"].Class != "gp3" || p.Map.Identities["shop/orders"] != "role/shop-orders" {
		t.Errorf("target or map misread: %+v %+v", p.Target, p.Map)
	}
	if len(p.Hash) != 64 {
		t.Errorf("hash %q isn't a sha256", p.Hash)
	}
	// the same bytes give the same hash, a changed profile a new one
	q, err := Parse([]byte(strings.Replace(eksFromAKS, "us-east-1\n", "us-west-2\n", 1)), m)
	if err != nil {
		t.Fatal(err)
	}
	if q.Hash == p.Hash {
		t.Error("a changed profile kept its hash")
	}
}

// check that a profile with an alias, a cloud's name in place of the platform's, reads as that platform
func TestParseAlias(t *testing.T) {
	m := capMap(t)
	p, err := Parse([]byte(strings.Replace(eksFromAKS, "platform: eks", "platform: AWS", 1)), m)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Distribution(m); got != "eks" {
		t.Errorf("platform %q, want eks", got)
	}
}

// check that each mistake refuses the profile with a message naming where it is and what's allowed
func TestParseRefused(t *testing.T) {
	m := capMap(t)
	// each case is a change to the plan's profile and what the error must say
	cases := []struct {
		name, from, to, want string
	}{
		{"unknown key", "  variant: standard", "  varient: standard", `unknown key "varient"`},
		{"apiVersion", "setdrift.io/v1alpha1", "setdrift.io/v1", "apiVersion and kind: must be setdrift.io/v1alpha1"},
		{"no name", "{name: eks-prod-from-aks}", "{name: ''}", "metadata.name: must be a Kubernetes name"},
		{"platform", "platform: eks", "platform: openshift", `target.platform: must be aks, eks or gke`},
		{"variant", "variant: standard", "variant: autopilot", `target.variant: EKS comes as auto-mode, standard, not "autopilot"`},
		{"region", "region: us-east-1", "region: US East", `target.region: "US East" isn't a region name`},
		{"account", `account: "123456789012"`, "account: acme-prod", "target.account: must be a 12-digit AWS account ID"},
		{"tier", "general-ssd: {class: gp3, default: true}", "fast: {class: gp3, default: true}", `target.storage.fast: EKS has no storage tier "fast"`},
		{"class name", "{class: gp3, default: true}", "{class: GP3_Fast, default: true}", `target.storage.general-ssd.class: must be a StorageClass name`},
		{"two defaults", "  ingress: {className: alb}", "    hdd: {class: st1, default: true}\n  ingress: {className: alb}", "only one tier can be the default, general-ssd, hdd"},
		{"no default class with a default", "  ingress: {className: alb}", "  noDefaultClass: true\n  ingress: {className: alb}", "target.noDefaultClass: says the target has no default StorageClass, but target.storage.general-ssd says default: true"},
		{"load balancer class", "  ingress: {className: alb}", "  ingress: {className: alb}\n  loadBalancerClass: networking.gke.io/l4-regional-external", "target.loadBalancerClass: must be none or a load balancer class EKS serves"},
		{"load balancer class of another variant", "  ingress: {className: alb}", "  ingress: {className: alb}\n  loadBalancerClass: eks.amazonaws.com/nlb", "target.loadBalancerClass: eks.amazonaws.com/nlb is the auto-mode variant's class, and nothing on a standard cluster serves it. Name service.k8s.aws/nlb"},
		{"ingress class", "{className: alb}", "{className: ALB}", "target.ingress.className: must be an IngressClass name"},
		{"registry cloud", "registry: 123456789012.dkr.ecr.us-east-1.amazonaws.com", "registry: acmeprod.azurecr.io", "target.registry: acmeprod.azurecr.io isn't AWS's registry"},
		{"map class", "default: gp3", "default: Fast Disk", `map.storageClasses.default: must be a StorageClass name or keep`},
		{"map registry", "acmeprod.azurecr.io: target", "acmeprod.azurecr.io: the-new-one!", "map.registries.acmeprod.azurecr.io: must be a registry host, target or keep"},
		{"map registry cloud", "acmeprod.azurecr.io: target", "acmeprod.azurecr.io: acmenew.azurecr.io", "map.registries.acmeprod.azurecr.io: acmenew.azurecr.io isn't AWS's registry"},
		{"map registry target", "  registry: 123456789012.dkr.ecr.us-east-1.amazonaws.com\n", "", "map.registries.acmeprod.azurecr.io: says target, but target.registry names no registry"},
		{"role without account", `  account: "123456789012"` + "\n", "", "map.identities.shop/orders: role/shop-orders needs target.account for its ARN"},
		{"identity key", "shop/orders: role/shop-orders", "orders: role/shop-orders", "map.identities.orders: must name a ServiceAccount as namespace/name"},
		{"identity shape", "shop/orders: role/shop-orders", "shop/orders: shop-orders", "map.identities.shop/orders: must be an IAM role"},
		{"pool name", "userpool: shop-ng", "user pool: shop-ng", `map.nodePools.user pool: "user pool" isn't a node pool name`},
		{"pool target", "userpool: shop-ng", "userpool: shop ng", `map.nodePools.userpool: must be a node pool name, not "shop ng"`},
		{"object key", "PersistentVolumeClaim/shop/orders-db:", "orders-db:", "objects.orders-db: must name one object as Kind/namespace/name"},
		{"object empty", "    set: {spec.storageClassName: io2}", "    set: {}", "has neither set nor keep"},
		{"object path", "set: {spec.storageClassName: io2}", "set: {spec..storageClassName: io2}", `"spec..storageClassName" isn't a dotted path`},
		{"set and keep", "set: {spec.storageClassName: io2}", "set: {spec.storageClassName: io2}\n    keep: [spec.storageClassName]", "spec.storageClassName is both set and kept"},
		{"ranges choice", "  ingress: {className: alb}", "  ingress: {className: alb}\n  network: {ranges: copy}", `target.network.ranges: must be keep or assign, not "copy"`},
		{"pod range on EKS", "  ingress: {className: alb}", "  ingress: {className: alb}\n  network: {pods: 10.244.0.0/16}", "target.network.pods: EKS pods take addresses from the node network"},
		{"service range size", "  ingress: {className: alb}", "  ingress: {className: alb}\n  network: {services: 10.0.0.0/8}", "target.network.services: 10.0.0.0/8 is larger than a /12"},
		{"secret", "set: {spec.storageClassName: io2}", "set: {data.password: hunter2-Xk9vQ2mPz7}", "looks like a secret value"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := strings.Replace(eksFromAKS, c.from, c.to, 1)
			// checking the case changed the profile, so a typo in the case cant pass as refused
			if b == eksFromAKS {
				t.Fatalf("%q isn't in the profile", c.from)
			}
			_, err := Parse([]byte(b), m)
			if err == nil {
				t.Fatalf("read, want refused with %q", c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q\nwant it to say %q", err, c.want)
			}
		})
	}
}

// check that a load balancer class the profile's variant serves, or none, is read as the class the translation writes
func TestParseLoadBalancerClass(t *testing.T) {
	m := capMap(t)
	for _, cls := range []string{"none", "service.k8s.aws/nlb"} {
		p, err := Parse([]byte(strings.Replace(eksFromAKS, "  ingress: {className: alb}", "  ingress: {className: alb}\n  loadBalancerClass: "+cls, 1)), m)
		if err != nil {
			t.Fatalf("%s: %v", cls, err)
		}
		if p.Target.LoadBalancerClass != cls {
			t.Errorf("%s: read as %q", cls, p.Target.LoadBalancerClass)
		}
	}
}

// check that the profile of a GKE export with Config Sync loads, the commit Config Sync synced its Services from isnt taken for a secret
// testdata/gke-config-sync.yaml is the profile target-profile wrote of the 2026-12-25 export, with the names replaced
// a token that isnt a commit, in upper case or one digit short, or one without Config Sync's annotations beside it, is still refused
func TestConfigSyncTokenProfile(t *testing.T) {
	m := capMap(t)
	b, err := os.ReadFile("testdata/gke-config-sync.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const commit = "4f1c2a9e7b3d5c8a0e6f2b4d9c1a7e3f5b8d0c2a"
	if _, err := Parse([]byte(strings.ReplaceAll(string(b), "COMMIT", commit)), m); err != nil {
		t.Fatalf("refused: %v", err)
	}
	for _, to := range []string{strings.ToUpper(commit), commit[:39], "hunter2-Xk9vQ2mPz7"} {
		_, err := Parse([]byte(strings.ReplaceAll(string(b), "COMMIT", to)), m)
		if err == nil || !strings.Contains(err.Error(), "configmanagement.gke.io/token: looks like a secret value") {
			t.Errorf("token %q: error %v, want it refused as a secret value", to, err)
		}
	}
	// a commit without Config Sync's resource ID beside it is refused too, a GitHub token can be 40 lower-case hex digits
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "COMMIT", commit), "\n") {
		if !strings.Contains(l, "configsync.gke.io/resource-id") {
			lines = append(lines, l)
		}
	}
	if _, err := Parse([]byte(strings.Join(lines, "\n")), m); err == nil || !strings.Contains(err.Error(), "configmanagement.gke.io/token: looks like a secret value") {
		t.Errorf("without the resource ID: error %v, want it refused as a secret value", err)
	}
}

// check that every problem is listed in one error, so the user fixes them all in one go
func TestParseListsAll(t *testing.T) {
	m := capMap(t)
	b := strings.NewReplacer("variant: standard", "variant: autopilot", "region: us-east-1", "region: US", "shop/orders: role", "orders: role").Replace(eksFromAKS)
	_, err := Parse([]byte(b), m)
	if err == nil || !strings.HasPrefix(err.Error(), "3 problems:") {
		t.Fatalf("error %v, want 3 problems listed", err)
	}
}

// check that Load names the file in its error and Copy writes the file exactly as read
func TestLoadAndCopy(t *testing.T) {
	m := capMap(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "eks.yaml")
	if err := os.WriteFile(path, []byte(eksFromAKS), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(path, m)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := p.Copy(out); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(out, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != eksFromAKS {
		t.Error("the copy isn't the file as read")
	}
	// a missing file is named in the error
	if _, err := Load(filepath.Join(dir, "missing.yaml"), m); err == nil || !strings.Contains(err.Error(), "missing.yaml") {
		t.Errorf("error %v, want it to name the file", err)
	}
}

// check that a profile that doesnt parse is refused without its content, since yaml's message can quote a value
func TestParseErrorHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	// a complex key, and a key holding the words of an unknown key error
	for _, in := range []string{"? {" + v + ": x}\n: y\n", "objects:\n  'unknown field \"" + v + "': 5\n"} {
		// invoking Parse, its defined in targetprofile.go
		_, err := Parse([]byte(in), capMap(t))
		if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), "isn't readable YAML") {
			t.Errorf("%q: got %v, want the profile refused without its content", in, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
