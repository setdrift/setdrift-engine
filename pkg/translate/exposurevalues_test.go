// checks every exposure key a load balancer Service carries on the 3 clouds against what the cloud's own controllers build for each spelling of its values, G19
// the oracle is written from each controller's source at its pinned commit, cited per key, never from pkg/capability's tables
// a value written in another case, with a space, one letter off or empty is a decision, never a silent public, and every value the rules accept or refuse is one the cited source reads

package translate

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// upstreamKey is one exposure key, the values its controllers take as written, the rest they refuse or misread, and where that's read
type upstreamKey struct {
	key      string
	accepted []string
	cite     []string
}

// upstream is a platform's exposure keys, and its type key, which picks the controller for a Service naming no class, empty where there's none
type upstream struct {
	keys    []upstreamKey
	typeKey upstreamKey
}

// upstreams are the values each cloud's controllers take for each exposure key, at the commits the oracle in exposure_invariant_test.go reads, which says what each builds
var upstreams = map[platform.Distribution]upstream{
	platform.EKS: {
		keys: []upstreamKey{
			{awsScheme, []string{"internal", "internet-facing"}, []string{"kubernetes-sigs/aws-load-balancer-controller@v3.8.0 pkg/service/model_build_load_balancer.go:256-268"}},
			// the legacy provider's "any value but false" is open, so 0.0.0.0/0, an old docs example, is the one other value the rules take
			{awsInternal, []string{"true", "false", "0.0.0.0/0"}, []string{"kubernetes-sigs/aws-load-balancer-controller@v3.8.0 pkg/service/model_build_load_balancer.go:270-285", "kubernetes-sigs/aws-load-balancer-controller@v3.8.0 pkg/annotations/parser.go:86-98", "kubernetes/cloud-provider-aws@v1.32.9 pkg/providers/v1/aws.go:2234-2241"}},
		},
		typeKey: upstreamKey{eksType, []string{"external", "nlb-ip", "nlb"}, []string{"kubernetes/cloud-provider-aws@v1.32.9 pkg/providers/v1/aws_loadbalancer.go:80-92"}},
	},
	platform.AKS: {
		keys: []upstreamKey{
			{azInternal, []string{"true", "false"}, []string{"kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:4327-4333", "kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/loadbalancer/configuration.go:31-35", "kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/loadbalancer/accesscontrol.go:180-202"}},
		},
	},
	platform.GKE: {
		keys: []upstreamKey{
			{gkeType, []string{"Internal", "internal", "External"}, []string{"kubernetes/ingress-gce@17c783d49d20 pkg/l4/annotations/gce_annotations.go:101-126"}},
			{gkeOldType, []string{"Internal", "internal", "External"}, []string{"kubernetes/ingress-gce@17c783d49d20 pkg/l4/annotations/gce_annotations.go:101-126"}},
		},
	},
}

// offForms gives back the forms of a key's values a person may write by mistake, each named, other case, a space, one letter off, and empty, leaving out any the key takes as written
func offForms(accepted []string) [][2]string {
	var out [][2]string
	add := func(name, v string) {
		if !slices.Contains(accepted, v) && !slices.ContainsFunc(out, func(f [2]string) bool { return f[1] == v }) {
			out = append(out, [2]string{name, v})
		}
	}
	for _, v := range accepted {
		add(v+" upper", strings.ToUpper(v))
		add(v+" lower", strings.ToLower(v))
		add(v+" title", strings.ToUpper(v[:1])+v[1:])
		add(v+" leading space", " "+v)
		add(v+" trailing space", v+" ")
		add(v+" tab", v+"\t")
		add(v+" letter dropped", v[:len(v)-1])
		add(v+" letters swapped", v[1:2]+v[:1]+v[2:])
		mid := len(v) / 2
		add(v+" letter changed", v[:mid]+string(rune(v[mid])+1)+v[mid+1:])
	}
	add("empty", "")
	return out
}

// could gives back what each controller of cloud d that may serve s builds, by the oracle in exposure_invariant_test.go, sorted with no repeats
func could(d platform.Distribution, s lbService) []string {
	out := []string{builds(d, s)}
	if d == platform.EKS {
		out = eksCould(s)
	}
	out = slices.Sorted(slices.Values(out))
	return slices.Compact(out)
}

// exposureCases are the class and components a source may read a Service by on a platform, each a way it can be exported
func exposureCases(d platform.Distribution) []struct {
	cls   string
	comps capability.Components
} {
	type c = struct {
		cls   string
		comps capability.Components
	}
	out := []c{{"", capability.Components{}}, {"", capability.Components{Known: true}}}
	if d == platform.EKS {
		out = append(out,
			c{"", capability.Components{Known: true, Names: []string{"aws-load-balancer-controller"}}},
			c{"service.k8s.aws/nlb", capability.Components{Known: true}},
			c{"eks.amazonaws.com/nlb", capability.Components{Known: true}})
	}
	return out
}

// check the oracle names every exposure key the rules read on each platform, and the values the rules take for each are the ones its controllers take as written, with a citation
func TestExposureKeysCiteUpstream(t *testing.T) {
	t.Parallel()
	m := load(t)
	for _, d := range lbClouds {
		pl, up := m.For(d), upstreams[d]
		lb := pl.Translate.LoadBalancer
		for _, k := range lb.ExposureKeys() {
			t.Run(string(d)+"/"+k.Annotation, func(t *testing.T) {
				i := slices.IndexFunc(up.keys, func(u upstreamKey) bool { return u.key == k.Annotation })
				if i < 0 {
					t.Fatalf("no upstream source for %s on %s, add its controllers' reading to upstreams with a citation", k.Annotation, d)
				}
				u := up.keys[i]
				rules := slices.Sorted(slices.Values(append(slices.Clone(k.InternalValues), k.ExternalValues...)))
				if want := slices.Sorted(slices.Values(u.accepted)); !slices.Equal(rules, want) {
					t.Errorf("the rules take %q, the controllers %q (%s)", rules, want, strings.Join(u.cite, ", "))
				}
				if !k.Exact {
					t.Errorf("%s isn't read as written, the controllers match its values exactly (%s)", k.Annotation, strings.Join(u.cite, ", "))
				}
				for _, c := range u.cite {
					if !evidenceRef.MatchString(c) {
						t.Errorf("citation %q isn't repo@pin path:lines", c)
					}
				}
			})
		}
		if lb.Types != nil {
			t.Run(string(d)+"/"+lb.Types.Annotation, func(t *testing.T) {
				var rules []string
				for _, v := range lb.Types.Values {
					rules = append(rules, v.Value)
				}
				if up.typeKey.key != lb.Types.Annotation || !slices.Equal(slices.Sorted(slices.Values(rules)), slices.Sorted(slices.Values(up.typeKey.accepted))) {
					t.Errorf("the rules' type values %q aren't the cited ones %q", rules, up.typeKey.accepted)
				}
			})
		}
	}
}

// evidenceRef is a citation, repo@pin path:lines
var evidenceRef = regexp.MustCompile(`^[\w.-]+/[\w.-]+@[\w.-]+ [\w./-]+:\d+(-\d+)?$`)

// check each spelling of each exposure key's values on each source: a value written other than the controllers take it is a decision wherever a controller that may serve it reads the key, and SetDrift never reads public what a controller may build internal, unreachable or not at all
// reading internal what may be public is left to TestExposureNeverGuessedPublic's property, it only narrows the target
func TestExposureValueFormsSource(t *testing.T) {
	t.Parallel()
	m := load(t)
	for _, d := range lbClouds {
		up := upstreams[d]
		for _, k := range up.keys {
			for _, f := range append(offForms(k.accepted), acceptedForms(k.accepted)...) {
				t.Run(fmt.Sprintf("%s/%s/%s", d, k.key, f[0]), func(t *testing.T) {
					t.Parallel()
					off := !slices.Contains(k.accepted, f[1])
					ann := map[string]string{k.key: f[1]}
					for _, c := range exposureCases(d) {
						got, by, why := m.SourceExposure(c.cls, ann, d, c.comps)
						builds := could(d, lbService{ann: ann, class: c.cls, comps: c.comps})
						// a key no controller that may serve it reads changes nothing, like the legacy internal key on Auto Mode's class, so it needs no decision
						read := !slices.Equal(builds, could(d, lbService{ann: map[string]string{}, class: c.cls, comps: c.comps}))
						where := fmt.Sprintf("%q, class %q, components %+v: read %q by %q, the controllers build %q (%s)", f[1], c.cls, c.comps, got, by, builds, strings.Join(k.cite, ", "))
						switch {
						case off && read && got != "":
							t.Errorf("not a decision: %s", where)
						case got == External && !slices.Equal(builds, []string{builtPublic}):
							t.Errorf("read public, but a controller may build it otherwise: %s", where)
						case got == "" && why == "":
							t.Errorf("a decision with no reason: %s", where)
						}
					}
				})
			}
		}
		if up.typeKey.key == "" {
			continue
		}
		// a type written off is the legacy provider's to build, where the controller's webhook may give it the controller's class instead, so with the scheme internal it's a decision
		for _, f := range offForms(up.typeKey.accepted) {
			t.Run(fmt.Sprintf("%s/%s/%s", d, up.typeKey.key, f[0]), func(t *testing.T) {
				t.Parallel()
				ann := map[string]string{up.typeKey.key: f[1], awsScheme: "internal"}
				for _, c := range exposureCases(d) {
					if c.cls != "" {
						continue
					}
					got, by, _ := m.SourceExposure("", ann, d, c.comps)
					builds := could(d, lbService{ann: ann, comps: c.comps})
					if got == External && !slices.Equal(builds, []string{builtPublic}) {
						t.Errorf("%q with scheme internal, components %+v: read public by %q, the controllers build %q (%s)", f[1], c.comps, by, builds, strings.Join(up.typeKey.cite, ", "))
					}
				}
			})
		}
	}
}

// check a target profile setting each exposure key, and the type key, to each spelling of its values the target's controllers don't take, on a Service internal or public on each source: translate stops on it naming the key, or never writes it
// a value the controllers don't read builds public, nothing or the other exposure, so it's a decision, never written as the profile says
func TestExposureValueFormsProfile(t *testing.T) {
	t.Parallel()
	for _, to := range lbClouds {
		up := upstreams[to]
		keys := slices.Clone(up.keys)
		if up.typeKey.key != "" {
			keys = append(keys, up.typeKey)
		}
		for _, k := range keys {
			t.Run(string(to)+"/"+k.key, func(t *testing.T) {
				t.Parallel()
				for _, f := range offForms(k.accepted) {
					prof := profile(t, fmt.Sprintf("target:\n  platform: %s\nobjects:\n  Service/shop/shop:\n    set:\n      metadata.annotations.%s: %s\n", to, k.key, strconv.Quote(f[1])))
					for _, from := range lbClouds {
						for _, setting := range []string{"own internal", "own external"} {
							objs, _, ok := proofCase(t, from, "Service", setting)
							if !ok {
								continue
							}
							where := fmt.Sprintf("%s %q, from %s %s (%s)", f[0], f[1], from, setting, strings.Join(k.cite, ", "))
							r, err := Translate(objs, from, to, load(t), nil, Source{ComponentsKnown: true, Profile: prof})
							if err != nil {
								if !strings.Contains(err.Error(), k.key) {
									t.Errorf("%s: stopped without naming the key: %v", where, err)
								}
								continue
							}
							if v, has := rendered(t, objs[0], r).GetAnnotations()[k.key]; has && v == f[1] {
								t.Errorf("%s: written as the profile says, with no stop", where)
							}
						}
					}
				}
			})
		}
	}
}

// acceptedForms names each value the controllers take as written, the controls
func acceptedForms(accepted []string) [][2]string {
	out := make([][2]string, len(accepted))
	for i, v := range accepted {
		out[i] = [2]string{v + " as written", v}
	}
	return out
}

// check the oracle's keys are the rules' keys, so a key either side adds without the other fails
func TestExposureOracleKeys(t *testing.T) {
	t.Parallel()
	m := load(t)
	for _, d := range lbClouds {
		var rules []string
		for _, k := range m.For(d).Translate.LoadBalancer.ExposureKeys() {
			rules = append(rules, k.Annotation)
		}
		var oracle []string
		for _, k := range upstreams[d].keys {
			oracle = append(oracle, k.key)
		}
		if !slices.Equal(slices.Sorted(slices.Values(rules)), slices.Sorted(slices.Values(oracle))) {
			t.Errorf("%s: the rules read %q, the oracle has %q", d, rules, oracle)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
