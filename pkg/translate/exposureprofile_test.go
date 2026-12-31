// checks a target profile's setting or a mode never makes an object the source proves internal public, and nothing is asked for it, while a person's accept-public for that one object still is

package translate

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// profileSetting is one exposure setting a target profile can make, as the profile's YAML below target or at its top, kinds the objects it can reach, empty for all
type profileSetting struct {
	name, yaml string
	kinds      []string
	// note is what a note names when the setting is refused, empty for a setting that can't make an internal object public
	note string
}

// profileSettings are each target's profile settings that could make an object public, its load balancer class, kind of cluster, Ingress classes, and an objects entry for the object, its class, or its IngressClass's params
// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/ingress_class/#ingressclassparams read 2026-12-30
func profileSettings(to platform.Distribution) []profileSetting {
	svc, ing, gw := []string{"Service"}, []string{"Ingress classless", "Ingress named class", "Ingress default class"}, []string{"Gateway"}
	switch to {
	case platform.EKS:
		return []profileSetting{
			{"target.loadBalancerClass service.k8s.aws/nlb", "  loadBalancerClass: service.k8s.aws/nlb\n", svc, ""},
			{"target.loadBalancerClass eks.amazonaws.com/nlb", "  loadBalancerClass: eks.amazonaws.com/nlb\n", svc, ""},
			{"target.variant auto-mode", "  variant: auto-mode\n", nil, ""},
			{"target.variant standard", "  variant: standard\n", nil, ""},
			{"target.ingress.className alb", "  ingress: {className: alb}\n", ing, ""},
			{"target.ingress.externalClass alb", "  ingress: {externalClass: alb}\n", ing, ""},
			{"target.ingress.internalClass alb", "  ingress: {internalClass: alb}\n", ing, ""},
			{"objects scheme internet-facing", "objects:\n  Service/shop/shop:\n    set:\n      metadata.annotations.service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing\n      metadata.annotations.service.beta.kubernetes.io/aws-load-balancer-internal: \"false\"\n", svc, "objects.Service/shop/shop"},
			{"objects Ingress scheme internet-facing", "objects:\n  Ingress/shop/shop:\n    set:\n      metadata.annotations.alb.ingress.kubernetes.io/scheme: internet-facing\n", ing, "objects.Ingress/shop/shop"},
		}
	case platform.AKS:
		return []profileSetting{
			{"target.ingress.className azure-alb-external", "  ingress: {className: azure-alb-external}\n", ing, ""},
			{"target.ingress.externalClass azure-alb-external", "  ingress: {externalClass: azure-alb-external}\n", ing, ""},
			{"target.ingress.internalClass azure-alb-external", "  ingress: {internalClass: azure-alb-external}\n", ing, "ingress.internalClass azure-alb-external"},
			{"objects azure-load-balancer-internal false", "objects:\n  Service/shop/shop:\n    set:\n      metadata.annotations.service.beta.kubernetes.io/azure-load-balancer-internal: \"false\"\n", svc, "objects.Service/shop/shop"},
			{"objects Ingress class azure-alb-external", "objects:\n  Ingress/shop/shop:\n    set:\n      spec.ingressClassName: azure-alb-external\n", ing, "objects.Ingress/shop/shop"},
		}
	}
	return []profileSetting{
		{"target.loadBalancerClass networking.gke.io/l4-regional-external", "  loadBalancerClass: networking.gke.io/l4-regional-external\n", svc, "target.loadBalancerClass networking.gke.io/l4-regional-external"},
		{"target.ingress.className gce", "  ingress: {className: gce}\n", ing, ""},
		{"target.ingress.internalClass gce", "  ingress: {internalClass: gce}\n", ing, "ingress.internalClass gce"},
		{"target.ingress.externalClass gce", "  ingress: {externalClass: gce}\n", ing, ""},
		{"objects load-balancer-type External", "objects:\n  Service/shop/shop:\n    set:\n      metadata.annotations.networking.gke.io/load-balancer-type: External\n", svc, "objects.Service/shop/shop"},
		{"objects Ingress class gce", "objects:\n  Ingress/shop/shop:\n    set:\n      metadata.annotations.kubernetes.io/ingress.class: gce\n", ing, "objects.Ingress/shop/shop"},
		{"objects Gateway class external", "objects:\n  Gateway/shop/shop:\n    set:\n      spec.gatewayClassName: gke-l7-global-external-managed\n", gw, "objects.Gateway/shop/shop"},
	}
}

// profileYAML puts a setting into a profile for platform to, below its target part, or after it for an objects part
func profileYAML(to platform.Distribution, s profileSetting) string {
	return fmt.Sprintf("target:\n  platform: %s\n%s", to, s.yaml)
}

// check every profile exposure setting of each target over every object a source proves internal, in each mode: nothing is asked about its exposure, it isn't stopped, it's never built public, and a setting it refused is named in a note
func TestExposureProfileNeverPublicFromInternal(t *testing.T) {
	t.Parallel()
	counts := map[string]int{}
	var mu sync.Mutex
	count := func(k string) {
		mu.Lock()
		defer mu.Unlock()
		counts[k]++
	}
	t.Run("cases", func(t *testing.T) {
		for _, to := range lbClouds {
			for _, s := range profileSettings(to) {
				for _, from := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
					for _, kind := range proofKinds {
						if s.kinds != nil && !slices.Contains(s.kinds, kind) {
							continue
						}
						for _, mode := range proofModes {
							name := fmt.Sprintf("%s to %s, %s, %s, mode %q", from, to, kind, s.name, mode)
							t.Run(name, func(t *testing.T) {
								t.Parallel()
								objs, want, ok := proofCase(t, from, kind, "own internal")
								if !ok || want != Internal && want != exposureNone {
									return
								}
								count("cases")
								src := Source{ComponentsKnown: true, Addons: []string{"httpLoadBalancing"}, AddonsRead: true, LBCScheme: "internal", Mode: mode, Profile: profile(t, profileYAML(to, s))}
								first, secure, err := proofAnswer(t, objs, from, to, src, false)
								// a class annotation set beside a class the Ingress names is refused by the API server, a stop of its own, not about its exposure
								if err != nil && strings.Contains(err.Error(), "which the API server refuses") {
									count("stopped as malformed")
									return
								}
								if err != nil {
									t.Fatalf("stopped: %v", err)
								}
								if i := slices.IndexFunc(first.Decisions, func(d Decision) bool {
									return slices.ContainsFunc(proofDecisions, func(p string) bool { return strings.HasPrefix(d.Feature, p) })
								}); i >= 0 {
									t.Errorf("asked %+v", first.Decisions[i])
								}
								tg := keepTargetOf(from, to, "", "")
								if secure.Variant != nil {
									tg = keepTargetOf(from, to, secure.Variant.Name, "")
								}
								built, _ := keepWritten(t, keepCase{name: name, objs: objs}, secure, tg)
								count("built " + built)
								if built == builtPublic || built == builtUnsure && from != to {
									t.Errorf("proven internal, built %s", built)
								}
								// a setting that would make it public is named where it was refused, unless the object was left out before the profile reached it
								notes := strings.Join(secure.Notes, " ")
								// within one cloud an Ingress comes over as it is, the profile's Ingress classes never reach it
								reaches := from != to || !strings.HasPrefix(s.name, "target.ingress")
								if s.note != "" && reaches && built != builtNone && !strings.Contains(notes, s.note) {
									t.Errorf("%s not named as refused: %v", s.note, secure.Notes)
								}
								if s.note != "" && strings.Contains(notes, s.note) {
									count("refused")
								}
							})
						}
					}
				}
			}
		}
	})
	t.Logf("outcomes %v", counts)
}

// check a person's accept-public for one object the source proves internal still makes it public, the only way it is, while with no answer it's kept internal and nothing is asked
func TestExposureAcceptPublicOnInternal(t *testing.T) {
	t.Parallel()
	objs, _, _ := proofCase(t, platform.EKS, "Service", "own internal")
	prof := profile(t, "target:\n  platform: gke\nobjects:\n  Service/shop/shop:\n    set:\n      metadata.annotations.networking.gke.io/load-balancer-type: External\n")
	src := Source{ComponentsKnown: true, Profile: prof}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, src)
	if err != nil {
		t.Fatal(err)
	}
	const feature = ExposureOverrideFeature + "Service/shop/shop"
	if len(r.Decisions) > 0 || rendered(t, objs[0], r).GetAnnotations()[gkeType] != "Internal" {
		t.Fatalf("no answer: %+v, %v", r.Decisions, rendered(t, objs[0], r).GetAnnotations())
	}
	r, err = Translate(objs, platform.EKS, platform.GKE, load(t), []Decision{{Feature: feature, Choose: AcceptPublic}}, src)
	if err != nil {
		t.Fatal(err)
	}
	d := decisionOf(r, feature)
	if d == nil || d.choice() != AcceptPublic || !strings.Contains(d.What, "You chose accept-public") {
		t.Fatalf("accept-public: %+v", r.Decisions)
	}
	if got := rendered(t, objs[0], r).GetAnnotations()[gkeType]; got != "External" {
		t.Errorf("accept-public: built %q, want External", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
