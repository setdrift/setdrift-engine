// tests the overview of what an export found

package kustomize

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that the overview counts what was applied by hand without the built-in namespaces, lists what was held back and the cleanup suggestions, and writes no section for an empty snapshot
func TestOverview(t *testing.T) {
	unmanaged := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}
	helm := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_HELM, Manager: "web/podinfo"}
	secretValue := []*snapshotv1alpha1.Redaction{{Path: "spec.template.spec.containers[api].env[API_KEY].value", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE}}
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "v1", Kind: "Namespace", Name: "kube-system", Provenance: unmanaged},
		{ApiVersion: "v1", Kind: "Namespace", Name: "shop", Provenance: unmanaged},
		{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "api", Provenance: unmanaged, Redactions: secretValue},
		{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "debug", Provenance: unmanaged},
		{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "web", Name: "podinfo", Provenance: helm},
		{ApiVersion: "batch/v1", Kind: "CronJob", Namespace: "shop", Name: "cleanup", Provenance: unmanaged,
			Findings: []*snapshotv1alpha1.Finding{{Code: "CRONJOB_HISTORY_LIMIT", Message: "keeps 100 Jobs"}}},
	}}
	o := NewOverview(s, false)
	// checking if the by-hand count isnt 4, if so kube-system was counted or something was missed
	if got := o.ByHandCount(); got != 4 {
		t.Errorf("by hand %d, want 4 (kube-system is built in): %v", got, o.ByHand)
	}
	// checking if shop's by-hand resources arent grouped by kind as expected
	if got := Grouped(o.ByHand["shop"]); got != "CronJob cleanup; Deployment api, debug" {
		t.Errorf("shop: %q", got)
	}
	// checking if the Deployment holding a secret value isnt the one held back, with its field named
	if len(o.HeldBack) != 1 || o.HeldBack[0].Resource != "Deployment shop/api" || !strings.Contains(o.HeldBack[0].Fields[0], "API_KEY") {
		t.Errorf("held back %+v", o.HeldBack)
	}
	// checking if theres not exactly one cleanup suggestion, the CronJob finding
	if len(o.Cleanup) != 1 {
		t.Errorf("cleanup %v", o.Cleanup)
	}
	md := o.markdown()
	// checking the README section has each line
	for _, want := range []string{"Applied by hand: 4 resources", "| shop | CronJob cleanup; Deployment api, debug |", "Deployment shop/api", "keeps 100 Jobs"} {
		// checking if the line is missing from the section
		if !strings.Contains(md, want) {
			t.Errorf("README section lacks %q:\n%s", want, md)
		}
	}
	// checking if an empty snapshot still writes a section, if so the README gets an empty one
	if NewOverview(&snapshotv1alpha1.Snapshot{}, false).markdown() != "" {
		t.Error("empty overview writes a section")
	}
}

// check that an object stuck in deletion is listed in the cleanup suggestions, marked as stuck, and counts as neither written nor applied by hand
func TestOverviewStuckDeletion(t *testing.T) {
	unmanaged := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "v1", Kind: "Service", Namespace: "shop", Name: "web", Provenance: unmanaged, Findings: []*snapshotv1alpha1.Finding{
			{Code: "DELETION_STUCK", Message: "stuck in deletion for 3 days, waiting on finalizer service.k8s.aws/resources; the controller that added it must be running to remove it"},
			{Code: "BEING_DELETED", Message: "being deleted"},
		}},
	}}
	o := NewOverview(s, false)
	// checking that the Service is the one cleanup suggestion, named and marked stuck
	if len(o.Cleanup) != 1 || !strings.HasPrefix(o.Cleanup[0], "Service shop/web: stuck in deletion for 3 days, waiting on finalizer service.k8s.aws/resources") {
		t.Errorf("cleanup %q", o.Cleanup)
	}
	// checking that its not written, so not listed as applied by hand either
	if !NotWritten(s.Resources[0]) || o.ByHandCount() != 0 {
		t.Errorf("written %v, by hand %v", !NotWritten(s.Resources[0]), o.ByHand)
	}
}

// check that the findings on the platform's own objects are left out of what the export shows, but an edit to one and a stuck deletion stay, and the snapshot keeps them all
// as GKE's DaemonSets hold credential paths SECRET_IN_MANIFEST flags and its balloon Pods are bare
func TestShownFindingsPlatform(t *testing.T) {
	gke := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}
	unmanaged := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}
	finding := func(codes ...string) []*snapshotv1alpha1.Finding {
		var fs []*snapshotv1alpha1.Finding
		// building a finding for each code
		for _, c := range codes {
			fs = append(fs, &snapshotv1alpha1.Finding{Code: c, Message: c})
		}
		return fs
	}
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "apps/v1", Kind: "DaemonSet", Namespace: "kube-system", Name: "fluentbit-gke", Provenance: gke, Findings: finding("SECRET_IN_MANIFEST", "DEPLOYMENT_HISTORY_LIMIT")},
		{ApiVersion: "v1", Kind: "Pod", Namespace: "kube-system", Name: "balloon", Provenance: gke, Findings: finding("BARE_POD")},
		{ApiVersion: "monitoring.googleapis.com/v1", Kind: "OperatorConfig", Namespace: "gmp-public", Name: "config", Provenance: gke, Findings: finding("PLATFORM_OBJECT_CHANGED")},
		{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "kube-system", Name: "stuck", Provenance: gke, Findings: finding("DELETION_STUCK")},
		{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "api", Provenance: unmanaged, Findings: finding("SECRET_IN_MANIFEST", "DEPLOYMENT_HISTORY_LIMIT")},
	}}
	want := []int{0, 0, 1, 1, 2}
	// checking each resource's shown findings, and that the snapshot still has every one
	for i, r := range s.Resources {
		if got := len(ShownFindings(r)); got != want[i] {
			t.Errorf("%s %s: %d shown, want %d", r.Kind, r.Name, got, want[i])
		}
	}
	if len(s.Resources[0].Findings) != 2 || len(s.Resources[1].Findings) != 1 {
		t.Errorf("the snapshot lost findings: %v, %v", s.Resources[0].Findings, s.Resources[1].Findings)
	}
	o := NewOverview(s, false)
	// checking that the cleanup suggestions are the stuck ConfigMap and the user's Deployment, not GKE's DaemonSet
	if len(o.Cleanup) != 2 || !strings.HasPrefix(o.Cleanup[0], "ConfigMap kube-system/stuck") || !strings.HasPrefix(o.Cleanup[1], "Deployment shop/api") {
		t.Errorf("cleanup %q", o.Cleanup)
	}
}

// check that the per-namespace cleanup findings on the snapshot itself, terminated Pods and Jobs without a TTL, are listed too
func TestOverviewNamespaceCleanup(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Findings: []*snapshotv1alpha1.Finding{
		{Code: "JOBS_WITHOUT_TTL", Message: `1 Job in namespace "shop" has no ttlSecondsAfterFinished and is kept after finishing until deleted by hand: reindex`},
		{Code: "TERMINATED_PODS_TO_CLEANUP", Message: `2 terminated Pods in namespace "shop" (1 Succeeded, 1 Failed) are kept in the cluster`},
		{Code: "DELETING_SKIPPED", Message: "not a cleanup suggestion"},
	}}
	o := NewOverview(s, false)
	// checking that both are listed, in CleanupCodes order, and nothing else
	if len(o.Cleanup) != 2 || !strings.HasPrefix(o.Cleanup[0], "2 terminated Pods") || !strings.HasPrefix(o.Cleanup[1], "1 Job in namespace") {
		t.Errorf("cleanup %q", o.Cleanup)
	}
}

// check that a held back field under a key that looks like a secret is listed by its stand-in, with made-up values
func TestOverviewSecretLookingKey(t *testing.T) {
	const name = "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "app", Redactions: []*snapshotv1alpha1.Redaction{
			{Path: "data." + name, Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE},
			{Path: "data.DB_PASSWORD", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE},
		}},
	}}
	o := NewOverview(s, false)
	// checking the secret-looking key isnt listed and the ordinary one is
	if len(o.HeldBack) != 1 || strings.Contains(strings.Join(o.HeldBack[0].Fields, " "), name) || o.HeldBack[0].Fields[1] != "data.DB_PASSWORD" {
		t.Errorf("held back %+v", o.HeldBack)
	}
}

// check that the overview names the node roles left out of aws-auth, says when aws-auth was left out for holding nothing else, and names no roles without the finding
func TestOverviewAWSAuthNodeRoles(t *testing.T) {
	unmanaged := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}
	// overview takes an aws-auth, invoking awsAuthMap defined in restore_awsauth_test.go, and gives back its overview
	overview := func(r *snapshotv1alpha1.Resource) Overview {
		r.Provenance = unmanaged
		return NewOverview(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{r}}, false)
	}
	kept := overview(awsAuthMap(`,"data":{"mapRoles":"- rolearn: x"}`, "acme-shop-fargate", "acme-shop-nodes"))
	if strings.Join(kept.NodeRoles, ",") != "acme-shop-fargate,acme-shop-nodes" || kept.AWSAuthLeftOut {
		t.Errorf("kept aws-auth: roles %v, left out %v", kept.NodeRoles, kept.AWSAuthLeftOut)
	}
	md := kept.markdown()
	if !strings.Contains(md, "**Node roles left out: `acme-shop-fargate` and `acme-shop-nodes`.**") || strings.Contains(md, "leaves it out") {
		t.Errorf("README section:\n%s", md)
	}
	empty := overview(awsAuthMap("", "a mapping with no rolearn", "acme-shop-nodes"))
	if !empty.AWSAuthLeftOut || len(empty.NodeRoles) != 2 {
		t.Errorf("empty aws-auth: roles %v, left out %v", empty.NodeRoles, empty.AWSAuthLeftOut)
	}
	// checking if a crafted role name is code in the README, invoking crafted, its defined in restore_awsauth_test.go
	for _, n := range crafted {
		if md := overview(awsAuthMap("", n)).markdown(); !strings.Contains(md, "**Node roles left out: "+inlineCode(n)+".**") {
			t.Errorf("README has %q raw:\n%s", n, md)
		}
	}
	md = empty.markdown()
	for _, want := range []string{"**Node roles left out: a mapping with no rolearn and `acme-shop-nodes`.**", "The ConfigMap held only these mappings, so the export leaves it out."} {
		if !strings.Contains(md, want) {
			t.Errorf("README section lacks %q:\n%s", want, md)
		}
	}
	if o := overview(awsAuthMap(`,"data":{"mapRoles":"- rolearn: x"}`)); len(o.NodeRoles) != 0 || strings.Contains(o.markdown(), "Node roles") {
		t.Errorf("aws-auth without the finding names roles %v", o.NodeRoles)
	}
	// checking that an aws-auth with only binaryData is kept
	if o := overview(awsAuthMap(`,"binaryData":{"k":"eA=="}`, "acme-shop-nodes")); o.AWSAuthLeftOut {
		t.Error("aws-auth with binaryData said left out")
	}
	// checking that a Platform aws-auth carrying the finding names nothing, as RESTORE.md does
	platform := awsAuthMap("", "acme-shop-nodes")
	platform.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM}
	if o := NewOverview(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{platform}}, false); len(o.NodeRoles) != 0 || o.AWSAuthLeftOut || strings.Contains(o.markdown(), "Node roles") {
		t.Errorf("Platform aws-auth: roles %v, left out %v", o.NodeRoles, o.AWSAuthLeftOut)
	}
}

// check that the overview says when aws-auth was kept as written for a mapRoles it couldnt read, and says nothing without the finding or on a Platform aws-auth
func TestOverviewAWSAuthRolesUnread(t *testing.T) {
	// unread takes a provenance source and gives back an aws-auth from it carrying the finding
	unread := func(src snapshotv1alpha1.Source) *snapshotv1alpha1.Resource {
		r := awsAuthMap(`,"data":{"mapRoles":"- rolearn: x"}`)
		r.Provenance = &snapshotv1alpha1.Provenance{Source: src}
		r.Findings = []*snapshotv1alpha1.Finding{{Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING, Code: awsAuthRolesUnread}}
		return r
	}
	o := NewOverview(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{unread(snapshotv1alpha1.Source_SOURCE_UNMANAGED)}}, false)
	if !o.AWSAuthUnread {
		t.Error("aws-auth with the finding not marked unread")
	}
	if md := o.markdown(); !strings.Contains(md, "**Node roles not checked.** The export couldn't read `mapRoles` in ConfigMap\nkube-system/aws-auth, so it kept the ConfigMap as written.") || !strings.Contains(md, "RESTORE.md's apply step says what to look for.") {
		t.Errorf("README section:\n%s", md)
	}
	if o := NewOverview(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "kube-system", Name: "aws-auth", ManifestJson: "{}"}}}, false); o.AWSAuthUnread || strings.Contains(o.markdown(), "not checked") {
		t.Error("aws-auth without the finding marked unread")
	}
	// checking that a Platform aws-auth carrying the finding gets nothing, as RESTORE.md does
	if o := NewOverview(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{unread(snapshotv1alpha1.Source_SOURCE_PLATFORM)}}, false); o.AWSAuthUnread || strings.Contains(o.markdown(), "not checked") {
		t.Error("Platform aws-auth marked unread")
	}
}

// check that code fences a value past its longest backtick run, keeps it on one line and pads one that starts or ends with a backtick
func TestCode(t *testing.T) {
	// going over values and the code span each should get
	for _, tc := range []struct{ in, want string }{
		{"arn:aws:iam::111122223333:role/shop", "`arn:aws:iam::111122223333:role/shop`"},
		{"x`[click](https://acme.example/x)<img/src=x>`", "`` x`[click](https://acme.example/x)<img/src=x>` ``"},
		{"a```b`c", "````a```b`c````"},
		{"a\nb\r\nc", "`a b  c`"},
		{"a|b", "`a|b`"},
		{"a\x1b[31mred\u009b\tb", "`a\ufffd[31mred\ufffd b`"},
	} {
		// checking if the span isnt the one expected
		if got := code(tc.in); got != tc.want {
			t.Errorf("code(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// check that prose puts a backslash before what starts markup or ends a table cell, and leaves plain names alone
func TestProse(t *testing.T) {
	// going over values and the text each should get
	for _, tc := range []struct{ in, want string }{
		{"ClusterRole ops_viewer, ops:viewer", "ClusterRole ops_viewer, ops:viewer"},
		{"x`[click](https://acme.example/x)<img/src=x>`", "x\\`\\[click\\](https\\://acme.example/x)\\<img/src=x\\>\\`"},
		{"a|b", "a\\|b"},
		{"a\n\n# b", "a  # b"},
		{"# b", "\\# b"},
		{"_a_ *b* ~c~ ![d]", "\\_a\\_ \\*b\\* \\~c\\~ \\!\\[d\\]"},
		// autolinks, a www host, an email, a URL of any scheme, with a colon that links nothing left alone
		{"ConfigMap www.acme.example", "ConfigMap www\\.acme.example"},
		{"WWW.acme.example", "WWW\\.acme.example"},
		{"awww.acme.example", "awww.acme.example"},
		{"ClusterRole ops@acme.example.com", "ClusterRole ops\\@acme.example.com"},
		{"see https://acme.example and ftp://acme.example", "see https\\://acme.example and ftp\\://acme.example"},
		{"ops:viewer", "ops:viewer"},
		// what starts a block at the front, an ordered list, a heading or list after spaces, an indented code block
		{"1. x", "1\\. x"},
		{"1) x", "1\\) x"},
		{"0.", "0\\."},
		{"123456789. x", "123456789\\. x"},
		{"5 terminated Pods (3 Succeeded)", "5 terminated Pods (3 Succeeded)"},
		{" # x", "\\# x"},
		{"    indented", "indented"},
		{"  - x", "\\- x"},
		// control characters, ESC among them, a tab as a space
		{"a\x1b[31mred\x00\x7f\u009b", "a\ufffd\\[31mred\ufffd\ufffd\ufffd"},
		{"a\tb", "a b"},
	} {
		// checking if the text isnt the one expected
		if got := prose(tc.in); got != tc.want {
			t.Errorf("prose(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// check that values read from the cluster cant end a code span, start a link or html, end a table cell or break a line in README.md
func TestOverviewMarkdownInjection(t *testing.T) {
	unmanaged := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}
	evil := "x`[click](https://acme.example/x)<img/src=x>`"
	cm := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", Provenance: unmanaged,
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"},"data":{"role":"arn:aws:iam::111122223333:role/` + strings.ReplaceAll(evil, "`", "\\u0060") + `"}}`}
	held := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "held", Provenance: unmanaged,
		Redactions: []*snapshotv1alpha1.Redaction{{Path: "data.a``b|c\n- d", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE}}}
	odd := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "a|b\n| c " + evil, Provenance: unmanaged,
		Findings: []*snapshotv1alpha1.Finding{{Code: "DELETION_STUCK", Message: "stuck\n\n# " + evil}}}
	md := NewOverview(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{cm, held, odd}}, false).markdown()
	// going over the lines the section should have, each value safe where it lands
	for _, want := range []string{
		"- `arn:aws:iam::111122223333:role/x`: AWS ARN (iam), bound to account 111122223333\n",
		"- ConfigMap shop/held: ```data.a``b|c - d```\n",
		"| shop | ConfigMap a\\|b \\| c x\\`\\[click\\](https\\://acme.example/x)\\<img/src=x\\>\\`, held, web |\n",
		"- ConfigMap shop/a\\|b \\| c x\\`\\[click\\](https\\://acme.example/x)\\<img/src=x\\>\\`: stuck  # x\\`\\[click\\]",
	} {
		// checking if the line is missing, if so a value got through raw
		if !strings.Contains(md, want) {
			t.Errorf("README section lacks %q:\n%s", want, md)
		}
	}
	// going through the lines to check none has a link or html that isnt escaped
	for _, l := range strings.Split(md, "\n") {
		// checking if, with the escaped ones taken out, a bracket or angle bracket of the value is left
		if bare := strings.NewReplacer(`\[`, "", `\<`, "").Replace(l); strings.Contains(bare, "[click]") || strings.Contains(bare, "<img") {
			t.Errorf("markup got through: %q", l)
		}
	}
}

// check that an export of a ConfigMap whose ARN is followed by markdown writes neither a link nor html into README.md or RESTORE.md
func TestExportARNInjection(t *testing.T) {
	cm := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web",
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"},"data":{"role":"arn:aws:iam::111122223333:role/x` + "`" + `[click](https://acme.example/x)<img/src=x>` + "`" + `"}}`}
	dir := t.TempDir()
	// invoking k3sSnapshot for a snapshot with the ConfigMap, its defined in restore_k3s_test.go
	if err := (Emitter{}).Emit(k3sSnapshot("", cm), dir); err != nil {
		t.Fatal(err)
	}
	// going through both files to check the ARN's lines
	for _, f := range []string{"README.md", "RESTORE.md"} {
		md := readFile(t, ClusterDir(dir, "shop"), f)
		// checking if the ARN isnt listed, ending before the markdown
		if !strings.Contains(md, "`arn:aws:iam::111122223333:role/x`") {
			t.Errorf("%s doesnt list the ARN", f)
		}
		// checking if the link or html made it in
		if strings.Contains(md, "[click]") || strings.Contains(md, "<img") {
			t.Errorf("%s has the value's markup:\n%s", f, md)
		}
	}
}

// check that cell turns control characters like ESC into U+FFFD, so none reaches RESTORE.md
func TestCellControls(t *testing.T) {
	// checking if the ESC, NUL or C1 CSI got through, or the line break and tab arent spaces
	if got, want := cell("a\x1b[31mred\x00\u009b\n|`\tb"), "a\ufffd[31mred\ufffd\ufffd \\|' b"; got != want {
		t.Errorf("cell = %q, want %q", got, want)
	}
}

// check that the applied-by-hand table links no host, email or URL in a name and writes no raw ESC
func TestOverviewAutolinksAndControls(t *testing.T) {
	unmanaged := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "www.acme.example", Provenance: unmanaged},
		{ApiVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "ops@acme.example.com", Provenance: unmanaged},
		{ApiVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "a\x1b[31mred", Provenance: unmanaged},
	}}
	md := NewOverview(s, false).markdown()
	// going over the rows the table should have
	for _, want := range []string{"| (cluster-scoped) | ClusterRole a\ufffd\\[31mred, ops\\@acme.example.com |", "| shop | ConfigMap www\\.acme.example |"} {
		// checking if the row is missing, if so a name got through raw
		if !strings.Contains(md, want) {
			t.Errorf("README section lacks %q:\n%s", want, md)
		}
	}
	// checking if a raw ESC made it in
	if strings.ContainsRune(md, 0x1b) {
		t.Errorf("README section has a raw ESC:\n%q", md)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
