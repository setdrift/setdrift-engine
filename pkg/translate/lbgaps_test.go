// checks that a load balancer Service's exposure is read only by its source cloud's own keys, and its idle timeout is carried in the target's unit and range

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// webLB takes annotations and ports, as YAML flow, and builds the Service shop/web of type LoadBalancer
func webLB(t *testing.T, ann, ports string) *unstructured.Unstructured {
	t.Helper()
	return u(t, "apiVersion: v1\nkind: Service\nmetadata:\n  name: web\n  namespace: shop\n  annotations: {"+ann+"}\nspec: {type: LoadBalancer, ports: "+ports+"}")
}

// annotationOp gives back the value an op of the patch writes for annotation k, and whether one adds or replaces it, removed true when one removes it
func annotationOp(p *Patch, k string) (value any, written, removed bool) {
	if p == nil {
		return nil, false, false
	}
	for _, op := range p.Ops {
		if op.Path != "/metadata/annotations/"+escape(k) {
			continue
		}
		if op.Op == "remove" {
			removed = true
			continue
		}
		value, written = op.Value, true
	}
	return value, written, removed
}

// check that another cloud's exposure key on a known source, internal or not, is ignored, the source built its load balancer public, and the note names the key as one the source ignored
// the ground truth of lb/gke-foreign-aws-key and lb/aks-foreign-gke-key, cloud-provider-gcp gce_annotations.go:115-139 and cloud-provider-azure azure_loadbalancer.go:4326-4332
func TestForeignExposureKeyIgnored(t *testing.T) {
	const (
		awsScheme   = "service.beta.kubernetes.io/aws-load-balancer-scheme"
		awsLegacy   = "service.beta.kubernetes.io/aws-load-balancer-internal"
		azInternal  = "service.beta.kubernetes.io/azure-load-balancer-internal"
		gkeType     = "networking.gke.io/load-balancer-type"
		gkeInternal = "Internal"
	)
	cases := []struct {
		name     string
		from, to platform.Distribution
		key, v   string
	}{
		{"AKS source, AWS scheme internal, to EKS", platform.AKS, platform.EKS, awsScheme, "internal"},
		{"AKS source, AWS scheme internal, to GKE", platform.AKS, platform.GKE, awsScheme, "internal"},
		{"GKE source, AWS scheme internal, to AKS", platform.GKE, platform.AKS, awsScheme, "internal"},
		{"GKE source, AWS scheme internal, to EKS", platform.GKE, platform.EKS, awsScheme, "internal"},
		{"GKE source, Azure internal, to AKS", platform.GKE, platform.AKS, azInternal, "true"},
		{"GKE source, Azure internal, to EKS", platform.GKE, platform.EKS, azInternal, "true"},
		{"AKS source, GKE internal, to GKE", platform.AKS, platform.GKE, gkeType, gkeInternal},
		{"AKS source, GKE internal, to EKS", platform.AKS, platform.EKS, gkeType, gkeInternal},
		{"EKS source, Azure internal, to AKS", platform.EKS, platform.AKS, azInternal, "true"},
		{"EKS source, GKE internal, to GKE", platform.EKS, platform.GKE, gkeType, gkeInternal},
		{"AKS source, legacy AWS internal, to GKE", platform.AKS, platform.GKE, awsLegacy, "true"},
		{"GKE source, legacy AWS internal, to AKS", platform.GKE, platform.AKS, awsLegacy, "true"},
		{"GKE source, legacy AWS internal, to EKS", platform.GKE, platform.EKS, awsLegacy, "true"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ann := `"` + c.key + `": "` + c.v + `"`
			// an EKS source names the Load Balancer Controller's type, so its own default is public
			if c.from == platform.EKS {
				ann += `, service.beta.kubernetes.io/aws-load-balancer-type: external, ` + awsScheme + `: internet-facing`
			}
			// invoking Translate, its defined in translate.go
			r, err := Translate([]*unstructured.Unstructured{webLB(t, ann, "[{port: 80}]")}, c.from, c.to, load(t), autoMode, Source{})
			if err != nil {
				t.Fatal(err)
			}
			// checking if it stopped for a decision, the source's own reading decides it
			if und := r.Undecided(); len(und) > 0 {
				t.Fatalf("stopped for decisions: %+v", und)
			}
			p := patchFor(r, "Service", "web")
			// checking if the target's internal annotation is written
			for k, want := range load(t).For(c.to).Translate.LoadBalancer.Internal {
				if v, ok, _ := annotationOp(p, k); ok && v == want {
					t.Errorf("%s: %v written, the source built it public", k, v)
				}
			}
			// checking if the foreign key, when the target reads it, is left saying internal
			if v, written, removed := annotationOp(p, c.key); !written && !removed && load(t).For(c.to).Translate.LoadBalancer.IsExposureKey(c.key) {
				t.Errorf("%s: %s is left as it was on a target that reads it", c.key, c.v)
			} else if written && v == c.v {
				t.Errorf("%s: %v written again", c.key, v)
			}
			notes := strings.Join(r.Notes, "\n")
			// checking if the note names the key as ignored and says its public
			for _, s := range []string{"ignored", c.key, "external load balancer on"} {
				if !strings.Contains(notes, s) {
					t.Errorf("%q isn't said: %s", s, notes)
				}
			}
		})
	}
}

// check that with no source cloud known an internal exposure key of any cloud still makes it internal, and the note says why
func TestUnknownSourceExposureKeyKept(t *testing.T) {
	svc := webLB(t, `service.beta.kubernetes.io/aws-load-balancer-scheme: internal`, "[{port: 80}]")
	// invoking Translate from no known cloud to AKS, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.Unknown, platform.AKS, load(t), autoMode, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := annotationOp(patchFor(r, "Service", "web"), "service.beta.kubernetes.io/azure-load-balancer-internal"); !ok || v != "true" {
		t.Errorf("azure-load-balancer-internal %v, want true", v)
	}
	notes := strings.Join(r.Notes, "\n")
	if !strings.Contains(notes, "doesn't say which cloud it came from") || !strings.Contains(notes, "the safe reading") {
		t.Errorf("the conservative reading isn't said: %s", notes)
	}
}

// check that an idle timeout is carried to the target in its unit, rounded up when it isn't exact, kept inside the target's range, and said only when it changed
func TestIdleTimeoutCarried(t *testing.T) {
	const (
		azIdle    = "service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout"
		nlbIdle   = "service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-80"
		clbIdle   = "service.beta.kubernetes.io/aws-load-balancer-connection-idle-timeout"
		nlbPrefix = "tcp.idle_timeout.seconds="
	)
	cases := []struct {
		name      string
		from, to  platform.Distribution
		key, v    string
		wantKey   string
		want      string
		notes     []string
		unchanged bool
	}{
		{"EKS 600 s to AKS", platform.EKS, platform.AKS, nlbIdle, nlbPrefix + "600", azIdle, "10", nil, true},
		{"EKS 240 s to AKS, its lowest", platform.EKS, platform.AKS, nlbIdle, nlbPrefix + "240", azIdle, "4", nil, true},
		{"EKS 6000 s to AKS, its highest", platform.EKS, platform.AKS, nlbIdle, nlbPrefix + "6000", azIdle, "100", nil, true},
		{"EKS 610 s to AKS, rounded up", platform.EKS, platform.AKS, nlbIdle, nlbPrefix + "610", azIdle, "11", []string{"rounded up to 11 minutes"}, false},
		{"EKS 60 s to AKS, below its range", platform.EKS, platform.AKS, nlbIdle, nlbPrefix + "60", azIdle, "4", []string{"raised to 4 minutes"}, false},
		{"EKS 6001 s to AKS, above its range", platform.EKS, platform.AKS, nlbIdle, nlbPrefix + "6001", azIdle, "100", []string{"refuses " + nlbIdle + ": 6001 seconds, above the 6000 seconds it takes, so that value never applied", "counted the most it takes, 6000 seconds"}, false},
		{"Classic 1200 s to AKS", platform.EKS, platform.AKS, clbIdle, "1200", azIdle, "20", nil, true},
		{"Classic 5000 s to AKS, above what a Classic one takes", platform.EKS, platform.AKS, clbIdle, "5000", azIdle, "67", []string{"refuses " + clbIdle + ": 5000 seconds, above the 4000 seconds it takes, so that value never applied", "counted the most it takes, 4000 seconds"}, false},
		{"AKS 10 min to EKS", platform.AKS, platform.EKS, azIdle, "10", nlbIdle, nlbPrefix + "600", nil, true},
		{"AKS 4 min to EKS", platform.AKS, platform.EKS, azIdle, "4", nlbIdle, nlbPrefix + "240", nil, true},
		{"AKS 100 min to EKS, its highest", platform.AKS, platform.EKS, azIdle, "100", nlbIdle, nlbPrefix + "6000", nil, true},
		{"AKS 1 min to EKS, below what AKS takes", platform.AKS, platform.EKS, azIdle, "1", nlbIdle, nlbPrefix + "240", []string{"counted its default, 240 seconds"}, false},
		{"AKS 101 min to EKS, above its range", platform.AKS, platform.EKS, azIdle, "101", nlbIdle, nlbPrefix + "6000", []string{"refuses " + azIdle + ": 101 minutes, above the 100 minutes it takes, so that value never applied", "counted the most it takes, 100 minutes"}, false},
		{"AKS 0 min to EKS, below what AKS takes", platform.AKS, platform.EKS, azIdle, "0", nlbIdle, nlbPrefix + "240", []string{"counted its default, 240 seconds"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ann := `"` + c.key + `": "` + c.v + `"`
			// invoking Translate, its defined in translate.go
			r, err := Translate([]*unstructured.Unstructured{webLB(t, ann, "[{port: 80}]")}, c.from, c.to, load(t), autoMode, Source{})
			if err != nil {
				t.Fatal(err)
			}
			p := patchFor(r, "Service", "web")
			// checking if the target's key is written with the converted value
			if v, ok, _ := annotationOp(p, c.wantKey); !ok || v != c.want {
				t.Errorf("%s: %v, want %s", c.wantKey, v, c.want)
			}
			// checking if the source's key goes
			if _, _, removed := annotationOp(p, c.key); !removed {
				t.Errorf("%s isn't removed", c.key)
			}
			notes := strings.Join(r.Notes, "\n")
			for _, s := range c.notes {
				if !strings.Contains(notes, s) {
					t.Errorf("%q isn't said: %s", s, notes)
				}
			}
			// checking if an exact carry is said at all, or a default that changes
			if c.unchanged && strings.Contains(notes, "idle") {
				t.Errorf("an idle timeout carried exactly is said: %s", notes)
			}
		})
	}
}

// check that an idle timeout is said as dropped on GKE, which has no setting for it, a declared loss
func TestIdleTimeoutToGKESaid(t *testing.T) {
	svc := webLB(t, `service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout: "10"`, "[{port: 80}]")
	// invoking Translate from AKS to GKE, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.AKS, platform.GKE, load(t), autoMode, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(r.Notes, "\n"); !strings.Contains(notes, "idle timeout (service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout: 10, in minutes) was dropped") {
		t.Errorf("the dropped idle timeout isn't said: %s", notes)
	}
}

// check that another cloud's idle timeout key the source ignored isn't carried, the target's own included, and the default's note stands
func TestForeignIdleTimeoutIgnored(t *testing.T) {
	const azIdle = "service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout"
	for _, from := range []platform.Distribution{platform.GKE, platform.EKS} {
		svc := webLB(t, `"`+azIdle+`": "30", service.beta.kubernetes.io/aws-load-balancer-type: external, service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing`, "[{port: 80}]")
		// invoking Translate to AKS, its defined in translate.go
		r, err := Translate([]*unstructured.Unstructured{svc}, from, platform.AKS, load(t), autoMode, Source{})
		if err != nil {
			t.Fatal(err)
		}
		v, written, removed := annotationOp(patchFor(r, "Service", "web"), azIdle)
		// checking if the key the source ignored is carried, an EKS NLB's own 350 second default is written over it as 6 minutes, GKE's has no default SetDrift knows
		want := map[platform.Distribution]any{platform.EKS: "6"}[from]
		if !removed || written != (want != nil) || (written && v != want) {
			t.Errorf("%s: %s %v, want it removed and %v written", from, azIdle, v, want)
		}
		notes := strings.Join(r.Notes, "\n")
		if !strings.Contains(notes, "ignored") || !strings.Contains(notes, azIdle) {
			t.Errorf("%s: the ignored key isn't said: %s", from, notes)
		}
	}
}

// check that an idle timeout for an NLB is written for each TCP port only, a UDP listener has no such setting
func TestIdleTimeoutTCPPortsOnly(t *testing.T) {
	svc := webLB(t, `service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout: "10"`, "[{port: 80}, {port: 443, protocol: TCP}, {port: 53, protocol: UDP}]")
	// invoking Translate from AKS to EKS, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.AKS, platform.EKS, load(t), autoMode, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Service", "web")
	for _, port := range []string{"80", "443"} {
		if v, ok, _ := annotationOp(p, "service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-"+port); !ok || v != "tcp.idle_timeout.seconds=600" {
			t.Errorf("TCP-%s: %v, want tcp.idle_timeout.seconds=600", port, v)
		}
	}
	if _, ok, _ := annotationOp(p, "service.beta.kubernetes.io/aws-load-balancer-listener-attributes.UDP-53"); ok {
		t.Error("UDP-53 written")
	}
}

// check that the idle timeout carried is the longest each listener had, by what the Service's own load balancer applies, and that no note says otherwise
func TestIdleTimeoutByListener(t *testing.T) {
	const (
		azIdle = "service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout"
		attrs  = "service.beta.kubernetes.io/aws-load-balancer-listener-attributes."
		clb    = "service.beta.kubernetes.io/aws-load-balancer-connection-idle-timeout"
		nlb    = "service.beta.kubernetes.io/aws-load-balancer-type: external, service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing"
		two    = "[{port: 80}, {port: 443}]"
		one    = "[{port: 80}]"
	)
	cases := []struct {
		name       string
		from, to   platform.Distribution
		ann, ports string
		key, want  string
		notes      []string
		never      []string
	}{
		{"one listener set, one at the NLB's default", platform.EKS, platform.AKS, nlb + ", " + attrs + "TCP-80: tcp.idle_timeout.seconds=60", two, azIdle, "6", []string{"port 80", "port 443 350 seconds"}, []string{"stay open longer"}},
		{"an NLB ignores the Classic key", platform.EKS, platform.AKS, nlb + ", " + clb + `: "60"`, one, azIdle, "6", []string{"didn't apply " + clb}, nil},
		{"the legacy provider's NLB ignores both keys", platform.EKS, platform.AKS, "service.beta.kubernetes.io/aws-load-balancer-type: nlb, " + attrs + "TCP-80: tcp.idle_timeout.seconds=4000", one, azIdle, "6", []string{"didn't apply " + attrs + "TCP-80"}, nil},
		{"a port the Service doesn't have", platform.EKS, platform.AKS, nlb + ", " + attrs + "TCP-8080: tcp.idle_timeout.seconds=4000", one, azIdle, "6", []string{"didn't apply " + attrs + "TCP-8080"}, []string{"67 minutes"}},
		{"a TLS listener keeps 350 seconds", platform.EKS, platform.AKS, nlb + ", service.beta.kubernetes.io/aws-load-balancer-ssl-cert: arn, service.beta.kubernetes.io/aws-load-balancer-ssl-ports: \"443\", " + attrs + "TCP-80: tcp.idle_timeout.seconds=60, " + attrs + "TLS-443: tcp.idle_timeout.seconds=4000", two, azIdle, "6", []string{"didn't apply " + attrs + "TLS-443"}, []string{"67 minutes"}},
		{"a value AWS refuses on an NLB", platform.EKS, platform.AKS, nlb + ", " + attrs + "TCP-80: tcp.idle_timeout.seconds=30", one, azIdle, "6", []string{"below the 60 seconds it takes"}, []string{"stay open longer"}},
		{"a value AKS refuses", platform.AKS, platform.EKS, azIdle + `: "1"`, one, attrs + "TCP-80", "tcp.idle_timeout.seconds=240", []string{"below the 4 minutes it takes"}, []string{"1 minutes"}},
		{"AKS ignores an EKS list, none of it is merged", platform.AKS, platform.EKS, azIdle + `: "10", ` + attrs + "TCP-80: foo=bar", one, attrs + "TCP-80", "tcp.idle_timeout.seconds=600", []string{"ignored"}, []string{"foo"}},
		{"one minute is singular", platform.EKS, platform.AKS, nlb + ", " + attrs + "TCP-80: tcp.idle_timeout.seconds=60", one, azIdle, "4", []string{"1 minute is below"}, []string{"1 minutes"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// invoking Translate, its defined in translate.go
			r, err := Translate([]*unstructured.Unstructured{webLB(t, c.ann, c.ports)}, c.from, c.to, load(t), autoMode, Source{ComponentsKnown: true})
			if err != nil {
				t.Fatal(err)
			}
			p := patchFor(r, "Service", "web")
			if c.key != "" {
				if v, ok, _ := annotationOp(p, c.key); !ok || v != c.want {
					t.Errorf("%s: %v, want %s", c.key, v, c.want)
				}
			}
			said := strings.Join(r.Notes, "\n")
			for _, s := range c.notes {
				if !strings.Contains(said, s) {
					t.Errorf("%q isn't said: %s", s, said)
				}
			}
			for _, s := range c.never {
				if strings.Contains(said+strings.Join(p.Why, "\n"), s) {
					t.Errorf("%q is said: %s", s, said)
				}
			}
		})
	}
}

// check that with no source cloud known the note asks for nothing a translation can't do, no decision is raised in match mode to choose by
func TestUnknownSourceNoteCanBeFollowed(t *testing.T) {
	svc := webLB(t, `service.beta.kubernetes.io/aws-load-balancer-scheme: internal`, "[{port: 80}]")
	// invoking Translate from no known cloud to AKS, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.Unknown, platform.AKS, load(t), autoMode, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(r.Notes, "\n"); strings.Contains(notes, "with a profile") {
		t.Errorf("the note asks for a choice nothing raises: %s", notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
