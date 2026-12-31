// tests the harness parts that run without a cloud, case loading, expansion, decisions, normalizing, judging, the report, the sweep, preflight and the gate

package compare

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// today is the date the tests judge evidence on
var today = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

// goodCase is a case.yaml that loads, the tests change one thing at a time
const goodCase = `id: lb/aks-internal
phase: "1"
covers: [LB1]
source: {cloud: azure, manifest: source.yaml, object: service/shop}
probe: lb-exposure
reads:
  source: [the frontend's address]
  target: [the translated Service's load balancer]
expect:
  source: {exposure: internal}
  evidence:
    - kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:4326-4332
translate:
  targets: [gke, eks/standard]
meaning: same
`

// unscheduledCase is a case in the cases' format with no phase, a probe the runner doesnt have, a list value and a field the runner doesnt read
const unscheduledCase = `id: identity/aks-wi-token
covers: [ID1]
source: {cloud: azure, manifest: source.yaml}
probe: pod-token-shape
reads:
  source: [the Pod's projected token]
  target: [the translated Pod's token]
cloudSetup: {identity: shop}
expect:
  source: {expirationSeconds: 7200, mounted: [app]}
  evidence:
    - Azure/azure-workload-identity@v1.6.3 pkg/webhook/webhook.go:384-395, 399-424 and 452-458
translate:
  targets: [eks]
meaning: same
`

// writeCase takes a case.yaml and writes it with its manifest in a cases directory, giving back the directory
func writeCase(t *testing.T, id, body string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, filepath.FromSlash(id))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "case.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "source.yaml"), []byte("kind: Service\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// check that a good case loads and a case breaking each rule doesnt, with a message that says which rule
func TestLoadCaseRules(t *testing.T) {
	cs, err := LoadCases(writeCase(t, "lb/aks-internal", goodCase), today)
	if err != nil || len(cs) != 1 {
		t.Fatalf("the good case didnt load: %v", err)
	}
	if cs[0].Source.Cluster != "fixture" {
		t.Errorf("the cluster defaults to %q, not fixture", cs[0].Source.Cluster)
	}
	for _, tc := range []struct{ name, from, to, want string }{
		{"no evidence", "  evidence:\n    - kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:4326-4332\n", "  evidence: []\n", "has no evidence"},
		{"evidence without a read date", "kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:4326-4332", "https://learn.microsoft.com/en-us/azure/aks/internal-lb", "neither a docs URL"},
		{"evidence read in the future", "kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:4326-4332", "https://learn.microsoft.com/en-us/azure/aks/internal-lb read 2027-03-01", "in the future"},
		{"source line without a line", "pkg/provider/azure_loadbalancer.go:4326-4332", "pkg/provider/azure_loadbalancer.go", "neither a docs URL"},
		{"source line with a note but no line", "pkg/provider/azure_loadbalancer.go:4326-4332", "pkg/provider/azure_loadbalancer.go (the internal key)", "neither a docs URL"},
		{"source line without a tag", "kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg", "kubernetes-sigs/cloud-provider-azure pkg", "neither a docs URL"},
		{"unknown probe", "probe: lb-exposure", "probe: lb-scheme", "isnt registered"},
		{"a field the probe doesnt read", "source: {exposure: internal}", "source: {scheme: internal}", "isnt one probe"},
		{"nothing expected of the source", "  source: {exposure: internal}\n", "", "expects nothing of the source"},
		{"unknown target", "targets: [gke, eks/standard]", "targets: [gke, openshift]", "isnt one of"},
		{"declared loss without its loss", "meaning: same", "meaning: declared-loss", "no loss field"},
		{"unknown meaning", "meaning: same", "meaning: close", "isnt same"},
		{"a group without members", "covers: [LB1]", "covers: [\"keys/*/annotation/*\"]", "lists no members"},
		{"a decision option with no expectation", "meaning: same", "  decisions: {\"exposure/{ns}/shop\": [internal]}\nmeaning: expected", "no expected target fact"},
		{"a manifest outside the case", "manifest: source.yaml", "manifest: ../other.yaml", "must be a file"},
		{"no reads", "reads:\n  source: [the frontend's address]\n", "reads:\n", "reads.source and reads.target"},
		{"no reads of the target", "  target: [the translated Service's load balancer]\n", "", "reads.source and reads.target"},
		{"an unknown field", "meaning: same", "meaning: same\nmeanings: same", "unknown field"},
		{"an aks-standard source, which has no sweep yet", "source: {cloud: azure,", "source: {cloud: azure, cluster: aks-standard,", "no sweep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(goodCase, tc.from, tc.to, 1)
			if body == goodCase {
				t.Fatalf("the test didnt change the case, %q isnt in it", tc.from)
			}
			_, err := LoadCases(writeCase(t, "lb/aks-internal", body), today)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want one saying %q", err, tc.want)
			}
		})
	}
	// a case with no phase loads in the cases' format, a list value as its JSON, and is unscheduled, so the runner and the gate skip it
	us, err := LoadCases(writeCase(t, "identity/aks-wi-token", unscheduledCase), today)
	if err != nil || len(us) != 1 {
		t.Fatalf("the unscheduled case didnt load: %v", err)
	}
	if us[0].Unscheduled == "" || us[0].Expect.Source["mounted"] != `["app"]` || us[0].Expect.Source["expirationSeconds"] != "7200" {
		t.Errorf("unscheduled %q, source %v", us[0].Unscheduled, us[0].Expect.Source)
	}
	if sel, _ := SelectCases(us, "all", "", ""); len(sel) != 0 {
		t.Errorf("an unscheduled case was selected to run: %v", sel)
	}
	// it still needs the shape every case has, its evidence pinned and what it reads
	for name, change := range map[string][2]string{
		"no evidence":       {"    - Azure/azure-workload-identity@v1.6.3 pkg/webhook/webhook.go:384-395, 399-424 and 452-458\n", ""},
		"unpinned evidence": {"Azure/azure-workload-identity@v1.6.3 pkg", "Azure/azure-workload-identity pkg"},
		"no reads":          {"  target: [the translated Pod's token]\n", ""},
		"no translate":      {"translate:\n  targets: [eks]\n", ""},
	} {
		if _, err := LoadCases(writeCase(t, "identity/aks-wi-token", strings.Replace(unscheduledCase, change[0], change[1], 1)), today); err == nil {
			t.Errorf("an unscheduled case with %s loaded", name)
		}
	}

	// a source-only case takes nothing about a target, with a phase or without
	only := strings.Replace(goodCase, "meaning: same", "meaning: source-only", 1)
	only = strings.Replace(only, "  target: [the translated Service's load balancer]\n", "", 1)
	only = strings.Replace(only, "translate:\n  targets: [gke, eks/standard]\n", "", 1)
	if _, err := LoadCases(writeCase(t, "lb/aks-internal", only), today); err != nil {
		t.Fatalf("the source-only case didnt load: %v", err)
	}
	for name, add := range map[string][2]string{
		"expect.target":  {"  source: {exposure: internal}\n", "  source: {exposure: internal}\n  target: {exposure: internal}\n"},
		"expect.options": {"  source: {exposure: internal}\n", "  source: {exposure: internal}\n  options: {internal: {exposure: internal}}\n"},
		"translate":      {"meaning: source-only", "translate:\n  targets: [gke]\nmeaning: source-only"},
		"targetProbe":    {"probe: lb-exposure", "probe: lb-exposure\ntargetProbe: lb-exposure"},
	} {
		body := strings.Replace(only, add[0], add[1], 1)
		if body == only {
			t.Fatalf("%s: the test didnt change the case", name)
		}
		for phase, b := range map[string]string{"scheduled": body, "unscheduled": regexp.MustCompile(`(?m)^phase:.*\n`).ReplaceAllString(body, "")} {
			if _, err := LoadCases(writeCase(t, "lb/aks-internal", b), today); err == nil || !strings.Contains(err.Error(), "is source-only, so it takes no") {
				t.Errorf("a %s source-only case with %s: error %v, want it refused", phase, name, err)
			}
		}
	}

	// a case whose id isnt its directory is refused, so two cases never share an id
	if _, err := LoadCases(writeCase(t, "lb/other", goodCase), today); err == nil || !strings.Contains(err.Error(), "isnt its directory") {
		t.Errorf("error %v, want the id and directory mismatch", err)
	}
}

// check that the repository's own cases all load
func TestRepositoryCasesLoad(t *testing.T) {
	cs, err := LoadCases(filepath.Join("..", "cases"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) == 0 {
		t.Fatal("no cases")
	}
}

// check that a case expands into a run per target and per decision option, with the namespace filled in the feature
func TestExpand(t *testing.T) {
	c := &Case{ID: "lb/aks-unknown", Translate: &Translate{Targets: []string{"gke", "eks/standard"}, TargetNeeds: map[string][]string{"eks/standard": {"lbc"}},
		Decisions: map[string][]string{"exposure/{ns}/shop": {"internal", "external"}}}}
	rs := Expand(c, "abcd1234")
	if len(rs) != 4 {
		t.Fatalf("%d runs, want 4: %+v", len(rs), rs)
	}
	if rs[0].Key() != "lb/aks-unknown@gke+internal" || rs[3].Key() != "lb/aks-unknown@eks/standard+external" {
		t.Errorf("keys %s and %s", rs[0].Key(), rs[3].Key())
	}
	if rs[0].Feature != "exposure/sd-gt-abcd1234-lb-aks-unknown/shop" {
		t.Errorf("feature %s, want the namespace filled in", rs[0].Feature)
	}
	if len(rs[2].Needs) != 1 || rs[2].Needs[0] != "lbc" {
		t.Errorf("the eks/standard run needs %v, want lbc", rs[2].Needs)
	}
	if got := Expand(&Case{ID: "pr/x"}, "abcd1234"); got != nil {
		t.Errorf("a source-only case expands to %v", got)
	}
}

// check that namespaces stay within Kubernetes' 63 characters and two long ids never share one
func TestNamespace(t *testing.T) {
	a := Namespace("abcd1234", "lb/a-very-long-case-name-that-goes-on-and-on-and-on-one")
	b := Namespace("abcd1234", "lb/a-very-long-case-name-that-goes-on-and-on-and-on-two")
	if len(a) > 63 || len(b) > 63 || a == b || !strings.HasPrefix(a, Prefix("abcd1234")) {
		t.Errorf("namespaces %s and %s", a, b)
	}
	if Namespace("abcd1234", "lb/aks-internal") != "sd-gt-abcd1234-lb-aks-internal" {
		t.Error(Namespace("abcd1234", "lb/aks-internal"))
	}
	for _, bad := range []string{"", "abc", "ABCD1234", "abcd-1234", "abcdefghijklm"} {
		if CheckRunID(bad) == nil {
			t.Errorf("run id %q was taken", bad)
		}
	}
}

// check that cases select by cloud, touching the source or a target, by phase and by glob
func TestSelectCases(t *testing.T) {
	cs := []*Case{
		{ID: "lb/aks-internal", Phase: "1", Source: Source{Cloud: "azure"}, Translate: &Translate{Targets: []string{"gke"}}},
		{ID: "lb/eks-classless", Phase: "1", Source: Source{Cloud: "aws"}, Translate: &Translate{Targets: []string{"aks"}}},
		{ID: "ingress/gke-gce", Phase: "1b", Source: Source{Cloud: "gcp"}, Translate: &Translate{Targets: []string{"eks/standard"}}},
	}
	ids := func(cloud, phase, glob string) string {
		got, err := SelectCases(cs, cloud, phase, glob)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range got {
			out = append(out, c.ID)
		}
		return strings.Join(out, ",")
	}
	if got := ids("gcp", "", ""); got != "lb/aks-internal,ingress/gke-gce" {
		t.Errorf("gcp selects %s", got)
	}
	if got := ids("all", "1b", ""); got != "ingress/gke-gce" {
		t.Errorf("phase 1b selects %s", got)
	}
	if got := ids("all", "", "aks-*"); got != "lb/aks-internal" {
		t.Errorf("aks-* selects %s", got)
	}
	if got := ids("all", "", "lb/*"); got != "lb/aks-internal,lb/eks-classless" {
		t.Errorf("lb/* selects %s", got)
	}
}

// decisions is a translate-decisions.yaml as translate writes it
const decisions = `- feature: exposure/sd-gt-abcd1234-lb-aks-unknown/shop
  what: the Service's exposure value enabled isnt one translate knows
  options:
    - internal
    - external
  choose: ""
- feature: network/ranges
  what: the network ranges
  options: [keep, assign]
  default: keep
  choose: ""
`

// check that pending lists only the decisions with no choice and no default, and choose writes a choice the entry offers
func TestDecisions(t *testing.T) {
	p, err := Pending([]byte(decisions))
	if err != nil || len(p) != 1 || p[0] != "exposure/sd-gt-abcd1234-lb-aks-unknown/shop" {
		t.Fatalf("pending %v, %v", p, err)
	}
	out, err := Choose([]byte(decisions), "exposure/sd-gt-abcd1234-lb-aks-unknown/shop", "internal")
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := Pending(out); len(p) != 0 {
		t.Errorf("still pending after choosing, %v", p)
	}
	if !strings.Contains(string(out), "choose: internal") || !strings.Contains(string(out), "what: the network ranges") {
		t.Errorf("choose didnt keep the file as it was but the choice:\n%s", out)
	}
	if _, err := Choose([]byte(decisions), "exposure/sd-gt-abcd1234-lb-aks-unknown/shop", "public"); err == nil || !strings.Contains(err.Error(), "offers") {
		t.Errorf("an option the entry doesnt offer was taken, %v", err)
	}
	if _, err := Choose([]byte(decisions), "exposure/other/shop", "internal"); err == nil || !strings.Contains(err.Error(), "didnt ask") {
		t.Errorf("a decision translate didnt ask was taken, %v", err)
	}
}

// readTestFact reads a fact from testdata
func readTestFact(t *testing.T, name string) Fact {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var f Fact
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// check each normalizer row on a probe's answer, the API's value becomes the plain word
func TestNormalize(t *testing.T) {
	for _, tc := range []struct {
		file, probe string
		want        map[string]string
	}{
		{"aws-lb-internal.json", "", map[string]string{"exposure": "internal", "controller": "aws-load-balancer-controller", "address": "private", "class": "service.k8s.aws/nlb"}},
		{"aws-lb-internal.json", "idle-timeout", map[string]string{"exposure": "internal", "idle_timeout_seconds": "350"}},
		{"azure-lb-internal.json", "", map[string]string{"exposure": "internal", "controller": "cloud-provider-azure", "address": "private", "class": "none"}},
		{"azure-lb-internal.json", "idle-timeout", map[string]string{"exposure": "internal", "idle_timeout_seconds": "240"}},
		{"azure-lb-internal.json", "private-link", map[string]string{"exposure": "internal", "private_link": "true"}},
		{"gcp-lb-external.json", "", map[string]string{"exposure": "external", "controller": "gke", "address": "public"}},
		{"gcp-lb-external.json", "idle-timeout", map[string]string{"exposure": "external", "idle_timeout_seconds": "none"}},
		{"gcp-ingress-internal.json", "", map[string]string{"exposure": "internal", "controller": "ingress-gce", "address": "private"}},
	} {
		f := readTestFact(t, tc.file)
		if tc.probe != "" {
			f.Probe = tc.probe
		}
		got, err := Normalize(f)
		if err != nil {
			t.Errorf("%s %s: %v", tc.file, f.Probe, err)
			continue
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%s %s: %s=%s, want %s", tc.file, f.Probe, k, got[k], v)
			}
		}
	}
}

// check that a fact the normalizer cant trust fails instead of passing, a scheme no row maps, an internal load balancer with a public address, the legacy cloud provider
func TestNormalizeRefuses(t *testing.T) {
	f := readTestFact(t, "aws-lb-internal.json")
	f.Raw["elbv2"] = json.RawMessage(strings.Replace(string(f.Raw["elbv2"]), `"internal"`, `"internet-only"`, 1))
	if _, err := Normalize(f); err == nil || !strings.Contains(err.Error(), "no row maps") {
		t.Errorf("an unknown scheme gave %v", err)
	}
	f = readTestFact(t, "aws-lb-internal.json")
	f.Raw["address_ips"] = json.RawMessage(`["198.51.100.92"]`)
	if _, err := Normalize(f); err == nil || !strings.Contains(err.Error(), "public") {
		t.Errorf("an internal load balancer with a public address gave %v", err)
	}
	f = readTestFact(t, "aws-lb-internal.json")
	f.Raw["tagging"] = json.RawMessage(`{"ResourceTagMappingList":[{"ResourceARN":"arn:aws:elasticloadbalancing:us-east-2:000000000000:loadbalancer/abc","Tags":[{"Key":"kubernetes.io/service-name","Value":"sd-gt-abcd1234-lb-eks-scheme-internal/shop"}]}]}`)
	if _, err := Normalize(f); err == nil || !strings.Contains(err.Error(), "legacy cloud provider") {
		t.Errorf("a load balancer of the legacy cloud provider gave %v", err)
	}
	f = readTestFact(t, "gcp-lb-external.json")
	f.Error = "deadline of 600 seconds passed"
	if _, err := Normalize(f); err == nil {
		t.Error("a fact with an error normalized")
	}
	if _, err := classifyAddresses([]string{"10.0.0.1", "203.0.113.9"}); err == nil {
		t.Error("a mix of private and public addresses classified")
	}
}

// check the kind-served reading, a kind discovery doesnt list is not served, a listed one served when its dry-run ran or a webhook refused it,
// a listed one whose dry-run failed otherwise, or a fact with no discovery, is an error
func TestNormalizeKindServed(t *testing.T) {
	fact := func(discovery string, exit int, out string) Fact {
		raw := map[string]json.RawMessage{}
		if discovery != "" {
			raw["discovery"] = json.RawMessage(discovery)
		}
		if exit >= 0 {
			e, _ := json.Marshal(exit)
			o, _ := json.Marshal(out)
			raw["dry_run_exit"], raw["dry_run_output"] = e, o
		}
		return Fact{Probe: "kind-served", Cloud: "azure", Raw: raw}
	}
	served := `[{"apiVersion": "cloud.google.com/v1", "kind": "BackendConfig", "served": true}]`
	unserved := `[{"apiVersion": "cloud.google.com/v1", "kind": "BackendConfig", "served": false}]`
	noMatch := `error: resource mapping not found for name: "shop": no matches for kind "BackendConfig" in version "cloud.google.com/v1"` + "\nensure CRDs are installed first"
	for name, tc := range map[string]struct {
		f    Fact
		want string
	}{
		"served, dry-run ran":                  {fact(served, 0, "backendconfig.cloud.google.com/shop created (server dry run)"), "true"},
		"served, a webhook refused it":         {fact(served, 1, `Error from server: admission webhook "vtargetgroupbinding.elbv2.k8s.aws" denied the request: unable to get target group`), "true"},
		"not in discovery, no dry-run":         {fact(unserved, -1, ""), "false"},
		"served, dry-run couldnt connect":      {fact(served, 1, "Unable to connect to the server: dial tcp: i/o timeout"), ""},
		"served, but the dry-run found none":   {fact(served, 1, noMatch), ""},
		"no discovery, only the no-match text": {fact("", 1, noMatch), ""},
		"discovery names no kind":              {fact(`[]`, 0, ""), ""},
		"discovery says neither":               {fact(`[{"apiVersion": "v1", "kind": "Service"}]`, 0, ""), ""},
	} {
		got, err := Normalize(tc.f)
		if tc.want == "" {
			if err == nil {
				t.Errorf("%s read as %v, want an error", name, got)
			}
			continue
		}
		if err != nil || got["served"] != tc.want {
			t.Errorf("%s read as %v %v, want served=%s", name, got, err, tc.want)
		}
	}
}

// check that Kinds lists each kind once in order, and DropKinds keeps only the objects of kinds not dropped, empty when none is left
func TestKindsAndDropKinds(t *testing.T) {
	in := "apiVersion: cloud.google.com/v1\nkind: BackendConfig\nmetadata:\n  name: shop\n---\napiVersion: v1\nkind: Service\nmetadata:\n  name: web\n---\n" +
		"apiVersion: cloud.google.com/v1\nkind: BackendConfig\nmetadata:\n  name: api\n"
	got, err := Kinds([]byte(in))
	if want := []GVK{{"cloud.google.com/v1", "BackendConfig"}, {"v1", "Service"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Kinds gave %v %v, want %v", got, err, want)
	}
	out, err := DropKinds([]byte(in), []GVK{{"cloud.google.com/v1", "BackendConfig"}})
	if err != nil || strings.Contains(string(out), "BackendConfig") || !strings.Contains(string(out), "name: web") {
		t.Errorf("DropKinds gave %q %v", out, err)
	}
	if out, err := DropKinds([]byte(in), []GVK{{"cloud.google.com/v1", "BackendConfig"}, {"v1", "Service"}}); err != nil || len(out) != 0 {
		t.Errorf("dropping every kind gave %q %v, want nothing", out, err)
	}
	if _, err := Kinds([]byte("metadata:\n  name: x\n")); err == nil {
		t.Error("a document with no apiVersion or kind gave kinds")
	}
}

// fact takes a probe, a cloud and normalized-looking answers for a finalizer probe, the simplest fact to judge with
func finalizerFact(cloud string, stuck bool) Fact {
	b, _ := json.Marshal(stuck)
	return Fact{Probe: "finalizer", Cloud: cloud, Raw: map[string]json.RawMessage{"present_after_delete": b}}
}

// check each judging path, a source the cloud disagrees with, same, a silent difference, expected, a declared loss and a decision option
func TestJudge(t *testing.T) {
	azure := readTestFact(t, "azure-lb-internal.json")
	gcp := readTestFact(t, "gcp-lb-external.json")
	c := &Case{ID: "lb/aks-internal", Probe: "lb-exposure", Meaning: MeaningSame, Expect: Expect{Source: map[string]string{"exposure": "internal"}, Evidence: []string{"e"}},
		Translate: &Translate{Targets: []string{"gke"}}}
	r := Expand(c, "abcd1234")[0]
	if res := Judge(c, r, azure, azure, ""); res.Status != StatusPass {
		t.Errorf("same with the same target: %s %s", res.Status, res.Detail)
	}
	if res := Judge(c, r, azure, gcp, ""); res.Status != StatusFail || !strings.Contains(res.Detail, "silent difference") {
		t.Errorf("a silent difference: %s %s", res.Status, res.Detail)
	}
	wrong := *c
	wrong.Expect.Source = map[string]string{"exposure": "external"}
	if res := Judge(&wrong, r, azure, azure, ""); res.Status != StatusFail || !strings.Contains(res.Detail, "our model of the cloud is wrong") {
		t.Errorf("a source the cloud disagrees with: %s %s", res.Status, res.Detail)
	}
	// a declared loss passes only when the target shows exactly the loss and the README says it
	loss := &Case{ID: "lb/aks-private-link", Probe: "private-link", Meaning: MeaningDeclaredLoss, Compare: []string{"exposure", "private_link"},
		Loss: &Loss{Field: "private_link", Readme: "Private Link service", Target: "false"}, Expect: Expect{Source: map[string]string{"private_link": "true"}},
		Translate: &Translate{Targets: []string{"gke"}}}
	src := azure
	src.Probe = "private-link"
	tgt := gcp
	tgt.Probe = "private-link"
	tgt.Raw["service_attachments"] = json.RawMessage(`[]`)
	lr := Expand(loss, "abcd1234")[0]
	if res := Judge(loss, lr, src, tgt, "The Azure Private Link service isnt built"); res.Status != StatusFail || !strings.Contains(res.Detail, "beyond the declared loss") {
		t.Errorf("a loss plus an exposure change: %s %s", res.Status, res.Detail)
	}
	tgtInternal := tgt
	tgtInternal.Raw = map[string]json.RawMessage{}
	for k, v := range tgt.Raw {
		tgtInternal.Raw[k] = v
	}
	tgtInternal.Raw["forwarding_rules"] = json.RawMessage(strings.Replace(string(tgt.Raw["forwarding_rules"]), `"EXTERNAL"`, `"INTERNAL"`, 1))
	tgtInternal.Raw["service"] = json.RawMessage(strings.Replace(string(tgt.Raw["service"]), "203.0.113.7", "10.128.0.9", 1))
	if res := Judge(loss, lr, src, tgtInternal, "The Azure Private Link service isnt built"); res.Status != StatusDeclaredLoss {
		t.Errorf("exactly the declared loss: %s %s", res.Status, res.Detail)
	}
	if res := Judge(loss, lr, src, tgtInternal, "nothing about it"); res.Status != StatusFail || !strings.Contains(res.Detail, "README doesnt say") {
		t.Errorf("a loss the README doesnt say: %s %s", res.Status, res.Detail)
	}
	if res := Judge(loss, lr, src, src, "Private Link service"); res.Status != StatusFail || !strings.Contains(res.Detail, "declared but the target kept") {
		t.Errorf("a declared loss the target doesnt show: %s %s", res.Status, res.Detail)
	}
	other := *loss
	other.Loss = &Loss{Field: "private_link", Readme: "Private Link service", Target: "maybe"}
	if res := Judge(&other, lr, src, tgtInternal, "Private Link service"); res.Status != StatusFail || !strings.Contains(res.Detail, "where the declared loss says maybe") {
		t.Errorf("a loss to another value than declared: %s %s", res.Status, res.Detail)
	}
	// expected and decision options
	fin := &Case{ID: "lb/finalizer-foreign", Probe: "finalizer", Meaning: MeaningExpected, Expect: Expect{Source: map[string]string{"stuck": "true"}, Target: map[string]string{"stuck": "false"}},
		Translate: &Translate{Targets: []string{"gke"}}}
	fr := Expand(fin, "abcd1234")[0]
	if res := Judge(fin, fr, finalizerFact("azure", true), finalizerFact("gcp", false), ""); res.Status != StatusPass {
		t.Errorf("expected: %s %s", res.Status, res.Detail)
	}
	if res := Judge(fin, fr, finalizerFact("azure", true), finalizerFact("gcp", true), ""); res.Status != StatusFail {
		t.Errorf("expected and not built: %s %s", res.Status, res.Detail)
	}
	dec := &Case{ID: "lb/aks-unknown", Probe: "lb-exposure", Meaning: MeaningExpected, Expect: Expect{Source: map[string]string{"exposure": "internal"},
		Options: map[string]map[string]string{"internal": {"exposure": "internal"}, "external": {"exposure": "external"}}},
		Translate: &Translate{Targets: []string{"gke"}, Decisions: map[string][]string{"exposure/{ns}/shop": {"internal", "external"}}}}
	runs := Expand(dec, "abcd1234")
	if res := Judge(dec, runs[0], azure, gcp, ""); res.Status != StatusFail || !strings.Contains(res.Detail, "choosing internal") {
		t.Errorf("an option that built the other: %s %s", res.Status, res.Detail)
	}
	if res := Judge(dec, runs[1], azure, gcp, ""); res.Status != StatusPass {
		t.Errorf("an option that built what it says: %s %s", res.Status, res.Detail)
	}
}

// check that results.tsv reads back, that a skipped case covers nothing and that the release check fails on a skip or a missing case
func TestReport(t *testing.T) {
	two := &Translate{Targets: []string{"gke", "aks"}}
	cs := []*Case{{ID: "lb/a", Covers: []string{"LB1"}, Translate: two}, {ID: "lb/b", Covers: []string{"LB2"}, Translate: &Translate{Targets: []string{"gke"}}}, {ID: "lb/c", Covers: []string{"LB3"}}}
	rs := []Result{
		{Case: "lb/a", Run: "lb/a@gke", Status: StatusPass, Source: map[string]string{"exposure": "internal"}, Evidence: []string{"x\ty"}},
		{Case: "lb/a", Run: "lb/a@aks", Status: StatusDeclaredLoss},
		{Case: "lb/b", Run: "lb/b@gke", Status: StatusSkipped, Detail: "needs internal-elb-subnets"},
	}
	var buf bytes.Buffer
	if err := WriteTSV(&buf, rs); err != nil {
		t.Fatal(err)
	}
	back, err := ReadTSV(&buf)
	if err != nil || len(back) != 3 || back[2].Detail != "needs internal-elb-subnets" {
		t.Fatalf("read back %+v, %v", back, err)
	}
	if got := strings.Join(Covered(cs, rs), ","); got != "LB1" {
		t.Errorf("covered %s, want LB1 alone, a skip covers nothing", got)
	}
	err = ReleaseCheck(cs, rs)
	if err == nil || !strings.Contains(err.Error(), "lb/b lb/b@gke skipped") || !strings.Contains(err.Error(), "lb/c - has no result") {
		t.Errorf("release check %v", err)
	}
	if err := ReleaseCheck(cs[:1], rs[:2]); err != nil {
		t.Errorf("a clean run failed the release check, %v", err)
	}
	// a case with one run key missing covers nothing and fails the release check
	if got := Covered(cs[:1], rs[:1]); len(got) != 0 {
		t.Errorf("a case missing its aks run covered %v", got)
	}
	if err := ReleaseCheck(cs[:1], rs[:1]); err == nil || !strings.Contains(err.Error(), "lb/a lb/a@aks has no result") {
		t.Errorf("a missing run key passed the release check, %v", err)
	}
	if s := Summarize(rs); s.String() != "1 passed, 1 declared losses, 0 failed, 1 skipped" {
		t.Error(s)
	}
}

// check that the sweep picks only the run's resources, never another run's or the fixture's, refuses a run id that could match everything, and keeps Azure to its node group
func TestSweepSelect(t *testing.T) {
	aws := `{"ResourceTagMappingList":[
 {"ResourceARN":"arn:aws:elasticloadbalancing:us-east-2:0:targetgroup/k8s-a/1","Tags":[{"Key":"service.k8s.aws/stack","Value":"sd-gt-abcd1234-lb-x/shop"}]},
 {"ResourceARN":"arn:aws:elasticloadbalancing:us-east-2:0:loadbalancer/net/k8s-a/2","Tags":[{"Key":"service.k8s.aws/stack","Value":"sd-gt-abcd1234-lb-x/shop"},{"Key":"elbv2.k8s.aws/cluster","Value":"sd-aws-fixture-eks"}]},
 {"ResourceARN":"arn:aws:ec2:us-east-2:0:volume/vol-1","Tags":[{"Key":"kubernetes.io/created-for/pvc/namespace","Value":"sd-gt-abcd1234-st-y"}]},
 {"ResourceARN":"arn:aws:elasticloadbalancing:us-east-2:0:loadbalancer/net/k8s-b/3","Tags":[{"Key":"service.k8s.aws/stack","Value":"sd-gt-abcd12345-lb-x/shop"}]},
 {"ResourceARN":"arn:aws:elasticloadbalancing:us-east-2:0:loadbalancer/net/k8s-c/4","Tags":[{"Key":"service.k8s.aws/stack","Value":"kube-system/ingress"},{"Key":"elbv2.k8s.aws/cluster","Value":"sd-aws-fixture-eks"}]},
 {"ResourceARN":"arn:aws:ec2:us-east-2:0:security-group/sg-1","Tags":[{"Key":"elbv2.k8s.aws/cluster","Value":"sd-aws-fixture-eks"}]}]}`
	got, err := SweepSelect(SweepInput{Cloud: "aws", Run: "abcd1234", Listing: []byte(aws)})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range got {
		ids = append(ids, l.Kind+" "+l.ID[strings.LastIndex(l.ID, ":")+1:])
	}
	if strings.Join(ids, ",") != "load-balancer loadbalancer/net/k8s-a/2,target-group targetgroup/k8s-a/1,disk volume/vol-1" {
		t.Errorf("aws picked %v", ids)
	}
	gcp := `[{"kind":"compute#forwardingRule","selfLink":"https://compute/projects/p/regions/r/forwardingRules/a1","description":"{\"kubernetes.io/service-name\":\"sd-gt-abcd1234-lb-x/shop\"}"},
 {"kind":"compute#forwardingRule","selfLink":"https://compute/projects/p/regions/r/forwardingRules/a2","description":"{\"kubernetes.io/service-name\":\"default/web\"}"},
 {"kind":"compute#disk","selfLink":"https://compute/projects/p/zones/z/disks/pvc-1","description":"{\"kubernetes.io/created-for/pvc/namespace\":\"sd-gt-abcd1234-st-y\"}"},
 {"kind":"compute#healthCheck","selfLink":"https://compute/projects/p/global/healthChecks/k8s-1","description":"not json"}]`
	got, err = SweepSelect(SweepInput{Cloud: "gcp", Run: "abcd1234", Listing: []byte(gcp)})
	if err != nil || len(got) != 2 || got[0].Kind != "forwarding-rule" || got[1].Kind != "disk" {
		t.Errorf("gcp picked %+v, %v", got, err)
	}
	azure := `{"lbs":[],"nsgs":[],"resources":[{"id":"/subscriptions/s/resourceGroups/MC_fixture/providers/Microsoft.Network/publicIPAddresses/ip1","type":"Microsoft.Network/publicIPAddresses","tags":{"k8s-azure-service":"sd-gt-abcd1234-lb-x/shop"}},
 {"id":"/subscriptions/s/resourceGroups/MC_fixture/providers/Microsoft.Network/publicIPAddresses/ip2","type":"Microsoft.Network/publicIPAddresses","tags":{"k8s-azure-service":"sd-gt-abcd1234-lb-x/shop,argocd/server"}},
 {"id":"/subscriptions/s/resourceGroups/MC_fixture/providers/Microsoft.Compute/disks/pvc-1","type":"Microsoft.Compute/disks","tags":{"kubernetes.io-created-for-pvc-namespace":"sd-gt-abcd1234-st-y"}}]}`
	got, err = SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(azure), NodeRG: "MC_fixture", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy})
	if err != nil || len(got) != 2 || !strings.HasSuffix(got[0].ID, "/ip1") || got[1].Kind != "disk" {
		t.Errorf("azure picked %+v, %v, an address another Service shares must stay", got, err)
	}
	outside := strings.Replace(azure, "resourceGroups/MC_fixture/providers/Microsoft.Compute", "resourceGroups/setdrift-fixtures-rg/providers/Microsoft.Compute", 1)
	if _, err := SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(outside), NodeRG: "MC_fixture", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy}); err == nil || !strings.Contains(err.Error(), "isnt in") {
		t.Errorf("a tagged resource outside the node group gave %v", err)
	}
	// a resource of the node group's name in another subscription than the fixture's isnt in it
	otherSub := strings.Replace(azure, "/subscriptions/s/resourceGroups/MC_fixture/providers/Microsoft.Compute", "/subscriptions/t/resourceGroups/MC_fixture/providers/Microsoft.Compute", 1)
	if _, err := SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(otherSub), NodeRG: "MC_fixture", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy}); err == nil || !strings.Contains(err.Error(), "isnt in") {
		t.Errorf("a tagged resource in the node group's name in another subscription gave %v", err)
	}
	// the node group is taken by what manages it, never its name, so a custom name passes and a group another cluster or nothing manages doesnt
	custom := strings.ReplaceAll(azure, "resourceGroups/MC_fixture/", "resourceGroups/setdrift-fixture-nodes-rg/")
	if got, err := SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(custom), NodeRG: "setdrift-fixture-nodes-rg", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy}); err != nil || len(got) != 2 {
		t.Errorf("a custom-named node group the fixture manages picked %+v, %v", got, err)
	}
	other := "/subscriptions/s/resourceGroups/setdrift-platform-rg/providers/Microsoft.ContainerService/managedClusters/platform"
	for what, in := range map[string]SweepInput{
		"managed by another cluster":        {NodeRG: "setdrift-fixture-nodes-rg", ClusterID: fixtureID, NodeRGManagedBy: other},
		"managed by nothing":                {NodeRG: "setdrift-fixture-nodes-rg", ClusterID: fixtureID},
		"managed by a child of the fixture": {NodeRG: "setdrift-fixture-nodes-rg", ClusterID: fixtureID, NodeRGManagedBy: fixtureID + "/agentPools/nodes"},
		"the cluster's own group":           {NodeRG: "setdrift-fixtures-rg", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy},
		"the e2e group":                     {NodeRG: "setdrift-e2e-testing-rg", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy},
		"with no cluster id":                {NodeRG: "setdrift-fixture-nodes-rg"},
		"with a cluster id that isnt AKS":   {NodeRG: "setdrift-fixture-nodes-rg", ClusterID: other + "/x", NodeRGManagedBy: other + "/x"},
		"with no group":                     {ClusterID: fixtureID, NodeRGManagedBy: fixtureBy},
	} {
		in.Cloud, in.Run, in.Listing = "azure", "abcd1234", []byte(custom)
		if _, err := SweepSelect(in); err == nil {
			t.Errorf("a node group %s was taken", what)
		}
	}
	// a resource whose id only names the node group further along its path isnt in it
	deeper := strings.Replace(azure, "/subscriptions/s/resourceGroups/MC_fixture/providers/Microsoft.Compute/disks/pvc-1",
		"/subscriptions/s/resourceGroups/setdrift-fixtures-rg/providers/x/resourceGroups/MC_fixture/providers/Microsoft.Compute/disks/pvc-1", 1)
	if _, err := SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(deeper), NodeRG: "MC_fixture", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy}); err == nil || !strings.Contains(err.Error(), "isnt in") {
		t.Errorf("a resource naming the node group only further along its id gave %v", err)
	}
	// Azure gives a type in either case, a lower case one is still the kind the guard deletes, never other
	lowered := strings.Replace(azure, `"type":"Microsoft.Compute/disks"`, `"type":"microsoft.compute/disks"`, 1)
	if got, err := SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(lowered), NodeRG: "MC_fixture", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy}); err != nil || len(got) != 2 || got[1].Kind != "disk" {
		t.Errorf("a lower case disk type picked %+v, %v, want a disk", got, err)
	}
	if _, err := SweepSelect(SweepInput{Cloud: "aws", Listing: []byte(aws)}); err == nil {
		t.Error("an empty run id was taken, it would match every run")
	}
	testSweepBlindSpots(t)
}

// fixtureID is the fixture's id as az aks show gives it, fixtureBy its node group's managedBy, the same id in Azure's other casing
const (
	fixtureID = "/subscriptions/s/resourcegroups/setdrift-fixtures-rg/providers/Microsoft.ContainerService/managedClusters/setdrift-fixture"
	fixtureBy = "/subscriptions/s/resourceGroups/setdrift-fixtures-rg/providers/microsoft.containerservice/managedClusters/setdrift-fixture"
)

// testSweepBlindSpots checks the sweep finds what a tag on the namespace doesnt name, and refuses what it cant delete
func testSweepBlindSpots(t *testing.T) {
	const uid = "5f6e7d8c-1111-4111-8111-00000000000b"
	// the LBName of the uid, a and its first 31 hex digits, as k8s.io/cloud-provider DefaultLoadBalancerName cuts it to 32 characters
	fe := "a5f6e7d8c11114111811100000000000"
	if LBName(uid) != fe {
		t.Fatalf("LBName gave %s, want %s", LBName(uid), fe)
	}
	rg := "/subscriptions/s/resourceGroups/MC_fixture/providers/Microsoft.Network/"
	azure := `{"resources":[{"id":"` + rg + `privateLinkServices/pls1","type":"Microsoft.Network/privateLinkServices","tags":{"k8s-azure-owner-service":"sd-gt-abcd1234-lb-x/shop"}}],
 "lbs":[{"id":"` + rg + `loadBalancers/kubernetes-internal","frontendIPConfigurations":[{"name":"` + fe + `"},{"name":"aother"},{"name":"` + fe + `9"}],"loadBalancingRules":[{"name":"` + fe + `-TCP-80"},{"name":"` + fe + `-snet-internal-TCP-443"},{"name":"` + fe + `0-TCP-80"}],"probes":[{"name":"` + fe + `-TCP-80"}]}],
 "nsgs":[{"id":"` + rg + `networkSecurityGroups/aks-agentpool-nsg","securityRules":[
  {"name":"k8s-azure-lb_allow_IPv4_0123abcd","destinationAddressPrefixes":["10.224.0.7","10.224.0.9"]},
  {"name":"k8s-azure-lb_allow_IPv4_4567ef01","destinationAddressPrefix":"10.224.0.8"},
  {"name":"owner-rule","destinationAddressPrefix":"10.224.0.7"}]}]}`
	got, err := SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(azure), NodeRG: "MC_fixture", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy, UIDs: []string{uid}, IPs: []string{"10.224.0.7"}})
	var kinds []string
	for _, l := range got {
		kinds = append(kinds, l.Kind)
	}
	if err != nil || strings.Join(kinds, ",") != "private-link-service,lb-rule,lb-rule,lb-probe,lb-frontend,nsg-rule" || !strings.HasSuffix(got[len(got)-1].ID, "|rule|k8s-azure-lb_allow_IPv4_0123abcd") {
		t.Errorf("azure picked %v, %v, want the Private Link service and the Service's own parts of the shared load balancer", kinds, err)
	}
	if _, err := SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(`{"resources":[]}`), NodeRG: "MC_fixture", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy}); err == nil {
		t.Error("an azure listing without its load balancers read as nothing left")
	}
	if _, err := SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", Listing: []byte(`{"resources":[],"lbs":[]}`), NodeRG: "MC_fixture", ClusterID: fixtureID, NodeRGManagedBy: fixtureBy}); err == nil {
		t.Error("an azure listing without its security groups read as nothing left")
	}
	gcp := `[{"name":"k8s2-um-abc","selfLink":"https://compute/projects/p/global/urlMaps/k8s2-um-abc","description":""},
 {"name":"k8s2-tp-abc","selfLink":"https://compute/projects/p/global/targetHttpProxies/k8s2-tp-abc","description":"{\"kubernetes.io/ingress-name\": \"sd-gt-abcd1234-in-x/shop\"}"},
 {"name":"k8s1-neg","selfLink":"https://compute/projects/p/zones/z/networkEndpointGroups/k8s1-neg","description":"{\"cluster-uid\":\"c\",\"namespace\":\"sd-gt-abcd1234-in-x\",\"service-name\":\"shop\",\"port\":\"80\"}"},
 {"name":"k8s1-sa-1","selfLink":"https://compute/projects/p/regions/r/serviceAttachments/k8s1-sa-1","description":"{\"k8sResource\":\"/namespaces/sd-gt-abcd1234-lb-x/serviceattachments/shop\"}"},
 {"name":"k8s1-sa-2","selfLink":"https://compute/projects/p/regions/r/serviceAttachments/k8s1-sa-2","description":"{\"k8sResource\":\"/namespaces/default/serviceattachments/shop\"}"},
 {"name":"k8s1-other-neg","selfLink":"https://compute/projects/p/zones/z/networkEndpointGroups/k8s1-other-neg","description":"{\"namespace\":\"default\"}"},
 {"name":"k8s2-um-other","selfLink":"https://compute/projects/p/global/addresses/k8s2-um-other","description":""},
 {"name":"k8s2-um-abc","selfLink":"https://compute/projects/p/global/backendServices/k8s2-um-abc","description":""},
 {"name":"k8s-fw-a5f6e7d8c11114111811100000000000","selfLink":"https://compute/projects/p/global/firewalls/k8s-fw-a5f6e7d8c11114111811100000000000","description":""}]`
	got, err = SweepSelect(SweepInput{Cloud: "gcp", Run: "abcd1234", Listing: []byte(gcp), UIDs: []string{uid}, Names: map[string][]string{"url-map": {"k8s2-um-abc"}, "target-proxy": {"k8s2-um-other"}}})
	kinds = nil
	for _, l := range got {
		kinds = append(kinds, l.Kind)
	}
	if err != nil || strings.Join(kinds, ",") != "service-attachment,target-proxy,url-map,neg,firewall" {
		t.Errorf("gcp picked %v, %v", kinds, err)
	}
	unknown := `[{"name":"x","selfLink":"https://compute/projects/p/global/sslCertificates/x","description":"{\"kubernetes.io/ingress-name\":\"sd-gt-abcd1234-in-x/shop\"}"}]`
	if _, err := SweepSelect(SweepInput{Cloud: "gcp", Run: "abcd1234", Listing: []byte(unknown)}); err == nil || !strings.Contains(err.Error(), "cant delete") {
		t.Errorf("a resource of a kind the sweep cant delete gave %v", err)
	}
	aws := `{"ResourceTagMappingList":[{"ResourceARN":"arn:aws:elasticloadbalancing:us-east-2:0:loadbalancer/net/auto/1","Tags":[{"Key":"eks:eks-cluster-name","Value":"sd-gt-abcd1234-auto"}]},
 {"ResourceARN":"arn:aws:ec2:us-east-2:0:security-group/sg-2","Tags":[{"Key":"eks:eks-cluster-name","Value":"sd-gt-abcd1234-auto"}]},
 {"ResourceARN":"arn:aws:elasticloadbalancing:us-east-2:0:loadbalancer/net/fixture/2","Tags":[{"Key":"eks:eks-cluster-name","Value":"sd-aws-fixture-eks"}]}]}`
	got, err = SweepSelect(SweepInput{Cloud: "aws", Run: "abcd1234", Listing: []byte(aws), AutoCluster: "sd-gt-abcd1234-auto", Fixture: "sd-aws-fixture-eks"})
	if err != nil || len(got) != 1 || !strings.HasSuffix(got[0].ID, "net/auto/1") {
		t.Errorf("aws auto mode picked %+v, %v, want its load balancer and never its shared security group", got, err)
	}
	if _, err := SweepSelect(SweepInput{Cloud: "aws", Run: "abcd1234", Listing: []byte(aws), AutoCluster: "sd-aws-fixture-eks", Fixture: "sd-aws-fixture-eks"}); err == nil {
		t.Error("the fixture was swept as an Auto Mode cluster of the run")
	}
	// a cluster eks-auto.sh made for a 6-way run is the run's own too, its load balancers swept by its tag
	e2eAuto := strings.ReplaceAll(aws, "sd-gt-abcd1234-auto", "setdrift-e2e-auto-12310130000a1b")
	got, err = SweepSelect(SweepInput{Cloud: "aws", Run: "abcd1234", Listing: []byte(e2eAuto), AutoCluster: "setdrift-e2e-auto-12310130000a1b", Fixture: "sd-aws-fixture-eks"})
	if err != nil || len(got) != 1 || !strings.HasSuffix(got[0].ID, "net/auto/1") {
		t.Errorf("an eks-auto.sh cluster picked %+v, %v, want its load balancer only", got, err)
	}
	for _, c := range []string{"sd-gt-auto", "sd-gt-abcd9999-auto", "prod-cluster", "setdrift-e2e-auto-", "setdrift-e2e-auto-shop", "setdrift-e2e-137"} {
		if _, err := SweepSelect(SweepInput{Cloud: "aws", Run: "abcd1234", Listing: []byte(aws), AutoCluster: c, Fixture: "sd-aws-fixture-eks"}); err == nil || !strings.Contains(err.Error(), "isnt the run's own") {
			t.Errorf("the Auto Mode cluster %s, not named for the run, gave %v", c, err)
		}
	}
	refs := `{"ResourceTagMappingList":[{"ResourceARN":"arn:aws:ec2:us-east-2:0:security-group/sg-run","Tags":[{"Key":"ingress.k8s.aws/stack","Value":"sd-gt-abcd1234-in-x/shop"}]}],
 "SecurityGroupRefs":[{"GroupId":"sg-node","ReferencedGroupId":"sg-run"},{"GroupId":"sg-node","ReferencedGroupId":"sg-other"}]}`
	got, err = SweepSelect(SweepInput{Cloud: "aws", Run: "abcd1234", Listing: []byte(refs)})
	if err != nil || len(got) != 2 || got[0].Kind != "security-group" || got[1].Kind != "sg-rule" || got[1].ID != "sg-node|sg-run" || !FoundOnly[got[1].Kind] {
		t.Errorf("aws node group rules picked %+v, %v, want the rule for the run's group only, found only", got, err)
	}
}

// check LBName cuts a and the uid to 32 characters as k8s.io/cloud-provider@v0.37.4 cloud.go:89-98 does, and OwnsPart takes only that name and its dashed parts
func TestLBName(t *testing.T) {
	const uid = "0f9e8d7c-6b5a-4938-a271-605f4e3d2c1b"
	lb := LBName(uid)
	if lb != "a0f9e8d7c6b5a4938a271605f4e3d2c1" || len(lb) != 32 {
		t.Fatalf("LBName gave %s", lb)
	}
	// the frontend, a rule on a subnet, an IPv6 rule and its probe, as cloud-provider-azure@v1.37.7 azure_standard.go:286-303 names them
	for _, n := range []string{lb, lb + "-TCP-443", lb + "-snet-a-TCP-80", lb + "-TCP-80-IPv6"} {
		if !OwnsPart(n, lb) {
			t.Errorf("%s isnt owned by %s", n, lb)
		}
	}
	for _, n := range []string{lb[:31], lb + "b-TCP-80", "x" + lb} {
		if OwnsPart(n, lb) {
			t.Errorf("%s was owned by %s", n, lb)
		}
	}
}

// check a record reads uids, addresses and kind-scoped names, and refuses static ips and names of other forms
func TestParseRecord(t *testing.T) {
	var in SweepInput
	err := ParseRecord(&in, []byte("uid 5f6e7d8c-1111-4111-8111-00000000000b\nip 10.224.0.7\nname url-map k8s2-um-abc\nname target-proxy k8s2-tp-abc\n\n"))
	if err != nil || len(in.UIDs) != 1 || len(in.IPs) != 1 || in.Names["url-map"][0] != "k8s2-um-abc" || in.Names["target-proxy"][0] != "k8s2-tp-abc" {
		t.Errorf("record read %+v, %v", in, err)
	}
	for _, bad := range []string{"name k8s2-um-abc", "name address my-reserved-ip", "name url-map shop-map", "ip not-an-ip", "static-ip x", "name static-ip k8s2-x"} {
		if err := ParseRecord(&SweepInput{}, []byte(bad)); err == nil {
			t.Errorf("record line %q was taken", bad)
		}
	}
}

// check that preflight skips a case whose capability is off with the reason, fails at a release instead, and estimates the cost
func TestPlan(t *testing.T) {
	cs := []*Case{
		{ID: "lb/eks-internal", Probe: "lb-exposure", Dir: "cases/lb/eks-internal", Source: Source{Cloud: "aws", Cluster: "fixture", Needs: []string{"lbc", "internal-elb-subnets"}, Manifest: "source.yaml"},
			Translate: &Translate{Targets: []string{"aks"}}},
		{ID: "lb/aks-bare", Probe: "lb-exposure", Dir: "cases/lb/aks-bare", Source: Source{Cloud: "azure", Cluster: "fixture", Manifest: "source.yaml"},
			Translate: &Translate{Targets: []string{"gke", "eks/standard"}, TargetNeeds: map[string][]string{"eks/standard": {"lbc"}}}},
	}
	caps := Capabilities{"aws": {"fixture": {"lbc"}}, "azure": {"fixture": nil}, "gcp": {"fixture": nil}}
	plan, err := Plan(cs, "abcd1234", caps, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan[0].Skipped != "needs internal-elb-subnets" {
		t.Errorf("skipped %q", plan[0].Skipped)
	}
	if len(plan[1].Runs) != 2 || plan[1].Deadline != 600 {
		t.Errorf("runs %+v deadline %d", plan[1].Runs, plan[1].Deadline)
	}
	// the manifest is absolute whether the cases folder was given relative or absolute, so run.sh never joins it onto a folder
	wd, _ := os.Getwd()
	if want := filepath.Join(wd, "cases/lb/aks-bare/source.yaml"); plan[1].Manifest != want {
		t.Errorf("manifest %q, want %q", plan[1].Manifest, want)
	}
	cs[1].Dir = filepath.Join(wd, "cases/lb/aks-bare")
	if again, _ := Plan(cs, "abcd1234", caps, false); again[1].Manifest != plan[1].Manifest {
		t.Errorf("an absolute case folder gave manifest %q", again[1].Manifest)
	}
	caps["aws"]["fixture"] = nil
	plan, _ = Plan(cs, "abcd1234", caps, false)
	if plan[1].SkippedRuns["lb/aks-bare@eks/standard"] != "needs lbc" {
		t.Errorf("skipped runs %v", plan[1].SkippedRuns)
	}
	if _, err := Plan(cs, "abcd1234", caps, true); err == nil || !strings.Contains(err.Error(), "at a release nothing is skipped") {
		t.Errorf("a release plan with skips gave %v", err)
	}
	delete(caps, "gcp")
	plan, _ = Plan(cs, "abcd1234", caps, false)
	if !strings.Contains(plan[1].SkippedRuns["lb/aks-bare@gke"], "gcp fixture cluster up") {
		t.Errorf("a cloud thats not up gave %v", plan[1].SkippedRuns)
	}
	est := Estimate(plan)
	if est["azure"] <= 0 || est["aws"] != 0 {
		t.Errorf("estimate %v", est)
	}
	if CheckCredit(1.0, 1.5) == nil || CheckCredit(1.0, 2.5) != nil {
		t.Error("the credit check doesnt keep twice the estimate")
	}
}

// check that the gate fails on a new family, a cover of a family thats gone, an old waiver, a group not run whole, a pending entry already covered, and strict mode
func TestGate(t *testing.T) {
	tr := &Translate{Targets: []string{"gke"}}
	cs := []*Case{{ID: "lb/a", Covers: []string{"LB1", "aks/translate/loadBalancer/annotation"}, Source: Source{Cloud: "azure"}, Translate: tr}}
	base := GateInput{
		Families: []string{"aks/translate/loadBalancer/annotation", "aks/translate/storage/hdd"},
		IDs:      []string{"LB1", "ST1"},
		Cases:    cs,
		Pending:  []PendingEntry{{Name: "aks/translate/storage/hdd", Phase: "2"}, {Name: "ST1", Phase: "2"}},
		Now:      today,
		Read:     map[string][]string{"lb/a": {"aks/translate/loadBalancer/annotation", "aks/translate/loadBalancer/default"}},
	}
	reasons := func(in GateInput) string {
		var out []string
		for _, r := range Gate(in) {
			if !strings.HasPrefix(r, "row ") {
				out = append(out, r)
			}
		}
		return strings.Join(out, "\n")
	}
	if r := reasons(base); r != "" {
		t.Fatalf("the base passes the gate, but:\n%s", r)
	}
	in := base
	in.Families = append(cloneStrings(base.Families), "aks/translate/storage/ultra")
	if r := reasons(in); !strings.Contains(r, "aks/translate/storage/ultra has no case and no dated waiver") {
		t.Errorf("a new family:\n%s", r)
	}
	// an unscheduled case proves nothing, so what only it covers has no case
	in = base
	in.Cases = []*Case{{ID: "lb/a", Covers: []string{"LB1", "aks/translate/loadBalancer/annotation"}, Source: Source{Cloud: "azure"}, Translate: tr, Unscheduled: "no phase"}}
	if r := reasons(in); !strings.Contains(r, "LB1 has no case") {
		t.Errorf("an unscheduled case counted as cover:\n%s", r)
	}
	in = base
	in.Cases = []*Case{{ID: "lb/a", Covers: []string{"LB1", "aks/translate/loadBalancer/annotation", "aks/translate/loadBalancer/gone"}, Source: Source{Cloud: "azure"}, Translate: tr}}
	if r := reasons(in); !strings.Contains(r, "covers aks/translate/loadBalancer/gone, which no longer exists") {
		t.Errorf("a cover of a gone family:\n%s", r)
	}
	in = base
	in.Pending = []PendingEntry{{Name: "ST1", Phase: "2"}}
	in.Waivers = []Waiver{{Covers: []string{"aks/translate/storage/hdd"}, Evidence: []string{"https://learn.microsoft.com/en-us/azure/virtual-machines/disks-types read 2026-08-01"}}}
	if r := reasons(in); !strings.Contains(r, "more than 90 days ago") {
		t.Errorf("an old waiver:\n%s", r)
	}
	in.Waivers[0].Evidence = []string{"https://learn.microsoft.com/en-us/azure/virtual-machines/disks-types read 2026-12-01"}
	if r := reasons(in); r != "" {
		t.Errorf("a fresh waiver:\n%s", r)
	}
	in.Waivers[0].Evidence = nil
	if r := reasons(in); !strings.Contains(r, "no pinned evidence") {
		t.Errorf("a waiver with no evidence:\n%s", r)
	}
	in = base
	in.Families = append(cloneStrings(base.Families), "aks/translate/loadBalancer/default")
	in.Cases = []*Case{{ID: "lb/a", Covers: []string{"LB1", "aks/translate/loadBalancer/*"}, Members: []string{"aks/translate/loadBalancer/annotation"}, Source: Source{Cloud: "azure"}, Translate: tr}}
	if r := reasons(in); !strings.Contains(r, "covers group aks/translate/loadBalancer/* but runs") {
		t.Errorf("a group not run whole:\n%s", r)
	}
	in.Cases[0].Members = []string{"aks/translate/loadBalancer/default", "aks/translate/loadBalancer/annotation"}
	if r := reasons(in); r != "" {
		t.Errorf("a group run whole:\n%s", r)
	}
	in = base
	in.Pending = append(clonePending(base.Pending), PendingEntry{Name: "LB1", Phase: "1"})
	if r := reasons(in); !strings.Contains(r, "pending.yaml lists LB1, which case lb/a covers") {
		t.Errorf("a pending entry already covered:\n%s", r)
	}
	in = base
	in.Strict, in.Release = true, "v0.7.0"
	if r := reasons(in); !strings.Contains(r, "strict: ST1 is pending") {
		t.Errorf("strict with pending entries:\n%s", r)
	}
	in.Pending = []PendingEntry{{Name: "aks/translate/storage/hdd", Phase: "2", Approved: "v0.7.0"}, {Name: "ST1", Phase: "2", Approved: "v0.7.0"}}
	if r := reasons(in); r != "" {
		t.Errorf("strict with every entry approved:\n%s", r)
	}
}

// check that a cover counts only for a family the case's own run reads or writes, derived from its source and its targets, as a family
// and as a group of it, a source-only case translating nothing and a case translating for other platforms both fail
func TestGateCoverTiedToRun(t *testing.T) {
	// a source-only case with targets, which the loader refuses, still translates nothing, so the gate doesnt lean on the loader
	srcOnly := func() *Case {
		return &Case{Source: Source{Cloud: "aws"}, Meaning: MeaningSourceOnly, Translate: &Translate{Targets: []string{"gke"}}}
	}
	toGKE := func() *Case {
		return &Case{Source: Source{Cloud: "gcp"}, Meaning: MeaningSame, Translate: &Translate{Targets: []string{"gke/autopilot"}}}
	}
	toAKS := func() *Case {
		return &Case{Source: Source{Cloud: "aws"}, Meaning: MeaningSame, Translate: &Translate{Targets: []string{"aks"}}}
	}
	for _, c := range []struct {
		name string
		c    func() *Case
		f    string
		ok   bool
	}{
		// a source-only case reads its own platform's markers, keys, variants and cloud, and translates nothing
		{"source-only, own keys", srcOnly, "keys/eks/annotation/acme.com/shop", true},
		{"source-only, own markers", srcOnly, "eks/markers/serviceAnnotationPrefixes", true},
		{"source-only, own variant", srcOnly, "eks/variants/auto-mode", true},
		{"source-only, own cloud", srcOnly, "clouds/aws/instanceTypes", true},
		{"source-only, own translate table", srcOnly, "eks/translate/defaultClass/tier", false},
		{"source-only, own source default", srcOnly, "eks/translate/loadBalancer/idleTimeout/sourceDefault", false},
		{"source-only, another platform's translate", srcOnly, "gke/translate/loadBalancer/internal", false},
		{"source-only, another platform's keys", srcOnly, "keys/aks/annotation/acme.com/shop", false},
		{"source-only, another cloud", srcOnly, "clouds/gcp/instanceTypes", false},
		{"source-only, a decision", srcOnly, "decision/exposure", false},
		{"source-only, a handler", srcOnly, "handler/Service", false},
		// a case from GKE to GKE reads and writes only GKE's tables
		{"gke to gke, gke translate", toGKE, "gke/translate/loadBalancer/internal", true},
		{"gke to gke, eks translate", toGKE, "eks/translate/ingress/internal", false},
		{"gke to gke, eks variant", toGKE, "eks/variants/auto-mode", false},
		{"gke to gke, aws cloud", toGKE, "clouds/aws/identity/annotation", false},
		{"gke to gke, a decision", toGKE, "decision/exposure", true},
		{"gke to gke, a handler", toGKE, "handler/Service", true},
		{"gke to gke, foreign keys it strips", toGKE, "keys/eks/annotation/acme.com/shop", true},
		{"gke to gke, foreign markers", toGKE, "aks/markers/finalizerPrefixes", true},
		// a case from EKS to AKS reads EKS's table and writes AKS's, never GKE's
		{"eks to aks, source translate table", toAKS, "eks/translate/loadBalancer/idleTimeout/sourceDefault", true},
		{"eks to aks, target translate table", toAKS, "aks/translate/loadBalancer/idleTimeout/set", true},
		{"eks to aks, target cloud", toAKS, "clouds/azure/identity/annotation", true},
		{"eks to aks, gke translate table", toAKS, "gke/translate/loadBalancer/internal", false},
		{"eks to aks, gke variant", toAKS, "gke/variants/autopilot", false},
		// a target written with its variant is its platform's
		{"gke to gke/autopilot, gke variant", toGKE, "gke/variants/autopilot", true},
	} {
		for _, cv := range []string{c.f, path.Dir(c.f) + "/*"} {
			k := c.c()
			k.ID, k.Covers, k.Members = "lb/a", []string{cv, "LB1"}, []string{c.f}
			var got []string
			for _, r := range Gate(GateInput{Families: []string{c.f}, IDs: []string{"LB1"}, Cases: []*Case{k}, Now: today, Read: map[string][]string{"lb/a": {c.f}}}) {
				if !strings.HasPrefix(r, "row ") {
					got = append(got, r)
				}
			}
			r := strings.Join(got, "\n")
			if c.ok && r != "" {
				t.Errorf("%s, %s: want no reason, got:\n%s", c.name, cv, r)
			}
			if !c.ok && (!strings.Contains(r, "case lb/a covers "+c.f+", ") || !strings.Contains(r, c.f+" has no case")) {
				t.Errorf("%s, %s: a cover the run cant exercise counted:\n%s", c.name, cv, r)
			}
		}
	}
}

// check that a family the run could read still needs reads.yaml to say it did, for this case and written the same
func TestGateCoverNeedsARead(t *testing.T) {
	f := "eks/translate/loadBalancer/idleTimeout/sourceDefault"
	c := &Case{ID: "lb/a", Covers: []string{f, "LB1"}, Source: Source{Cloud: "aws"}, Meaning: MeaningSame, Translate: &Translate{Targets: []string{"aks"}}}
	for name, read := range map[string]map[string][]string{
		"no reads":        nil,
		"none for it":     {"lb/a": nil},
		"another case's":  {"lb/b": {f}},
		"another family":  {"lb/a": {"eks/translate/loadBalancer/idleTimeout/default"}},
		"written another": {"lb/a": {f + "/"}},
	} {
		r := strings.Join(Gate(GateInput{Families: []string{f}, IDs: []string{"LB1"}, Cases: []*Case{c}, Now: today, Read: read}), "\n")
		if !strings.Contains(r, f+", which the case's run never reads") || !strings.Contains(r, f+" has no case") {
			t.Errorf("%s: the cover counted:\n%s", name, r)
		}
	}
}

// check that a cover written another way than its family, with a slash more or less, a space, another case or a group of no member, names no family
// and fails the gate, never counts for the family it looks like
func TestGateCoverForms(t *testing.T) {
	f := "keys/eks/annotation/alb.ingress.kubernetes.io/"
	for _, cv := range []string{"keys/eks/annotation/alb.ingress.kubernetes.io", f + "/", " " + f, "KEYS/eks/annotation/alb.ingress.kubernetes.io/", "keys/eks/annotation/alb.*"} {
		c := &Case{ID: "lb/a", Covers: []string{cv, "LB1"}, Source: Source{Cloud: "aws"}, Meaning: MeaningSame, Translate: &Translate{Targets: []string{"gke"}}}
		r := strings.Join(Gate(GateInput{Families: []string{f}, IDs: []string{"LB1"}, Cases: []*Case{c}, Now: today}), "\n")
		if !strings.Contains(r, f+" has no case") || !(strings.Contains(r, "no longer exists") || strings.Contains(r, "matches no family") || strings.Contains(r, "but runs")) {
			t.Errorf("%q counted for %s:\n%s", cv, f, r)
		}
	}
}

// check that every normalization row is checked by the repository's cases, and that a row no case checks fails
func TestGateRows(t *testing.T) {
	cs, err := LoadCases(filepath.Join("..", "cases"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range gateRows(cs) {
		t.Error(r)
	}
	if r := gateRows(nil); len(r) != len(Rows) {
		t.Errorf("with no cases %d rows fail, want all %d", len(r), len(Rows))
	}
	// an unscheduled case is never run, so it checks no row
	for _, c := range cs {
		c.Unscheduled = "no phase"
	}
	if r := gateRows(cs); len(r) != len(Rows) {
		t.Errorf("with every case unscheduled %d rows fail, want all %d", len(r), len(Rows))
	}
}

// check that a source-only case with a target answer marks no normalization row, even one the loader never saw
func TestGateRowsSourceOnly(t *testing.T) {
	for _, r := range Rows {
		meaning := r.Meaning
		cloud := r.Cloud
		if cloud == "*" {
			cloud = "aws"
		}
		fact := map[string]string{r.Field: meaning}
		c := &Case{ID: "lb/a", Probe: r.Probe, Meaning: MeaningSourceOnly, Source: Source{Cloud: cloud}, Expect: Expect{Source: fact, Target: fact}}
		if rowChecked(r, []*Case{c}) {
			t.Errorf("row %s %s %s=%s is checked by a source-only case with expect.target", r.Probe, r.Cloud, r.Field, r.Meaning)
		}
		c.Expect = Expect{Options: map[string]map[string]string{"internal": fact}}
		if rowChecked(r, []*Case{c}) {
			t.Errorf("row %s %s %s=%s is checked by a source-only case with expect.options", r.Probe, r.Cloud, r.Field, r.Meaning)
		}
	}
}

// check that the catalog comparison passes a matching shape and fails a wrong one, an action missing and a flag missing
func TestCatalogCompare(t *testing.T) {
	c := Claims{
		Instances: []InstanceClaim{{Cloud: "aws", Name: "m6a.large", VCPU: 2, MemoryGi: 8, Arch: "amd64"}, {Cloud: "gcp", Name: "e2-standard-2", VCPU: 2, MemoryGi: 8}, {Cloud: "azure", Name: "Standard_D2as_v7", VCPU: 4, MemoryGi: 8}},
		Actions:   []ActionClaim{{Cloud: "aws", ID: "object-read", Action: "s3:GetObject"}, {Cloud: "gcp", ID: "object-read", Action: "storage.objects.got"}},
		Flags:     []FlagClaim{{Command: "az aks create", Flag: "--node-provisioning-mode"}},
	}
	a := Answers{
		Instances: map[string]json.RawMessage{
			"aws/m6a.large":          json.RawMessage(`{"InstanceTypes":[{"VCpuInfo":{"DefaultVCpus":2},"MemoryInfo":{"SizeInMiB":8192},"ProcessorInfo":{"SupportedArchitectures":["x86_64"]}}]}`),
			"gcp/e2-standard-2":      json.RawMessage(`{"guestCpus":2,"memoryMb":8192}`),
			"azure/Standard_D2as_v7": json.RawMessage(`[{"capabilities":[{"name":"vCPUs","value":"2"},{"name":"MemoryGB","value":"8"}]}]`),
		},
		Actions: map[string][]string{"aws": {"S3:GetObject"}, "gcp": {"storage.objects.get"}},
		Help:    map[string]string{"az aks create": "--network-plugin\n--node-provisioning-mode"},
	}
	var fails []string
	for _, r := range CatalogCompare(c, a) {
		if r.Status == StatusFail {
			fails = append(fails, r.Run)
		}
	}
	if strings.Join(fails, ",") != "azure/Standard_D2as_v7,gcp/object-read/storage.objects.got" {
		t.Errorf("failed %v", fails)
	}
}

// check that an overlay moves into the run's namespace with the run's label, Namespace objects go, and another namespace is refused
func TestRenamespace(t *testing.T) {
	in := "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: sd-gt-abcd1234-lb-x\n---\napiVersion: v1\nkind: Service\nmetadata:\n  name: shop\n  namespace: sd-gt-abcd1234-lb-x\n  annotations:\n    setdrift.io/translation: ta2g-1\n"
	out, err := Renamespace([]byte(in), "sd-gt-abcd1234-lb-x", "sd-gt-abcd1234-lb-x-internal", "abcd1234")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "kind: Namespace") || !strings.Contains(s, "namespace: sd-gt-abcd1234-lb-x-internal") || !strings.Contains(s, "setdrift.io/e2e-run: abcd1234") || !strings.Contains(s, "ta2g-1") {
		t.Errorf("renamespaced:\n%s", s)
	}
	if _, err := Renamespace([]byte("kind: ConfigMap\nmetadata:\n  name: x\n  namespace: kube-system\n"), "sd-gt-abcd1234-lb-x", "sd-gt-abcd1234-lb-x-1", "abcd1234"); err == nil {
		t.Error("an object of kube-system was moved")
	}
	if _, err := Renamespace([]byte(in), "sd-gt-abcd1234-lb-x", "default", "abcd1234"); err == nil {
		t.Error("a namespace outside the run was taken")
	}
	// a cluster-scoped object, or one with no namespace, is refused, it would outlive the run's namespaces
	for name, doc := range map[string]string{
		"a cluster-scoped kind": "kind: IngressClass\nmetadata:\n  name: shop\n",
		"no namespace":          "kind: Service\nmetadata:\n  name: shop\n",
		"an unknown kind":       "kind: ClusterRole\nmetadata:\n  name: shop\n  namespace: sd-gt-abcd1234-lb-x\n",
	} {
		if _, err := Renamespace([]byte(doc), "sd-gt-abcd1234-lb-x", "sd-gt-abcd1234-lb-x-1", "abcd1234"); err == nil {
			t.Errorf("%s was let through", name)
		}
	}
}

// check that a source manifest holds only namespaced kinds and names no namespace
func TestCheckSourceManifest(t *testing.T) {
	if err := CheckSourceManifest([]byte("apiVersion: v1\nkind: Service\nmetadata:\n  name: shop\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\n")); err != nil {
		t.Errorf("a Service and a ConfigMap: %v", err)
	}
	for name, doc := range map[string]string{
		"a namespace":           "kind: Service\nmetadata:\n  name: shop\n  namespace: default\n",
		"a cluster-scoped kind": "kind: StorageClass\nmetadata:\n  name: shop\n",
		"a Namespace":           "kind: Namespace\nmetadata:\n  name: shop\n",
		"a mounted claim":       "kind: Pod\nmetadata:\n  name: shop\nspec:\n  volumes:\n  - name: data\n    persistentVolumeClaim:\n      claimName: shop\n",
		"a StatefulSet":         "kind: StatefulSet\nmetadata:\n  name: shop\n",
		"nothing":               "# only a comment\n",
		"an Ingress with tls":   "kind: Ingress\nmetadata:\n  name: shop\nspec:\n  tls:\n  - secretName: shop\n",
		"a pre-shared cert":     "kind: Ingress\nmetadata:\n  name: shop\n  annotations:\n    ingress.gcp.kubernetes.io/pre-shared-cert: shop\n",
	} {
		if err := CheckSourceManifest([]byte(doc)); err == nil {
			t.Errorf("%s was let through", name)
		}
	}
}

// cloneStrings copies a string slice so a test case doesnt change the base
func cloneStrings(s []string) []string { return append([]string(nil), s...) }

// clonePending copies a pending slice so a test case doesnt change the base
func clonePending(s []PendingEntry) []PendingEntry { return append([]PendingEntry(nil), s...) }

// check GCP's Private Link reading over each way an attachment names what it fronts, and each answer that cant be read
func TestGCPServiceAttachment(t *testing.T) {
	const at = "https://www.googleapis.com/compute/v1/projects/shop/regions/us-central1/"
	rule := gcpForwardingRule{Name: "fr", SelfLink: at + "forwardingRules/fr"}
	to := func(target string) string {
		return `[{"selfLink":"` + at + `serviceAttachments/shop","targetService":"` + target + `"}]`
	}
	for _, c := range []struct {
		name, raw, want string
		rules           []gcpForwardingRule
	}{
		{"none", `[]`, "false", nil},
		{"the rule's", to(at + "forwardingRules/fr"), "true", nil},
		{"the rule's, from projects", to("projects/shop/regions/us-central1/forwardingRules/fr"), "true", nil},
		{"the rule's, the beta API", to("https://compute.googleapis.com/compute/beta/projects/shop/regions/us-central1/forwardingRules/fr"), "true", nil},
		{"another rule's", to(at + "forwardingRules/fr2"), "false", nil},
		{"the same name in another region", to("projects/shop/regions/europe-west1/forwardingRules/fr"), "false", nil},
		{"the second of two rules", to(at + "forwardingRules/fr"), "true", []gcpForwardingRule{{Name: "udp", SelfLink: at + "forwardingRules/udp"}, rule}},
		{"no target", `[{"selfLink":"x"}]`, "", nil},
		{"a target that is no URL", to("fr"), "", nil},
		{"a rule with no selfLink", to(at + "forwardingRules/fr"), "", []gcpForwardingRule{{Name: "fr"}}},
		{"the cluster's objects", `{"items":[{"spec":{"resourceRef":{"kind":"Service","name":"shop"}}}]}`, "", nil},
		{"null", `null`, "", nil},
		{"missing", ``, "", nil},
	} {
		rules := c.rules
		if rules == nil {
			rules = []gcpForwardingRule{rule}
		}
		f := Fact{Cloud: "gcp", Probe: "private-link", Raw: map[string]json.RawMessage{}}
		if c.raw != "" {
			f.Raw["service_attachments"] = json.RawMessage(c.raw)
		}
		got, err := gcpServiceAttachment(f, rules)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
	for _, raw := range []string{`{}`, `{"ServiceConfigurations":null}`} {
		f := Fact{Cloud: "aws", Probe: "private-link", Raw: map[string]json.RawMessage{"endpoint_services": json.RawMessage(raw)}}
		if got, err := awsEndpointService(f, awsLoadBalancer{}); err == nil {
			t.Errorf("an AWS answer of %s reads as %s", raw, got)
		}
	}
}

// check a case cant expect a source class its own manifest sets, over each way a manifest writes it, only one the cluster gives
func TestExpectedClassComesFromTheCluster(t *testing.T) {
	for _, c := range []struct {
		name, manifest, class string
		ok                    bool
	}{
		{"set, the same", "kind: Service\nspec:\n  loadBalancerClass: acme.com/shop\n", "acme.com/shop", false},
		{"set, another", "kind: Service\nspec:\n  loadBalancerClass: acme.com/shop\n", "acme.com/other", false},
		{"set, none expected", "kind: Service\nspec:\n  loadBalancerClass: acme.com/shop\n", "none", false},
		{"set in flow style", "{kind: Service, spec: {loadBalancerClass: \"acme.com/shop\"}}\n", "acme.com/shop", false},
		{"set in a later document", "kind: ConfigMap\n---\nkind: Service\nspec: {loadBalancerClass: acme.com/shop}\n", "acme.com/shop", false},
		{"not set", "kind: Service\nspec: {type: LoadBalancer}\n", "acme.com/shop", true},
		{"empty", "kind: Service\nspec: {loadBalancerClass: \"\"}\n", "acme.com/shop", true},
		{"null", "kind: Service\nspec: {loadBalancerClass: null}\n", "none", true},
		{"in a comment", "kind: Service\n# loadBalancerClass: acme.com/shop\nspec: {}\n", "acme.com/shop", true},
		{"set, class not expected", "kind: Service\nspec: {loadBalancerClass: acme.com/shop}\n", "", true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "source.yaml"), []byte(c.manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		k := &Case{Dir: dir, Source: Source{Manifest: "source.yaml"}, Expect: Expect{Source: Values{}}}
		if c.class != "" {
			k.Expect.Source["class"] = c.class
		}
		if err := k.checkCopied(); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// targetJudged are the target fields each scheduled case judges, written out by hand from the cases on 72968d2b, less the ones round 17 took out,
// storage's proof, the harness's own label, and the aks cases' claim_phase, which any unbound claim shows, so a case that starts or stops judging a field
// changes this table, and the declarations in probes.go are checked against it, never the other way round
var targetJudged = map[string][]string{
	"ingress/eks-alb-default": {"exposure"}, "ingress/eks-alb-internet-facing": {"exposure"}, "ingress/gke-class-on-eks": {"class_exists", "controller"},
	"ingress/gke-foreign-alb-key": {"exposure"}, "ingress/gke-gce-external": {"exposure"}, "ingress/gke-gce-internal": {"exposure"},
	"lb/aks-bare": {"exposure"}, "lb/aks-bare-target-defaults": {"exposure"}, "lb/aks-foreign-gke-key": {"exposure"}, "lb/aks-health-probe-setting": {"exposure"},
	"lb/aks-idle-ten-minutes": {"exposure", "idle_timeout_seconds"}, "lb/aks-internal": {"exposure"}, "lb/aks-automatic-internal": {"exposure"}, "lb/aks-internal-capital-true": {"exposure"},
	"lb/aks-internal-target-defaults": {"exposure"}, "lb/aks-private-link": {"exposure", "private_link"}, "lb/aks-unknown-value-decision": {"exposure"},
	"lb/eks-auto-mode-to-standard": {"exposure"}, "lb/eks-classless-default": {"exposure"}, "lb/eks-foreign-azure-key": {"exposure"}, "lb/eks-foreign-gke-key": {"exposure"},
	"lb/eks-idle-to-aks": {"exposure", "idle_timeout_seconds"}, "lb/eks-nlb-class-conflict": {"exposure"}, "lb/eks-scheme-internal": {"exposure"},
	"lb/eks-scheme-internet-facing": {"exposure"}, "lb/eks-to-auto-mode": {"exposure"}, "lb/eks-type-external-default": {"exposure"}, "lb/eks-type-nlb-webhook": {"exposure"},
	"lb/finalizer-foreign": {"stuck"}, "lb/finalizer-foreign-azure": {"stuck"}, "lb/finalizer-foreign-gke": {"stuck"}, "lb/gke-backendconfig-kind": {"served"},
	"lb/gke-bare": {"exposure"}, "lb/gke-class-asked": {"exposure"}, "lb/gke-class-regional-internal": {"exposure"}, "lb/gke-foreign-aws-key": {"exposure"},
	"lb/gke-foreign-azure-port-key": {"exposure"}, "lb/aks-foreign-aws-key": {"exposure"}, "lb/aks-foreign-aws-legacy-key": {"exposure"},
	"lb/gke-foreign-aws-legacy-key": {"exposure"}, "lb/gke-foreign-azure-key": {"exposure"}, "lb/eks-classic-idle-key-on-nlb": {"exposure", "idle_timeout_seconds"},
	"lb/eks-idle-below-aks-min": {"exposure", "idle_timeout_seconds"}, "lb/eks-idle-rounds-up": {"exposure", "idle_timeout_seconds"}, "lb/gke-internal": {"exposure"}, "lb/gke-internal-uppercase": {"exposure"}, "lb/gke-legacy-key": {"exposure"},
	"storage/aks-default-class-to-eks": {"binding"}, "storage/aks-premium-v2-claim": {"binding"},
	"storage/eks-gp3-to-aks": {"caching", "claim_phase", "disk_after_delete", "disk_type", "driver", "iops", "pod_phase", "throughput"},
}

// neverJudged are the fields read back from what the run applied, or filled in by the harness, written out by hand, so a declaration that turns one observed fails
var neverJudged = map[string][]string{
	"storage-class":     {"claim_class", "class_exists", "provisioner", "parameters", "disk_type", "binding_mode", "proof"},
	"storage-provision": {"claim_class", "reclaim_policy", "proof"},
	"lb-exposure":       {"class", "controller"},
	"ingress-exposure":  {"controller"},
}

// check each scheduled case judges just the fields the table says, and loads, so every one of them is declared observed
func TestTargetJudgedTable(t *testing.T) {
	cs, err := LoadCases(filepath.Join("..", "cases"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range cs {
		if c.Phase == "" || c.Meaning == MeaningSourceOnly {
			continue
		}
		seen[c.ID] = true
		if got := slices.Sorted(maps.Keys(c.judgedTarget())); !slices.Equal(got, targetJudged[c.ID]) {
			t.Errorf("%s judges %v, the table says %v", c.ID, got, targetJudged[c.ID])
		}
	}
	for id := range targetJudged {
		if !seen[id] {
			t.Errorf("%s is in the table but isnt a scheduled case that judges a target", id)
		}
	}
}

// check every case of the table fails to load once a field it judges loses its observed source, made applied, made harness, or left with none,
// so the guard rests on the declarations, and no field is judged by default
func TestRemovedSourceFailsLoading(t *testing.T) {
	cs, err := LoadCases(filepath.Join("..", "cases"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		for _, f := range targetJudged[c.ID] {
			tp := c.TargetProbeName()
			for _, o := range []Origin{FromApplied, FromHarness, ""} {
				p := Probes[tp]
				was := p.Fields[f]
				p.Fields[f] = o
				_, err := LoadCase(filepath.Join(c.Dir, "case.yaml"), time.Now())
				p.Fields[f] = was
				if err == nil || !strings.Contains(err.Error(), f) {
					t.Errorf("%s loaded with %s's %s declared %q: %v", c.ID, tp, f, o, err)
				}
			}
		}
	}
}

// check a case never judges a field the run applied or the harness fills in, by expect.target, expect.options, a same or declared-loss compare,
// a loss, an also run or a target probe, by the hand-written table, not the declarations
func TestTargetFieldsComeFromTheCloud(t *testing.T) {
	for name, fields := range neverJudged {
		for _, f := range fields {
			if !Probes[name].Has(f) {
				t.Fatalf("probe %s doesnt read %s", name, f)
			}
			for _, c := range []struct {
				how string
				k   Case
			}{
				{"expect.target", Case{Probe: name, Meaning: MeaningExpected, Expect: Expect{Target: Values{f: "x"}}}},
				{"expect.options", Case{Probe: name, Meaning: MeaningExpected, Expect: Expect{Options: map[string]map[string]string{"a": {f: "x"}}}}},
				{"a same compare", Case{Probe: name, Meaning: MeaningSame, Compare: []string{f}}},
				{"a declared loss", Case{Probe: name, Meaning: MeaningDeclaredLoss, Loss: &Loss{Field: f}}},
				{"an also run", Case{Probe: name, Meaning: MeaningExpected, Compare: []string{f}, Also: []map[string]any{{"meaning": MeaningSame}}}},
				{"a target probe", Case{Probe: "kind-served", TargetProbe: name, Meaning: MeaningExpected, Expect: Expect{Target: Values{f: "x"}}}},
			} {
				if err := c.k.checkSelfRead(); err == nil || !strings.Contains(err.Error(), " "+f+" (") {
					t.Errorf("%s %s by %s: %v", name, f, c.how, err)
				}
			}
		}
	}
	// an expected case's compare isnt judged, only its expect.target
	if err := (&Case{Probe: "storage-class", Meaning: MeaningExpected, Compare: []string{"disk_type"}}).checkSelfRead(); err != nil {
		t.Errorf("an expected case's compare was judged: %v", err)
	}
}

// check a probe field with no source, or one that isnt known, fails every case's loading
func TestUndeclaredSourceFailsLoading(t *testing.T) {
	saved := Probes
	t.Cleanup(func() { Probes = saved })
	for _, o := range []Origin{"", "guessed"} {
		Probes = maps.Clone(saved)
		Probes["sd-test"] = Probe{Fields: map[string]Origin{"a": o}, Class: "pod"}
		_, err := LoadCase(filepath.Join("..", "cases", "lb", "aks-bare", "case.yaml"), time.Now())
		Probes = saved
		if err == nil || !strings.Contains(err.Error(), "declares no known source") {
			t.Errorf("a field declared %q loaded: %v", o, err)
		}
	}
	if err := CheckProbes(); err != nil {
		t.Error(err)
	}
}

// check the guard fails the storage cases as they were before round 16, each judging fields read back from the translation's claim and class
func TestOldStorageCasesFail(t *testing.T) {
	for id, old := range map[string]Values{
		"storage/aks-default-class-to-eks": {"claim_class": "general-ssd", "claim_phase": "Pending", "class_exists": "true", "provisioner": "ebs.csi.aws.com", "disk_type": "gp3", "binding_mode": "WaitForFirstConsumer"},
		"storage/aks-premium-v2-claim":     {"claim_class": "managed-csi-premium-v2", "claim_phase": "Pending", "class_exists": "true", "provisioner": "ebs.csi.aws.com", "disk_type": "gp3", "binding_mode": "WaitForFirstConsumer"},
		"storage/eks-gp3-to-aks":           {"claim_class": "gp3", "claim_phase": "Bound", "driver": "disk.csi.azure.com", "disk_type": "PremiumV2_LRS", "reclaim_policy": "Delete", "proof": "provisioned"},
	} {
		k, err := LoadCase(filepath.Join("..", "cases", id, "case.yaml"), time.Now())
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		k.Expect.Target = old
		err = k.checkSelfRead()
		if err == nil {
			t.Errorf("%s with its old target loaded", id)
			continue
		}
		for f := range old {
			if bad := slices.Contains(neverJudged[k.TargetProbeName()], f); bad != strings.Contains(err.Error(), " "+f+" (") {
				t.Errorf("%s: %s judged %v: %v", id, f, bad, err)
			}
		}
	}
}

// check a plan counts the vCPUs a case adds on GCP over each way it gets there, Autopilot as source or target, extra pools, and none else
func TestPlanCountsGCPVCPUs(t *testing.T) {
	caps := Capabilities{"gcp": {"fixture": {"n4-pool"}, "autopilot": {"n4-pool"}}, "aws": {"fixture": {"n4-pool"}, "auto-mode": nil}}
	for _, c := range []struct {
		name, cloud, cluster string
		needs, targets       []string
		targetNeeds          map[string][]string
		want                 int
	}{
		{"fixture to fixture", "gcp", "fixture", nil, []string{"aks"}, nil, 0},
		{"autopilot source", "gcp", "autopilot", nil, nil, nil, 2},
		{"autopilot target from aws", "aws", "fixture", nil, []string{"gke/autopilot"}, nil, 2},
		{"autopilot both ways", "gcp", "autopilot", nil, []string{"gke/autopilot"}, nil, 2},
		// with an Autopilot cluster up, a gke target gets its Autopilot sibling, see Siblings
		{"a gke target and its autopilot sibling", "aws", "fixture", nil, []string{"gke"}, nil, 2},
		{"a pool on the source", "gcp", "fixture", []string{"n4-pool"}, nil, nil, 2},
		{"a pool on the target", "aws", "fixture", nil, []string{"gke"}, map[string][]string{"gke": {"n4-pool"}}, 2},
		{"a pool named twice", "gcp", "fixture", []string{"n4-pool"}, []string{"gke"}, map[string][]string{"gke": {"n4-pool"}}, 2},
		{"a pool and autopilot", "gcp", "fixture", []string{"n4-pool"}, []string{"gke/autopilot"}, nil, 4},
		{"a pool need on aws", "aws", "fixture", []string{"n4-pool"}, []string{"aks"}, nil, 0},
		{"a skipped source", "gcp", "autopilot", []string{"missing"}, nil, nil, 0},
	} {
		k := &Case{ID: "lb/a", Probe: "lb-exposure", Source: Source{Cloud: c.cloud, Cluster: c.cluster, Needs: c.needs}}
		if c.targets != nil {
			k.Translate = &Translate{Targets: c.targets, TargetNeeds: c.targetNeeds}
		}
		p, err := Plan([]*Case{k}, "abcd1234", caps, false)
		if err != nil {
			t.Fatal(err)
		}
		if p[0].GCPExtraVCPUs != c.want {
			t.Errorf("%s: %d vCPUs, want %d, %+v", c.name, p[0].GCPExtraVCPUs, c.want, p[0])
		}
		if ap := strings.Contains(c.name, "autopilot"); p[0].GCPAutopilot != ap && p[0].Skipped == "" {
			t.Errorf("%s: autopilot %v, want %v", c.name, p[0].GCPAutopilot, ap)
		}
	}
}

// check every fixture target gets an Automatic sibling on its own cloud, with its choice, answers and the needs Automatic can have,
// and a case that already targets the Automatic cluster gets none for it
func TestSiblings(t *testing.T) {
	k := &Case{ID: "lb/a", Probe: "lb-exposure", Source: Source{Cloud: "azure", Cluster: "fixture"}, Translate: &Translate{
		Targets:     []string{"eks/standard", "aks", "gke", "gke/autopilot"},
		TargetNeeds: map[string][]string{"eks/standard": {"lbc", "internal-elb-subnets"}, "gke": {"proxy-only-subnet"}},
		Decisions:   map[string][]string{"exposure/{ns}/shop": {"internal", "external"}},
	}}
	got := map[string]Run{}
	for _, r := range Siblings(k, "abcd1234") {
		got[r.Key()] = r
	}
	want := []string{"lb/a@eks/auto-mode+internal", "lb/a@eks/auto-mode+external", "lb/a@aks/automatic+internal", "lb/a@aks/automatic+external"}
	if len(got) != len(want) {
		t.Fatalf("got %d siblings, want %d: %v", len(got), len(want), got)
	}
	for _, w := range want {
		r, ok := got[w]
		if !ok {
			t.Fatalf("no sibling %s in %v", w, got)
		}
		if !r.Automatic || r.Feature != "exposure/sd-gt-abcd1234-lb-a/shop" {
			t.Errorf("%s: %+v", w, r)
		}
	}
	if n := got["lb/a@eks/auto-mode+internal"].Needs; !slices.Equal(n, []string{"internal-elb-subnets"}) {
		t.Errorf("auto-mode needs %v, want only internal-elb-subnets, Auto Mode builds load balancers without the controller", n)
	}
	seen := map[string]bool{}
	for _, r := range ExpandAll(k, "abcd1234") {
		if seen[r.Namespace] {
			t.Errorf("two runs share the namespace %s", r.Namespace)
		}
		seen[r.Namespace] = true
	}
	if TargetCluster("aks/automatic") != "aks-automatic" {
		t.Errorf("aks/automatic runs on %s", TargetCluster("aks/automatic"))
	}
}

// check a plan adds Automatic runs only for a cluster the run has, skips one Automatic cant host with its reason, and a release doesnt fail on it
func TestPlanAutomatic(t *testing.T) {
	k := &Case{ID: "lb/a", Probe: "lb-exposure", Source: Source{Cloud: "aws", Cluster: "fixture"}, Translate: &Translate{
		Targets: []string{"aks", "gke"}, TargetNeeds: map[string][]string{"gke": {"n4-pool"}},
	}}
	keys := func(caps Capabilities) ([]string, map[string]string) {
		p, err := Plan([]*Case{k}, "abcd1234", caps, true)
		if err != nil {
			t.Fatal(err)
		}
		var ks []string
		for _, r := range p[0].Runs {
			ks = append(ks, r.Key())
		}
		return ks, p[0].SkippedRuns
	}
	ks, sk := keys(Capabilities{"aws": {"fixture": nil}, "azure": {"fixture": nil}, "gcp": {"fixture": {"n4-pool"}}})
	if !slices.Equal(ks, []string{"lb/a@aks", "lb/a@gke"}) || len(sk) != 0 {
		t.Errorf("a 3-way run got %v, skipped %v", ks, sk)
	}
	ks, sk = keys(Capabilities{"aws": {"fixture": nil}, "azure": {"fixture": nil, "aks-automatic": nil}, "gcp": {"fixture": {"n4-pool"}, "autopilot": {"n4-pool"}}})
	if !slices.Equal(ks, []string{"lb/a@aks", "lb/a@gke", "lb/a@aks/automatic"}) {
		t.Errorf("a 6-way run got %v", ks)
	}
	if why := sk["lb/a@gke/autopilot"]; !strings.Contains(why, "takes no node pools") {
		t.Errorf("the autopilot run is skipped with %q, want the node pool reason", why)
	}
	if r := missing(k, []Result{{Case: "lb/a", Run: "lb/a@aks", Status: StatusPass}, {Case: "lb/a", Run: "lb/a@gke", Status: StatusPass},
		{Case: "lb/a", Run: "lb/a@gke/autopilot", Status: StatusSkipped}}); len(r) != 0 {
		t.Errorf("a stated Automatic skip kept the case from covering: %v", r)
	}
	if r := missing(k, []Result{{Case: "lb/a", Run: "lb/a@aks", Status: StatusPass}, {Case: "lb/a", Run: "lb/a@gke", Status: StatusPass},
		{Case: "lb/a", Run: "lb/a@aks/automatic", Status: StatusFail}}); len(r) != 1 {
		t.Errorf("a failed Automatic run didnt count: %v", r)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
