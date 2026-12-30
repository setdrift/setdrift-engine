// tests reading a load balancer Service's exposure from the AWS Load Balancer Controller's type and the legacy AWS key

package capability

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// lbcType is EKS's type annotation, the one that hands a Service to the AWS Load Balancer Controller
const lbcType = "service.beta.kubernetes.io/aws-load-balancer-type"

// check that a Service the AWS Load Balancer Controller takes by its type reads internal unless its scheme says internet-facing, and that the legacy AWS key matches only as written
func TestServiceExposureAWS(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// each case is a Service's class and annotations and the exposure it must read, empty for a decision
	cases := []struct {
		name string
		cls  string
		ann  map[string]string
		want string
	}{
		{"type external", "", map[string]string{lbcType: "external"}, "internal"},
		{"type nlb-ip", "", map[string]string{lbcType: "nlb-ip"}, "internal"},
		{"type external internet-facing", "", map[string]string{lbcType: "external", "service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing"}, "external"},
		{"type nlb", "", map[string]string{lbcType: "nlb"}, "external"},
		{"legacy false", "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "false"}, "external"},
		{"legacy False", "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "False"}, ""},
		{"legacy True", "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "True"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, by := m.ServiceExposure(c.cls, c.ann, platform.EKS); got != c.want {
				t.Errorf("got %q by %s, want %q", got, by, c.want)
			}
		})
	}
}

// check that a Service the rules don't positively know as public never reads public, a key of the cloud's load balancer family SetDrift doesn't know, a class it doesn't know, or another cloud's key saying external
// and that a known setting, like a health check, leaves the cloud's default alone
func TestServiceExposureFailSafe(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		from platform.Distribution
		cls  string
		ann  map[string]string
		want string
	}{
		{"EKS unknown family key", platform.EKS, "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-private-ipv4-addresses": "10.0.0.5"}, ""},
		{"EKS nlb with unknown family key", platform.EKS, "", map[string]string{lbcType: "nlb", "service.beta.kubernetes.io/aws-load-balancer-subnets": "subnet-a"}, ""},
		{"EKS unknown type", platform.EKS, "", map[string]string{lbcType: "External"}, ""},
		{"EKS health check", platform.EKS, "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-healthcheck-path": "/healthz"}, "external"},
		{"EKS cross-zone", platform.EKS, "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-cross-zone-load-balancing-enabled": "true"}, "external"},
		{"EKS type external, GKE external", platform.EKS, "", map[string]string{lbcType: "external", "networking.gke.io/load-balancer-type": "External"}, "internal"},
		{"EKS unknown class", platform.EKS, "example.com/metal-lb", nil, ""},
		{"AKS internal subnet alone", platform.AKS, "", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal-subnet": "apps"}, ""},
		{"AKS idle timeout", platform.AKS, "", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout": "10"}, "external"},
		{"GKE internal subnet alone", platform.GKE, "", map[string]string{"networking.gke.io/internal-load-balancer-subnet": "apps"}, ""},
		{"GKE l4-rbs", platform.GKE, "", map[string]string{"cloud.google.com/l4-rbs": "enabled"}, "external"},
		{"no platform, unknown class", platform.Unknown, "example.com/metal-lb", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, by := m.ServiceExposure(c.cls, c.ann, c.from); got != c.want {
				t.Errorf("got %q by %s, want %q", got, by, c.want)
			}
		})
	}
}

// check that a class's external default counts only on its own cloud, or with no platform to go by, and that another cloud's internal class stays internal
func TestClassExposureByCloud(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		from platform.Distribution
		cls  string
		want string
	}{
		{"GKE external class on EKS", platform.EKS, "networking.gke.io/l4-regional-external", ""},
		{"GKE external class on AKS", platform.AKS, "networking.gke.io/l4-regional-external", ""},
		{"GKE external legacy class on AKS", platform.AKS, "networking.gke.io/l4-regional-external-legacy", ""},
		{"GKE external class on GKE", platform.GKE, "networking.gke.io/l4-regional-external", "external"},
		{"GKE external class with no platform", platform.Unknown, "networking.gke.io/l4-regional-external", ""},
		{"GKE internal class with no platform", platform.Unknown, "networking.gke.io/l4-regional-internal", "internal"},
		{"GKE internal class on EKS", platform.EKS, "networking.gke.io/l4-regional-internal", "internal"},
		{"EKS controller class on GKE", platform.GKE, "service.k8s.aws/nlb", "internal"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, by := m.ServiceExposure(c.cls, nil, c.from); got != c.want {
				t.Errorf("got %q by %s, want %q", got, by, c.want)
			}
		})
	}
}

// check that a class goes before every annotation, only its controller decides: EKS's classes read EKS's own keys, a GKE class takes its default whatever the annotations say, and a class SetDrift doesn't know is a decision
func TestClassGoesFirst(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	scheme, legacy, gkeType := "service.beta.kubernetes.io/aws-load-balancer-scheme", "service.beta.kubernetes.io/aws-load-balancer-internal", "networking.gke.io/load-balancer-type"
	cases := []struct {
		name string
		from platform.Distribution
		cls  string
		ann  map[string]string
		want string
	}{
		{"GKE internal class, External annotation", platform.GKE, "networking.gke.io/l4-regional-internal", map[string]string{gkeType: "External"}, "internal"},
		{"GKE internal class, older External annotation", platform.GKE, "networking.gke.io/l4-regional-internal", map[string]string{"cloud.google.com/load-balancer-type": "External"}, "internal"},
		{"GKE external class, Internal annotation", platform.GKE, "networking.gke.io/l4-regional-external", map[string]string{gkeType: "Internal"}, "external"},
		{"GKE internal class from EKS, scheme internet-facing", platform.EKS, "networking.gke.io/l4-regional-internal", map[string]string{scheme: "internet-facing"}, "internal"},
		{"EKS class, scheme internet-facing", platform.EKS, "service.k8s.aws/nlb", map[string]string{scheme: "internet-facing"}, "external"},
		{"Auto Mode class, scheme internet-facing", platform.EKS, "eks.amazonaws.com/nlb", map[string]string{scheme: "internet-facing"}, "external"},
		{"EKS class, legacy internal true", platform.EKS, "service.k8s.aws/nlb", map[string]string{legacy: "true"}, "internal"},
		{"EKS class, GKE External", platform.EKS, "service.k8s.aws/nlb", map[string]string{gkeType: "External"}, "internal"},
		{"EKS class, legacy internal false", platform.EKS, "service.k8s.aws/nlb", map[string]string{legacy: "false"}, "external"},
		{"Auto Mode class, legacy internal false", platform.EKS, "eks.amazonaws.com/nlb", map[string]string{legacy: "false"}, "internal"},
		{"Auto Mode class, legacy internal false, scheme internet-facing", platform.EKS, "eks.amazonaws.com/nlb", map[string]string{legacy: "false", scheme: "internet-facing"}, "external"},
		{"EKS class, scheme and legacy disagree", platform.EKS, "service.k8s.aws/nlb", map[string]string{scheme: "internet-facing", legacy: "true"}, ""},
		{"EKS class from AKS, scheme internet-facing", platform.AKS, "service.k8s.aws/nlb", map[string]string{scheme: "internet-facing"}, ""},
		{"unknown class, scheme internet-facing", platform.EKS, "example.com/metal-lb", map[string]string{scheme: "internet-facing"}, ""},
		{"unknown class, Azure internal false", platform.AKS, "example.com/metal-lb", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "false"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, by := m.ServiceExposure(c.cls, c.ann, c.from); got != c.want {
				t.Errorf("got %q by %s, want %q", got, by, c.want)
			}
		})
	}
}

// check that with no source platform an external reading, from any cloud's key or class, is a decision, and an internal one still counts
func TestUnknownSourceExternal(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		cls  string
		ann  map[string]string
		want string
	}{
		{"GKE External", "", map[string]string{"networking.gke.io/load-balancer-type": "External"}, ""},
		{"AWS internet-facing", "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing"}, ""},
		{"Azure internal false", "", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "false"}, ""},
		{"GKE external class", "networking.gke.io/l4-regional-external", nil, ""},
		{"Azure internal true", "", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "true"}, "internal"},
		{"AWS internal", "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internal"}, "internal"},
		{"EKS class", "service.k8s.aws/nlb", nil, "internal"},
		{"nothing", "", nil, "internal"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, by := m.ServiceExposure(c.cls, c.ann, platform.Unknown); got != c.want {
				t.Errorf("got %q by %s, want %q", got, by, c.want)
			}
		})
	}
}

// check that the AWS scheme matches only as written, the Load Balancer Controller errors on any other spelling, so a case variant is a decision
// a live Service naming no class was built by the legacy provider, which doesn't read the scheme, so internal alone is public there
func TestAWSSchemeExact(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for v, want := range map[string]string{"internet-facing": "external", "internal": "internal", "Internet-Facing": "", "Internal": "", "INTERNAL": ""} {
		for _, cls := range []string{"", "service.k8s.aws/nlb"} {
			want := want
			if cls == "" && v == "internal" {
				want = "external"
			}
			if got, by := m.ServiceExposure(cls, map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": v}, platform.EKS); got != want {
				t.Errorf("scheme %q, class %q: got %q by %s, want %q", v, cls, got, by, want)
			}
		}
	}
}

// check that every decision says its real reason, a value SetDrift doesn't know, keys that disagree, a class it doesn't know, another cloud's class, the Load Balancer Controller's webhook, or an unknown source's external reading
func TestExposureWhy(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	scheme, legacy := "service.beta.kubernetes.io/aws-load-balancer-scheme", "service.beta.kubernetes.io/aws-load-balancer-internal"
	cases := []struct {
		name  string
		from  platform.Distribution
		cls   string
		ann   map[string]string
		comps Components
		want  string
	}{
		{"unknown value", platform.EKS, "", map[string]string{scheme: "public"}, Components{Known: true}, `Its annotation ` + scheme + ` is "public", a value SetDrift doesn't know`},
		{"wrong case on an exact key", platform.EKS, "", map[string]string{scheme: "Internet-Facing"}, Components{Known: true}, `Its annotation ` + scheme + ` is "Internet-Facing", which differs from "internet-facing" only in case. EKS reads the value only as written`},
		{"wrong case on Azure", platform.AKS, "", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "True"}, Components{Known: true}, `differs from "true" only in case. AKS reads the value only as written`},
		{"wrong case on GKE", platform.GKE, "", map[string]string{"networking.gke.io/load-balancer-type": "INTERNAL"}, Components{Known: true}, `differs from "Internal" only in case. GKE reads the value only as written`},
		{"held subnets", platform.EKS, "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-subnets": "a"}, Components{Known: true}, "It carries service.beta.kubernetes.io/aws-load-balancer-subnets, which picks the subnets the load balancer goes in, public or private ones, so SetDrift won't guess its exposure"},
		{"held private addresses", platform.EKS, "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-private-ipv4-addresses": "10.0.0.5"}, Components{Known: true}, "which picks the private addresses of an internal load balancer"},
		{"held Azure subnet", platform.AKS, "", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal-subnet": "apps"}, Components{Known: true}, "which picks the subnet of an internal load balancer"},
		{"held GKE internal key", platform.GKE, "", map[string]string{"networking.gke.io/internal-load-balancer-allow-global-access": "true"}, Components{Known: true}, "which sets up an internal load balancer, like its subnet or global access"},
		{"Auto Mode listed", platform.EKS, "", nil, Components{Known: true, Names: []string{"eks-auto-mode-load-balancing"}}, "The source runs EKS Auto Mode, and its docs don't say how it sets a Service's class. With eks.amazonaws.com/nlb it reads differently"},
		{"empty value", platform.AKS, "", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": ""}, Components{Known: true}, "is empty, a value SetDrift doesn't know"},
		{"keys disagree", platform.EKS, "", map[string]string{scheme: "internet-facing", legacy: "true"}, Components{Known: true}, "Its annotations " + scheme + " and " + legacy + " disagree"},
		{"keys disagree on a class", platform.EKS, "service.k8s.aws/nlb", map[string]string{scheme: "internal", legacy: "false"}, Components{Known: true}, "disagree"},
		{"unknown class", platform.EKS, "example.com/metal-lb", nil, Components{Known: true}, "Its load balancer class example.com/metal-lb is one SetDrift doesn't know"},
		{"another cloud's class", platform.EKS, "networking.gke.io/l4-regional-external", nil, Components{Known: true}, "is GKE's, and only GKE's controller builds it public"},
		{"unknown type", platform.EKS, "", map[string]string{lbcType: "alb"}, Components{Known: true}, "a load balancer type SetDrift doesn't know"},
		{"unknown family key", platform.EKS, "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-zz-new": "a"}, Components{Known: true}, "It carries service.beta.kubernetes.io/aws-load-balancer-zz-new, a load balancer annotation SetDrift doesn't know"},
		{"webhook, components unknown", platform.EKS, "", nil, Components{}, "The export didn't read the whole cluster, so SetDrift can't tell if the AWS Load Balancer Controller runs there"},
		{"unknown source key", platform.Unknown, "", map[string]string{"networking.gke.io/load-balancer-type": "External"}, Components{}, "The export doesn't say which cloud it came from"},
		{"unknown source class", platform.Unknown, "networking.gke.io/l4-regional-external", nil, Components{}, "The export doesn't say which cloud it came from"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x, _, why := m.SourceExposure(c.cls, c.ann, c.from, c.comps)
			if x != "" || !strings.Contains(why, c.want) {
				t.Errorf("got %q, why %q, want a decision saying %q", x, why, c.want)
			}
			if strings.Contains(why, ": ") {
				t.Errorf("why has a colon: %q", why)
			}
		})
	}
	// a reading with an exposure has no reason
	if x, _, why := m.SourceExposure("", map[string]string{scheme: "internal"}, platform.EKS, Components{}); x != "internal" || why != "" {
		t.Errorf("internal scheme: %q, why %q", x, why)
	}
}

// check that the settings added from each cloud's annotation docs keep the cloud's default, and the keys that only go with an internal load balancer or pick its subnets stay decisions
func TestServiceExposureSettings(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	a, z := "service.beta.kubernetes.io/aws-load-balancer-", "service.beta.kubernetes.io/azure-load-balancer-"
	cases := []struct {
		name string
		from platform.Distribution
		ann  map[string]string
		want string
	}{
		{"EKS security groups", platform.EKS, map[string]string{a + "security-groups": "sg-1"}, "external"},
		{"EKS ip address type", platform.EKS, map[string]string{a + "ip-address-type": "dualstack"}, "external"},
		{"EKS QUIC prefix", platform.EKS, map[string]string{a + "quic-enabled-ports": "443"}, "external"},
		{"EKS nlb with EIPs", platform.EKS, map[string]string{lbcType: "nlb", a + "eip-allocations": "eipalloc-1"}, "external"},
		{"EKS subnets", platform.EKS, map[string]string{a + "subnets": "subnet-a"}, ""},
		{"EKS private addresses", platform.EKS, map[string]string{a + "private-ipv4-addresses": "10.0.0.5"}, ""},
		{"AKS IPv4", platform.AKS, map[string]string{z + "ipv4": "203.0.113.10"}, "external"},
		{"AKS configurations", platform.AKS, map[string]string{z + "configurations": "lb-a"}, "external"},
		{"AKS HA ports", platform.AKS, map[string]string{z + "enable-high-availability-ports": "true"}, ""},
		{"GKE IP addresses", platform.GKE, map[string]string{"networking.gke.io/load-balancer-ip-addresses": "ip-a"}, "external"},
		{"GKE subnet", platform.GKE, map[string]string{"networking.gke.io/load-balancer-subnet": "apps"}, "external"},
		{"GKE global access", platform.GKE, map[string]string{"networking.gke.io/internal-load-balancer-allow-global-access": "true"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, by := m.ServiceExposure("", c.ann, c.from); got != c.want {
				t.Errorf("got %q by %s, want %q", got, by, c.want)
			}
		})
	}
}

// check that a family key SetDrift doesn't know, or holds out, whose name looks like a secret shows as its stand-in in what the reading went by and why
func TestServiceExposureHidesKey(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// a random-looking, made-up key, in EKS's family and in GKE's held internal-load-balancer- family
	tok := "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
	cases := []struct {
		name string
		from platform.Distribution
		key  string
	}{
		{"unknown", platform.EKS, "service.beta.kubernetes.io/aws-load-balancer-" + tok},
		{"held", platform.GKE, "networking.gke.io/internal-load-balancer-" + tok},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x, by, why := m.SourceExposure("", map[string]string{c.key: "x"}, c.from, Components{})
			if x != "" || !strings.Contains(by, "redacted-key") || !strings.Contains(why, "redacted-key") || strings.Contains(by+why, tok) {
				t.Errorf("got %q by %s, why %s", x, by, why)
			}
		})
	}
}

// check that no cloud's settings match a key that only goes with an internal load balancer, so carrying one never leaves the public default standing
func TestInternalKeysNeverSettings(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{
		"service.beta.kubernetes.io/aws-load-balancer-private-ipv4-addresses",
		"service.beta.kubernetes.io/azure-load-balancer-internal-subnet",
		"service.beta.kubernetes.io/azure-load-balancer-enable-high-availability-ports",
		"networking.gke.io/internal-load-balancer-subnet",
		"networking.gke.io/internal-load-balancer-allow-global-access",
		"networking.gke.io/internal-load-balancer-zz-new",
		"networking.gke.io/allow-global-access",
	}
	for _, p := range m.Platforms {
		for _, k := range keys {
			if p.Translate.LoadBalancer.isSetting(k) {
				t.Errorf("%s's settings match %s", p.Name, k)
			}
		}
	}
}

// check that a Service taking EKS's public default is a decision when the components aren't known, and public in a snapshot with the AWS Load Balancer Controller, whose webhook gives a class only on create
// with the components known and no controller, the in-tree default stands, a scheme still decides, and other clouds have no such webhook
func TestServiceExposureClassMutator(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	none, lbc, unknown := Components{Known: true}, Components{Known: true, Names: []string{"aws-load-balancer-controller"}}, Components{}
	scheme := "service.beta.kubernetes.io/aws-load-balancer-scheme"
	cases := []struct {
		name  string
		from  platform.Distribution
		ann   map[string]string
		comps Components
		want  string
	}{
		{"EKS no annotations, controller listed", platform.EKS, nil, lbc, "external"},
		{"EKS no annotations, components unknown", platform.EKS, nil, unknown, ""},
		{"EKS no annotations, no controller", platform.EKS, nil, none, "external"},
		{"EKS type nlb, controller listed", platform.EKS, map[string]string{lbcType: "nlb"}, lbc, "external"},
		{"EKS type nlb, components unknown", platform.EKS, map[string]string{lbcType: "nlb"}, unknown, ""},
		{"EKS type nlb, no controller", platform.EKS, map[string]string{lbcType: "nlb"}, none, "external"},
		{"EKS health check, components unknown", platform.EKS, map[string]string{"service.beta.kubernetes.io/aws-load-balancer-healthcheck-path": "/healthz"}, unknown, ""},
		{"EKS internet-facing, controller listed", platform.EKS, map[string]string{scheme: "internet-facing"}, lbc, "external"},
		{"EKS internal, components unknown", platform.EKS, map[string]string{scheme: "internal"}, unknown, "internal"},
		{"AKS no annotations, components unknown", platform.AKS, nil, unknown, "external"},
		{"GKE no annotations, components unknown", platform.GKE, nil, unknown, "external"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, by, _ := m.SourceExposure("", c.ann, c.from, c.comps); got != c.want {
				t.Errorf("got %q by %s, want %q", got, by, c.want)
			}
		})
	}
}

// check that OwnExposure reads as GKE's controller does, the first key set, the current before the older, only Internal or internal as internal and any other value as external, another cloud's keys counting for nothing
func TestOwnExposure(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	lb := &m.For(platform.GKE).Translate.LoadBalancer
	cases := []struct {
		name string
		ann  map[string]string
		want string
	}{
		{"none", nil, "external"},
		{"AWS scheme internal", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internal"}, "external"},
		{"Azure internal", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "true"}, "external"},
		{"Internal and older External", map[string]string{"networking.gke.io/load-balancer-type": "Internal", "cloud.google.com/load-balancer-type": "External"}, "internal"},
		{"External and older Internal", map[string]string{"networking.gke.io/load-balancer-type": "External", "cloud.google.com/load-balancer-type": "Internal"}, "external"},
		{"unknown value and older Internal", map[string]string{"networking.gke.io/load-balancer-type": "Regional", "cloud.google.com/load-balancer-type": "Internal"}, "external"},
		{"older Internal", map[string]string{"cloud.google.com/load-balancer-type": "Internal"}, "internal"},
		{"older internal", map[string]string{"cloud.google.com/load-balancer-type": "internal"}, "internal"},
		{"INTERNAL", map[string]string{"networking.gke.io/load-balancer-type": "INTERNAL"}, "external"},
		{"External", map[string]string{"networking.gke.io/load-balancer-type": "External"}, "external"},
		{"unknown value", map[string]string{"networking.gke.io/load-balancer-type": "Regional"}, "external"},
		{"empty", map[string]string{"networking.gke.io/load-balancer-type": ""}, "external"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := lb.OwnExposure(c.ann); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// check that every load balancer class a feature row serves has an exposure in its platform's rules, so no class the profile or diff knows falls to a guess
func TestEveryClassHasExposure(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range m.Features {
		for _, c := range f.LoadBalancerClasses {
			p := m.For(platform.Distribution(f.Platform))
			if p == nil {
				t.Errorf("%s's class %s has no platform", f.Name, c)
				continue
			}
			if _, ok := p.Translate.LoadBalancer.ClassDefaults[c]; !ok {
				t.Errorf("%s's class %s has no exposure in %s's classDefaults", f.Name, c, p.Name)
			}
		}
	}
}

// check that a Service whose type hands it to the AWS Load Balancer Controller, on a source known not to run it, is a decision even when its scheme says internet-facing, since nothing built its load balancer there
func TestTypeControllerNotRunning(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	ann := map[string]string{lbcType: "external", "service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing"}
	if x, _, why := m.SourceExposure("", ann, platform.EKS, Components{Known: true}); x != "" || !strings.Contains(why, "nothing built its load balancer") {
		t.Errorf("no controller: got %q, why %q, want a decision", x, why)
	}
	if x, _, _ := m.SourceExposure("", ann, platform.EKS, Components{Known: true, Names: []string{"aws-load-balancer-controller"}}); x != "external" {
		t.Errorf("controller listed: got %q, want external", x)
	}
	// a live Service is read as it runs, whatever ran
	if x, _ := m.ServiceExposure("", ann, platform.EKS); x != "external" {
		t.Errorf("live: got %q, want external", x)
	}
}

// check that a written Service naming no class reads internal on EKS only when every controller that may serve it builds it internal, the legacy provider reading only aws-load-balancer-internal
func TestWrittenExposureEKS(t *testing.T) {
	t.Parallel()
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	const scheme, legacy = "service.beta.kubernetes.io/aws-load-balancer-scheme", "service.beta.kubernetes.io/aws-load-balancer-internal"
	cases := []struct {
		name string
		cls  string
		ann  map[string]string
		want string
	}{
		{"the scheme alone, public on the legacy provider", "", map[string]string{scheme: "internal"}, ""},
		{"both keys", "", map[string]string{scheme: "internal", legacy: "true"}, "internal"},
		{"public everywhere", "", map[string]string{scheme: "internet-facing"}, "external"},
		{"type nlb with the legacy key false", "", map[string]string{lbcType: "nlb", scheme: "internal", legacy: "false"}, ""},
		{"type external, the controller's", "", map[string]string{lbcType: "external"}, "internal"},
		{"type external with the scheme public", "", map[string]string{lbcType: "external", scheme: "internet-facing"}, "external"},
		{"Auto Mode's class", "eks.amazonaws.com/nlb", map[string]string{scheme: "internal"}, "internal"},
		{"a class SetDrift doesn't know", "acme.com/public-lb", nil, ""},
	}
	for _, c := range cases {
		if got, by := m.WrittenExposure(c.cls, c.ann, platform.EKS); got != c.want {
			t.Errorf("%s: %q (%s), want %q", c.name, got, by, c.want)
		}
	}
	// a public default with a family key SetDrift doesn't know is never taken, the key may change what the provider builds
	if got, by := m.WrittenExposure("", map[string]string{"service.beta.kubernetes.io/azure-load-balancer-zz-new-spelling": "x"}, platform.AKS); got != "" {
		t.Errorf("an unknown AKS key: %q (%s), want it unread", got, by)
	}
	if got := m.GatewayExposure("gke-l7-rilb", platform.GKE); got != "internal" {
		t.Errorf("gke-l7-rilb: %q", got)
	}
	if got := m.GatewayExposure("gke-l7-rilb", platform.EKS); got != "" {
		t.Errorf("gke-l7-rilb on EKS: %q", got)
	}
}

// check that a Service naming no class is read by what the source's own cloud provider builds when no class mutator may run there
// the legacy AWS provider reads only aws-load-balancer-internal, and no provider reads another cloud's key, with the components unknown the secure reading stands
func TestSourceExposureProvider(t *testing.T) {
	t.Parallel()
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	const scheme, legacy, gkeType, azInternal = "service.beta.kubernetes.io/aws-load-balancer-scheme", "service.beta.kubernetes.io/aws-load-balancer-internal", "networking.gke.io/load-balancer-type", "service.beta.kubernetes.io/azure-load-balancer-internal"
	none, lbc, auto, unknown := Components{Known: true}, Components{Known: true, Names: []string{"aws-load-balancer-controller"}}, Components{Known: true, Names: []string{"eks-auto-mode-load-balancing"}}, Components{}
	cases := []struct {
		name  string
		from  platform.Distribution
		ann   map[string]string
		comps Components
		want  string
	}{
		{"EKS scheme internal, no controller", platform.EKS, map[string]string{scheme: "internal"}, none, "external"},
		{"EKS scheme internal and legacy true, no controller", platform.EKS, map[string]string{scheme: "internal", legacy: "true"}, none, "internal"},
		{"EKS legacy true, no controller", platform.EKS, map[string]string{legacy: "true"}, none, "internal"},
		{"EKS scheme internal, controller listed", platform.EKS, map[string]string{scheme: "internal"}, lbc, "external"},
		{"EKS scheme internal, Auto Mode listed", platform.EKS, map[string]string{scheme: "internal"}, auto, ""},
		{"EKS scheme internal, components unknown", platform.EKS, map[string]string{scheme: "internal"}, unknown, "internal"},
		{"EKS type external, scheme internal, no controller", platform.EKS, map[string]string{lbcType: "external", scheme: "internal"}, none, "internal"},
		{"EKS GKE Internal, no controller", platform.EKS, map[string]string{gkeType: "Internal"}, none, "external"},
		{"AKS GKE Internal", platform.AKS, map[string]string{gkeType: "Internal"}, unknown, "external"},
		{"AKS its own internal", platform.AKS, map[string]string{azInternal: "true", gkeType: "Internal"}, unknown, "internal"},
		{"GKE Azure internal", platform.GKE, map[string]string{azInternal: "true"}, none, "external"},
		{"GKE AWS scheme internal", platform.GKE, map[string]string{scheme: "internal"}, unknown, "external"},
		{"GKE its own Internal", platform.GKE, map[string]string{gkeType: "Internal"}, none, "internal"},
	}
	for _, c := range cases {
		if got, by, _ := m.SourceExposure("", c.ann, c.from, c.comps); got != c.want {
			t.Errorf("%s: %q (%s), want %q", c.name, got, by, c.want)
		}
	}
}

// check that two classes' parameters are the same either way round with their names in any case, AKS's skuname for skuName, Azure's storageaccounttype too, and not with another value, another name or one more
func TestSameParams(t *testing.T) {
	want := map[string]string{"skuName": "StandardSSD_LRS"}
	for name, c := range map[string]struct {
		got  map[string]string
		same bool
	}{
		"as written":     {map[string]string{"skuName": "StandardSSD_LRS"}, true},
		"lowercase":      {map[string]string{"skuname": "StandardSSD_LRS"}, true},
		"another value":  {map[string]string{"skuname": "StandardSSD_ZRS"}, false},
		"one more":       {map[string]string{"skuname": "StandardSSD_LRS", "networkAccessPolicy": "DenyAll"}, false},
		"another name":   {map[string]string{"kind": "StandardSSD_LRS"}, false},
		"none":           {nil, false},
		"its other name": {map[string]string{"storageaccounttype": "StandardSSD_LRS"}, true},
	} {
		// either way round
		if got, back := SameParams(c.got, want), SameParams(want, c.got); got != c.same || back != c.same {
			t.Errorf("%s: %v, %v the other way", name, got, back)
		}
	}
}

// check that a parameter written twice in different cases with different values, skuName and skuname, can't be read, and the tier isn't taken to be the default
func TestParamConflict(t *testing.T) {
	params := map[string]string{"skuName": "Premium_ZRS", "skuname": "StandardSSD_LRS"}
	for range 20 {
		if v, ok := Param(params, "skuName"); ok || v != "" {
			t.Fatalf("read %q", v)
		}
	}
	if v, ok := Param(map[string]string{"skuName": "Premium_ZRS", "skuname": "Premium_ZRS"}, "skuName"); !ok || v != "Premium_ZRS" {
		t.Errorf("the same value twice: %q %v", v, ok)
	}
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if tier, st := m.TierOf("disk.csi.azure.com", params); tier != "" || st != nil {
		t.Errorf("read as %s", tier)
	}
	// the zone parameter, and Azure's skuName under its other name, either way round
	for _, p := range []map[string]string{
		{"type": "pd-balanced", "replication-type": "regional-pd", "Replication-Type": "none"},
		{"skuName": "Premium_ZRS", "storageaccounttype": "Premium_LRS"},
	} {
		if tier, _ := m.TierOf("pd.csi.storage.gke.io", p); tier != "" {
			t.Errorf("%v read as %s", p, tier)
		}
		if tier, _ := m.TierOf("disk.csi.azure.com", p); tier != "" {
			t.Errorf("%v read as %s", p, tier)
		}
	}
	if v, ok := Param(map[string]string{"skuName": "Premium_ZRS"}, "storageaccounttype"); !ok || v != "Premium_ZRS" {
		t.Errorf("skuName read as storageaccounttype: %q %v", v, ok)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
