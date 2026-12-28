// runs RESTORE.md's IRSA, load balancer and volume output with crafted names, to prove a name never reads as an option, never leaves its quotes in a table, and never adds YAML to a volume file

package kustomize

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// runBash runs script in dir with bash and gives back what it printed, the test is skipped without bash
func runBash(t *testing.T, dir, script string) string {
	t.Helper()
	// checking if its Windows or bash isnt on PATH, if so the test is skipped, it needs bash
	if _, err := exec.LookPath("bash"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs bash")
	}
	cmd := exec.Command("bash", "--norc", "--noprofile", "-c", script)
	cmd.Dir = dir
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// irsaBlock gives back the IRSA commands for one role in the shop namespace, with oldIssuer as the source's issuer
func irsaBlock(role, oldIssuer string) string {
	var q playbook
	q.section("Identity")
	irsaSteps(&q, []irsaRole{{ns: "shop", sa: "web", role: "arn:aws:iam::111122223333:role/" + role}}, oldIssuer)
	return string(q.render())
}

// check that a role name starting with - reaches neither perl nor aws as an option, perl would run the rest of it as code with -e
func TestIRSARoleStartingWithDash(t *testing.T) {
	const role = `-e;BEGIN{system"touch PWNED"}#`
	md := irsaBlock(role, "https://oidc.eks.us-east-1.amazonaws.com/id/ABC")
	// checking if the role is joined to its flag and the file starts with ./
	for _, w := range []string{
		`aws iam get-role --role-name='-e;BEGIN{system"touch PWNED"}#' --query Role.AssumeRolePolicyDocument --output json > './-e;BEGIN{system"touch PWNED"}#-trust.json'`,
		`$n += s#\Q$ENV{OLD_OIDC}\E#$ENV{NEW_OIDC}#g; END { die "The old issuer is not in the trust policy\n" unless $n }' './-e;BEGIN{system"touch PWNED"}#-trust.json'`,
		`aws iam update-assume-role-policy --role-name='-e;BEGIN{system"touch PWNED"}#' --policy-document file://'./-e;BEGIN{system"touch PWNED"}#-trust.json'`,
	} {
		if !strings.Contains(md, w) {
			t.Errorf("the IRSA commands lack %s:\n%s", w, md)
		}
	}
	// checking if a real perl run of the line changes the file and runs nothing
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("needs perl")
	}
	var line string
	// finding the perl line
	for _, l := range strings.Split(md, "\n") {
		if strings.Contains(l, "perl -pi") {
			line = l
		}
	}
	dir := t.TempDir()
	file := filepath.Join(dir, role+"-trust.json")
	if err := os.WriteFile(file, []byte(`{"Federated":"oidc.eks.us-east-1.amazonaws.com/id/ABC"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := runBash(t, dir, `NEW_OIDC=new.example; `+line+` </dev/null`)
	// checking if the role ran as code
	if _, err := os.Stat(filepath.Join(dir, "PWNED")); err == nil {
		t.Fatalf("perl ran code from the role name: %s", out)
	}
	// checking if the file now trusts the new issuer
	if got := string(mustRead(t, file)); got != `{"Federated":"new.example"}` {
		t.Errorf("the trust policy is %s, want the new issuer: %s", got, out)
	}
	// checking if an ordinary role keeps its two-word flag and plain file
	if md := irsaBlock("shop-web", "https://oidc.example/id/A"); !strings.Contains(md, "aws iam get-role --role-name shop-web --query Role.AssumeRolePolicyDocument --output json > shop-web-trust.json\n") {
		t.Errorf("an ordinary role's commands changed:\n%s", md)
	}
}

// check that with the issuer unknown, perl stops with an error and the unchanged policy is never uploaded
func TestIRSAPlaceholderFailsLoudly(t *testing.T) {
	// checking if its Windows or perl isnt on PATH, if so the test is skipped
	if _, err := exec.LookPath("perl"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs perl")
	}
	md := irsaBlock("shop-web", "")
	var lines []string
	// collecting the role's three lines
	for _, l := range strings.Split(md, "\n") {
		if strings.Contains(l, "shop-web-trust.json") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("want 3 lines for the role, got %d:\n%s", len(lines), md)
	}
	dir := t.TempDir()
	// aws is a stub that saves a policy for get-role and says when it uploads
	stub := `aws() { case "$2" in get-role) echo '{"Federated":"oidc.old/id/A"}';; update-assume-role-policy) echo UPLOADED;; esac; }; NEW_OIDC=new.example; `
	out := runBash(t, dir, stub+strings.Join(lines, "\n")+"\n")
	// checking if perl said what to do and nothing was uploaded
	if !strings.Contains(out, "Put the source issuer host in OLD_OIDC first") || strings.Contains(out, "UPLOADED") {
		t.Errorf("the placeholder run didnt stop before the upload:\n%s\n%s", strings.Join(lines, "\n"), out)
	}
	// checking if, with the host put in, the policy is changed and uploaded
	fixed := strings.Replace(strings.Join(lines, "\n"), "OLD_OIDC='<source-oidc-issuer-host>'", "OLD_OIDC=oidc.old/id/A", 1)
	out = runBash(t, dir, stub+fixed+"\n")
	if !strings.Contains(out, "UPLOADED") || string(mustRead(t, filepath.Join(dir, "shop-web-trust.json"))) != "{\"Federated\":\"new.example\"}\n" {
		t.Errorf("with the host put in, the policy wasnt uploaded:\n%s", out)
	}
}

// lbSnapshot gives back a snapshot with one load balancer Service of namespace ns and name name
func lbSnapshot(ns, name string) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{LoadBalancers: []*snapshotv1alpha1.LoadBalancer{
			{Kind: "Service", Namespace: ns, Name: name, Hostnames: []string{"old.example"}},
		}},
	}
}

// lbCommand gives back the load balancer row's command as markdown shows it, between its backtick fences
func lbCommand(t *testing.T, md string) string {
	t.Helper()
	// finding the row
	for _, l := range strings.Split(md, "\n") {
		if !strings.HasPrefix(l, "| Service") {
			continue
		}
		cells := strings.Split(strings.TrimSuffix(l, " |"), " | ")
		c := cells[len(cells)-1]
		fence := c[:len(c)-len(strings.TrimLeft(c, "`"))]
		c = strings.TrimSuffix(strings.TrimPrefix(c, fence), fence)
		// checking if the fence is longer than one, if so markdown takes off one space each side
		if len(fence) > 1 {
			c = strings.TrimPrefix(strings.TrimSuffix(c, " "), " ")
		}
		return c
	}
	t.Fatalf("no load balancer row:\n%s", md)
	return ""
}

// check that a backtick in a load balancer's name stays inside its quotes in the table's command, and a | gets a placeholder
func TestLoadBalancerTableQuoting(t *testing.T) {
	cmd := lbCommand(t, emitRestore(t, lbSnapshot("shop", "web`;touch PWNED;`")))
	dir := t.TempDir()
	out := runBash(t, dir, `kubectl() { printf '%s\n' "$@"; }; `+cmd)
	// checking if the name ran as code, and kubectl got it as it is
	if _, err := os.Stat(filepath.Join(dir, "PWNED")); err == nil {
		t.Fatalf("the table's command ran code from the name: %s", cmd)
	}
	if !strings.Contains(out, "\nweb`;touch PWNED;`\n") {
		t.Errorf("kubectl didnt get the name as it is: %s\n%s", cmd, out)
	}
	// checking if a | in the name gets the placeholder and the note
	md := emitRestore(t, lbSnapshot("shop", "web|x"))
	if cmd := lbCommand(t, md); !strings.Contains(cmd, "get svc <name> -o") || strings.Contains(cmd, "|") {
		t.Errorf("a name with | is in the command: %s", cmd)
	}
	if !strings.Contains(md, "which a table can't hold in a command") {
		t.Errorf("the table lacks the note on |:\n%s", md)
	}
	// checking if an ordinary name keeps the command as it was
	if cmd := lbCommand(t, emitRestore(t, lbSnapshot("shop", "web"))); cmd != `kubectl --context "$DST" -n shop get svc web -o jsonpath='{.status.loadBalancer.ingress[0].hostname}{.status.loadBalancer.ingress[0].ip}'` {
		t.Errorf("an ordinary name's command changed: %s", cmd)
	}
}

// check that a line break in a volume's namespace, claim or handle stays in the file's comment, a reader applies the file and a document of its own would apply with it
func TestVolumeHeaderOneLine(t *testing.T) {
	const doc = "\n---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata: {name: pwn}\n---\n#"
	for _, v := range []*snapshotv1alpha1.Volume{
		{Namespace: "shop", Claim: "data", VolumeHandle: "vol-1" + doc},
		{Namespace: "shop", Claim: "data" + doc, VolumeHandle: "vol-1"},
		{Namespace: "shop" + doc, Claim: "data", VolumeHandle: "vol-1"},
	} {
		v.Driver, v.Capacity = "ebs.csi.aws.com", "1Gi"
		b, err := restoreVolume(v)
		if err != nil {
			t.Fatal(err)
		}
		// checking if the crafted document got out of the comment
		if strings.Contains(string(b), "\nkind: ClusterRoleBinding") || strings.Count(string(b), "\n---\n") != 1 {
			t.Errorf("a crafted value added YAML to the volume file:\n%s", b)
		}
	}
}

// check that a trust policy is never uploaded with an empty new issuer or without the old one, with the issuer known or put in by hand, and the run says so
func TestIRSAUploadGuarded(t *testing.T) {
	// checking if its Windows or perl isnt on PATH, if so the test is skipped
	if _, err := exec.LookPath("perl"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs perl")
	}
	// roleLines gives back the role's three lines for oldIssuer, with the placeholder put in as oidc.old/id/A
	roleLines := func(oldIssuer string) string {
		var lines []string
		for _, l := range strings.Split(irsaBlock("shop-web", oldIssuer), "\n") {
			if strings.Contains(l, "shop-web-trust.json") {
				lines = append(lines, l)
			}
		}
		if len(lines) != 3 {
			t.Fatalf("want 3 lines for the role, got %d", len(lines))
		}
		return strings.Replace(strings.Join(lines, "\n"), "OLD_OIDC='<source-oidc-issuer-host>'", "OLD_OIDC=oidc.old/id/A", 1) + "\n"
	}
	for _, issuer := range []string{"https://oidc.old/id/A", ""} {
		lines := roleLines(issuer)
		for _, tc := range []struct {
			name, policy, newOIDC, says string
			uploads                     bool
		}{
			{"empty new issuer", `{"Federated":"oidc.old/id/A"}`, "", "NEW_OIDC is empty", false},
			{"old issuer missing", `{"Federated":"oidc.other/id/B"}`, "new.example", "The old issuer is not in the trust policy", false},
			{"old issuer found", `{"Federated":"oidc.old/id/A"}`, "new.example", "UPLOADED", true},
		} {
			dir := t.TempDir()
			// aws is a stub that saves tc's policy for get-role and says when it uploads
			stub := `aws() { case "$2" in get-role) echo '` + tc.policy + `';; update-assume-role-policy) echo UPLOADED;; esac; }; NEW_OIDC=` + tc.newOIDC + `; `
			out := runBash(t, dir, stub+lines)
			// checking if it uploaded only when it should, and said why when it didnt
			if strings.Contains(out, "UPLOADED") != tc.uploads || !strings.Contains(out, tc.says) ||
				(!tc.uploads && !strings.Contains(out, "trust policy not changed: shop-web")) {
				t.Errorf("issuer %q, %s:\n%s\n%s", issuer, tc.name, lines, out)
			}
		}
	}
}

// check that the volume handle swap fails when it changes nothing, as when the handle is the placeholder or yaml folded it, and works when the handle is there
func TestSwapHandleFailsLoudly(t *testing.T) {
	// checking if its Windows or perl isnt on PATH, if so the test is skipped
	if _, err := exec.LookPath("perl"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs perl")
	}
	long := strings.Repeat("projects/acme/zones/us-central1-a/disks/shop data ", 4)
	for _, tc := range []struct {
		name, handle string
		found        bool
	}{
		{"plain", "vol-0abc", true},
		{"placeholder", "vol-0abc\nx", false},
		{"quoted by yaml", "vol-1: x'y", false},
		{"folded by yaml", long, false},
	} {
		v := &snapshotv1alpha1.Volume{Namespace: "shop", Claim: "data", Driver: "ebs.csi.aws.com", VolumeHandle: tc.handle}
		dir := t.TempDir()
		// writing the volume's file as restoreVolume does, defined in restore_volumes.go
		y, err := restoreVolume(v)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, volumeFile(v))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, y, 0o644); err != nil {
			t.Fatal(err)
		}
		out := runBash(t, dir, `NEW=vol-new; `+swapHandle(v)+`; echo "exit=$?"`)
		got := string(mustRead(t, file))
		// checking if a run that exits 0 put the new handle on the volumeHandle line, not only in the header, and one that changed nothing says so
		if strings.Contains(out, "exit=0") != strings.Contains(got, "volumeHandle: vol-new\n") {
			t.Errorf("%s: the swap's exit doesn't match the file:\n%s\n%s", tc.name, out, got)
		}
		if tc.found != strings.Contains(out, "exit=0") || (!tc.found && !strings.Contains(out, "volume handle not found in file")) {
			t.Errorf("%s: want found %v:\n%s\n%s", tc.name, tc.found, out, got)
		}
	}
}

// check that letters and symbols that show as nothing are hidden, so a value with one is escaped
func TestBlankRunesHidden(t *testing.T) {
	for _, r := range []rune{'\u115F', '\u1160', '\u2800', '\u3164', '\uFFA0'} {
		// fitsLine is defined in restore.go
		if fitsLine("shop" + string(r) + "web") {
			t.Errorf("fitsLine takes U+%04X as it is", r)
		}
	}
}

// check that a load balancer hostname with shellWord's marks can't fake an escape note
func TestLoadBalancerMarksDropped(t *testing.T) {
	s := lbSnapshot("shop", "web")
	s.Inventory.LoadBalancers[0].Hostnames = []string{"old.example\uE001fake\uE000"}
	md := emitRestore(t, s)
	// checking if a mark got through or the note names the fake word
	if strings.ContainsAny(md, "\uE001\uE000") || strings.Contains(md, "fake`") {
		t.Errorf("a hostname faked an escape note:\n%s", md)
	}
}

// check that a Google service account's project role can't start a shell block of its own
func TestGKEProjectRolesQuoted(t *testing.T) {
	s := gkeSnapshot(&snapshotv1alpha1.GcpInventory{ProjectId: "example-project", ClusterName: "prod", Location: "us-central1", WorkloadPool: "example-project.svc.id.goog",
		GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{{Email: "orders@example-project.iam.gserviceaccount.com",
			ServiceAccounts: []string{"shop/orders"}, WorkloadIdentityUsers: []string{"shop/orders"}, ProjectRoles: []string{"roles/x\n```sh\ntouch PWNED\n```"}}}})
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	md := readFile(t, ClusterDir(dir, "prod"), "platform/gcp/gke/RESTORE.md")
	// checking if the role is listed at all, so the test reaches it
	if !strings.Contains(md, "roles/x") {
		t.Fatalf("the playbook doesn't list the role:\n%s", md)
	}
	// checking if the role's line break started a line, so the fence opened a block
	if strings.Contains(md, "\ntouch PWNED") || strings.Contains(md, "\n```sh\ntouch") {
		t.Errorf("a project role started a block:\n%s", md)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
