// tests the translate command, its flags, the folder it is given, the held-back cloud resources and the decisions it records

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
	"setdrift.io/setdrift-engine/pkg/translate"
)

// check that --to takes a platform or its cloud in any case, and refuses an empty, null or unknown one
func TestTargetPlatformTakesPlatformsAndClouds(t *testing.T) {
	// invoking capability.Load for the map that names the platforms, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	// invoking targetPlatform on each accepted name, its defined in translate.go
	for in, want := range map[string]platform.Distribution{"gke": platform.GKE, "GCP": platform.GKE, " aws ": platform.EKS, "azure": platform.AKS, "AKS": platform.AKS} {
		if got, err := targetPlatform(m, in); err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	// checking that each refused name gets an error saying what to give
	for in, want := range map[string]string{"": "--to is required", "null": `not "null"`, "openshift": "aks, eks or gke"} {
		if _, err := targetPlatform(m, in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want an error containing %q", in, err, want)
		}
	}
}

// check that translate names what it was given when its not an export directory, a missing path, a snapshot or a file
func TestCheckExportPathSaysWhatItIs(t *testing.T) {
	dir := t.TempDir()
	snap := filepath.Join(dir, "prod.pb")
	file := filepath.Join(dir, "notes.txt")
	for _, f := range []string{snap, file} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// invoking checkExportPath on each wrong path, its defined in translate.go
	for path, want := range map[string]string{filepath.Join(dir, "nope"): "doesn't exist", snap: "is a snapshot", file: "is a file"} {
		if err := checkExportPath(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", path, err, want)
		}
	}
	// checking that a directory passes this first check
	if err := checkExportPath(dir); err != nil {
		t.Errorf("a directory: %v", err)
	}
}

// miniExport takes the test and whether to add a NetworkPolicy, and writes a small EKS export to a temp directory, giving back its path
// the source enforced NetworkPolicies with Calico, and an ACK Bucket is held back in cloud-resources/
// with policies true the export also holds one NetworkPolicy, deny-all in shop
func miniExport(t *testing.T, policies bool) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		".setdrift-export":                        "cluster: prod\nplatformDir: platform/aws/eks\nnetworkPolicy: Calico\n",
		"kustomization.yaml":                      "resources:\n- namespaces/shop\n",
		"namespaces/shop/kustomization.yaml":      "resources:\n- configmap/settings.yaml\n",
		"namespaces/shop/configmap/settings.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\n",
		"cloud-resources/namespaces/shop/bucket.s3.services.k8s.aws/acme-orders.yaml": "apiVersion: s3.services.k8s.aws/v1alpha1\nkind: Bucket\nmetadata: {name: acme-orders, namespace: shop}\nspec: {name: acme-orders}\n",
	}
	// checking if a NetworkPolicy was asked for, if so its added to shop and its kustomization
	if policies {
		files["namespaces/shop/kustomization.yaml"] = "resources:\n- configmap/settings.yaml\n- networkpolicy.networking.k8s.io/deny-all.yaml\n"
		files["namespaces/shop/networkpolicy.networking.k8s.io/deny-all.yaml"] = "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: deny-all, namespace: shop}\nspec: {podSelector: {}}\n"
	}
	// writing each file, with the directories it sits in
	for f, body := range files {
		path := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runTranslate takes the arguments, runs the translate command with them and gives back its output, its error output and its error
func runTranslate(args ...string) (string, string, error) {
	cmd := newTranslateCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

// check that a held-back cloud resource stops translate, and the NetworkPolicies flag records accept-unenforced and says so loudly
func TestTranslateHeldAndNetworkPolicies(t *testing.T) {
	root := miniExport(t, true)
	// checking that the first run stops and names the bucket that needs a decision
	out, _, err := runTranslate(root, "--to", "gke")
	if err == nil || !strings.Contains(out, "cloud-resource/Bucket/shop/acme-orders") {
		t.Fatalf("should stop for the bucket: %v\n%s", err, out)
	}
	// the singular is the same flag
	out, _, err = runTranslate(root, "--to", "gke", "--unmatched", "keep-source", "--accept-unenforced-network-policy")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "WARNING: 1 NetworkPolicy is accepted unenforced") {
		t.Errorf("no warning:\n%s", out)
	}
	// checking that both choices were recorded in the decisions file
	ds, _ := os.ReadFile(filepath.Join(root, "translations", "te2g", "translate-decisions.yaml"))
	if !strings.Contains(string(ds), "choose: accept-unenforced") || !strings.Contains(string(ds), "choose: keep-source") {
		t.Errorf("decisions:\n%s", ds)
	}
	// checking that RESTORE.md has the steps for both
	restore, _ := os.ReadFile(filepath.Join(root, "translations", "te2g", "RESTORE.md"))
	if !strings.Contains(string(restore), "Turn on network policy enforcement") || !strings.Contains(string(restore), "services.k8s.aws/deletion-policy: retain") {
		t.Errorf("RESTORE.md:\n%s", restore)
	}
}

// check that the flag on an export without NetworkPolicies warns, and an unreadable held-back file is named
func TestTranslateFlagAndHeldErrors(t *testing.T) {
	root := miniExport(t, false)
	// running with the flag on an export without NetworkPolicies, it warns and still succeeds
	_, errOut, err := runTranslate(root, "--to", "gke", "--unmatched", "leave-out", "--accept-unenforced-network-policies")
	if err != nil || !strings.Contains(errOut, "the export has no NetworkPolicies, so the flag has no effect") {
		t.Errorf("%v %q", err, errOut)
	}
	// writing a held-back file that isnt valid yaml, the error must name it
	bad := filepath.Join(root, "cloud-resources", "namespaces", "shop", "broken.yaml")
	if err := os.WriteFile(bad, []byte("kind: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runTranslate(root, "--to", "gke"); err == nil || !strings.Contains(err.Error(), "broken.yaml isn't a readable Kubernetes object") {
		t.Errorf("broken file: %v", err)
	}
}

// check that a decision the source changed under gets its own heading, apart from new ones
func TestTranslateReaskHeading(t *testing.T) {
	root := miniExport(t, true)
	// a first run that records a decision for every item
	if _, _, err := runTranslate(root, "--to", "gke", "--unmatched", "keep-source"); err != nil {
		t.Fatal(err)
	}
	dfile := filepath.Join(root, "translations", "te2g", "translate-decisions.yaml")
	b, _ := os.ReadFile(dfile)
	// the user chose leave-out for the bucket, then the bucket changed at the source
	_ = os.WriteFile(dfile, []byte(strings.Replace(string(b), "choose: keep-source", "choose: leave-out", 1)), 0o600)
	bucket := filepath.Join(root, "cloud-resources", "namespaces", "shop", "bucket.s3.services.k8s.aws", "acme-orders.yaml")
	_ = os.WriteFile(bucket, []byte("apiVersion: s3.services.k8s.aws/v1alpha1\nkind: Bucket\nmetadata: {name: acme-orders, namespace: shop}\nspec: {name: acme-orders-v2}\n"), 0o600)
	// checking that the second run asks again under its own heading, not as a new item
	out, _, err := runTranslate(root, "--to", "gke")
	if err == nil || !strings.Contains(out, "1 decision changed on the source since you chose, and needs choosing again:") || strings.Contains(out, "no equivalent on GKE") {
		t.Errorf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "Earlier you chose to leave out Bucket shop/acme-orders (leave-out)") {
		t.Errorf("%s", out)
	}
}

// a GKE target profile for the mini export, with one storage tier
const gkeProfile = "apiVersion: setdrift.io/v1alpha1\nkind: TargetProfile\nmetadata: {name: gke-prod}\ntarget:\n  platform: gcp\n  storage:\n    general-ssd: {class: standard-rwo, default: true}\n"

// check that --target-profile names the target when --to isnt given, is copied in with its hash, changes nothing the export doesnt have, and is refused when it disagrees with --to or doesnt check out
func TestTranslateTargetProfile(t *testing.T) {
	root := miniExport(t, false)
	dir := filepath.Join(root, "translations", "te2g")
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return string(b)
	}
	// a run without a profile, for the output a profile naming a class the export doesnt use must not change
	if _, _, err := runTranslate(root, "--to", "gke", "--unmatched", "leave-out"); err != nil {
		t.Fatal(err)
	}
	kust, readme := read("kustomization.yaml"), read("README.md")
	prof := filepath.Join(t.TempDir(), "gke-prod.yaml")
	if err := os.WriteFile(prof, []byte(gkeProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	// checking that the profile alone names GKE as the target
	if out, _, err := runTranslate(root, "--target-profile", prof, "--unmatched", "leave-out"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if read(targetprofile.FileName) != gkeProfile {
		t.Errorf("the profile wasn't copied as read:\n%s", read(targetprofile.FileName))
	}
	if st := read(translate.StampFile); !strings.Contains(st, "targetProfile:") || !strings.Contains(st, "name: gke-prod") || !strings.Contains(st, "sha256: ") || !strings.Contains(st, "mode: match") {
		t.Errorf("the stamp doesn't name the profile:\n%s", st)
	}
	// checking that the overlay and README are what they were without the profile
	if read("kustomization.yaml") != kust || read("README.md") != readme {
		t.Error("the profile changed the translation's output")
	}
	// checking that a profile for another platform than --to is refused, naming both
	if _, _, err := runTranslate(root, "--to", "aks", "--target-profile", prof); err == nil || !strings.Contains(err.Error(), "--to is aks but the target profile") {
		t.Errorf("mismatch: %v", err)
	}
	// checking that a profile that doesnt check out is refused with what's wrong
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	_ = os.WriteFile(bad, []byte(strings.Replace(gkeProfile, "general-ssd", "fast", 1)), 0o600)
	if _, _, err := runTranslate(root, "--target-profile", bad); err == nil || !strings.Contains(err.Error(), `GKE has no storage tier "fast"`) {
		t.Errorf("bad profile: %v", err)
	}
	// checking that a later run without a profile takes the old copy away, so the translation never carries a profile it wasnt made with
	if _, _, err := runTranslate(root, "--to", "gke", "--unmatched", "leave-out"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, targetprofile.FileName)); !os.IsNotExist(err) {
		t.Errorf("the old profile copy is still there: %v", err)
	}
	if strings.Contains(read(translate.StampFile), "targetProfile") {
		t.Error("the stamp still names a profile")
	}
}

// check that the stopping line offers --unmatched only with a value that answers every open decision
func TestUnmatchedHint(t *testing.T) {
	object := translate.Decision{Feature: "object/Bucket/shop/acme-orders", Options: []string{translate.KeepSource, translate.LeaveOut}}
	trace := translate.Decision{Feature: "identity-trace/shop/orders", Options: []string{translate.NoIdentity}}
	zones := translate.Decision{Feature: "zone-redundancy/standard", Options: []string{translate.MultiAZ, translate.SingleZone}}
	for _, c := range []struct {
		und  []translate.Decision
		want string
	}{
		{[]translate.Decision{object}, ", or pass --unmatched keep-source or --unmatched leave-out"},
		{[]translate.Decision{object, trace}, ", or pass --unmatched leave-out"},
		{[]translate.Decision{object, zones}, ""},
		{[]translate.Decision{zones}, ""},
	} {
		// invoking unmatchedHint, its defined in translate.go
		if got := unmatchedHint(c.und); got != c.want {
			t.Errorf("%v: got %q, want %q", c.und, got, c.want)
		}
	}
}

// check that a Route 53 zone held back in cloud-resources/ gets its feature note in the README, held objects aren't in the generic set
func TestTranslateHeldFeatureNote(t *testing.T) {
	root := miniExport(t, false)
	zone := filepath.Join(root, "cloud-resources", "namespaces", "shop", "hostedzone.route53.services.k8s.aws", "shop.yaml")
	if err := os.MkdirAll(filepath.Dir(zone), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zone, []byte("apiVersion: route53.services.k8s.aws/v1alpha1\nkind: HostedZone\nmetadata: {name: shop, namespace: shop}\nspec: {name: shop.example.com.}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _, err := runTranslate(root, "--to", "gke", "--unmatched", "keep-source"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	readme, _ := os.ReadFile(filepath.Join(root, "translations", "te2g", "README.md"))
	// the README is reflowed, so the note is read with its line breaks taken out
	flat := strings.Join(strings.Fields(string(readme)), " ")
	if !strings.Contains(flat, "The export uses ACK's Route 53 controller (HostedZone)") || !strings.Contains(flat, "Config Connector's Cloud DNS zones and records") {
		t.Errorf("README has no Route 53 note:\n%s", readme)
	}
}

// check that a held Config Connector DNS zone translated to EKS gets its Cloud DNS note in the README
func TestTranslateHeldFeatureNoteGKE(t *testing.T) {
	root := miniExport(t, false)
	// making the export a GKE one, with the zone as its only cloud resource
	if err := os.WriteFile(filepath.Join(root, ".setdrift-export"), []byte("cluster: prod\nplatformDir: platform/gcp/gke\nnetworkPolicy: Calico\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "cloud-resources", "namespaces", "shop", "bucket.s3.services.k8s.aws")); err != nil {
		t.Fatal(err)
	}
	zone := filepath.Join(root, "cloud-resources", "namespaces", "shop", "dnsmanagedzone.dns.cnrm.cloud.google.com", "shop.yaml")
	if err := os.MkdirAll(filepath.Dir(zone), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zone, []byte("apiVersion: dns.cnrm.cloud.google.com/v1beta1\nkind: DNSManagedZone\nmetadata: {name: shop, namespace: shop}\nspec: {dnsName: shop.example.com.}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _, err := runTranslate(root, "--to", "eks", "--unmatched", "keep-source"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	readme, _ := os.ReadFile(filepath.Join(root, "translations", "tg2e", "README.md"))
	flat := strings.Join(strings.Fields(string(readme)), " ")
	if !strings.Contains(flat, "The export uses Config Connector's Cloud DNS zones (DNSManagedZone)") || !strings.Contains(flat, "ACK's Route 53 hosted zones and record sets") {
		t.Errorf("README has no Cloud DNS note:\n%s", readme)
	}
}

// check that a note carrying an ESC sequence or a bidi override from the cluster prints without them
func TestPrintTranslatedNoteControl(t *testing.T) {
	var buf bytes.Buffer
	r := &translate.Result{Notes: []string{"shop/web: fill in \x1b[31mred\x1b[0m\u202enext"}}
	printTranslated(&buf, "acme", "out", "eks", "aks", r)
	out := buf.String()
	if strings.ContainsAny(out, "\x1b\u202e") {
		t.Errorf("output has a control or bidi character:\n%q", out)
	}
	if !strings.Contains(out, "  - shop/web: fill in  [31mred [0m next\n") {
		t.Errorf("note isn't printed with its hidden characters as spaces:\n%q", out)
	}
}

// check that a dropped decision carrying an ESC sequence prints without it
func TestPrintStaleControl(t *testing.T) {
	var buf bytes.Buffer
	printStale(&buf, []string{"identity/ServiceAccount/shop/\x1b]0;owned\x07orders", "class/acme"})
	out := buf.String()
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("output has a control character:\n%q", out)
	}
	if !strings.Contains(out, "identity/ServiceAccount/shop/ ]0;owned orders, class/acme\n") {
		t.Errorf("stale decisions aren't printed with control characters as spaces:\n%q", out)
	}
}

// check that a decision whose feature carries an ESC sequence or bidi override is asked without them
func TestAskDecisionsFeatureControl(t *testing.T) {
	var buf bytes.Buffer
	d := translate.Decision{Feature: "identity/ServiceAccount/shop/\x1b[2Jorders\u202e", What: "shop's \x1b[31morders\x1b[0m", Options: []string{translate.LeaveOut, translate.KeepSource}}
	again := d
	again.Feature, again.Previous = "class/\x1b[2Jacme", translate.KeepSource
	if err := askDecisions(&buf, t.TempDir(), "aks", []translate.Decision{d, again}, []translate.Decision{d, again}, nil); err == nil {
		t.Fatal("askDecisions gave back no error")
	}
	out := buf.String()
	if strings.ContainsAny(out, "\x1b\u202e") {
		t.Errorf("output has a control or bidi character:\n%q", out)
	}
	if !strings.Contains(out, "  identity/ServiceAccount/shop/ [2Jorders \n      shop's  [31morders [0m\n") || !strings.Contains(out, "  class/ [2Jacme\n") {
		t.Errorf("decisions aren't asked with control characters as spaces:\n%q", out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
