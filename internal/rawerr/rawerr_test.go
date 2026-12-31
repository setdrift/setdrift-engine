package rawerr

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// root gives the module's root, where go list runs
func root(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// want is the comment marking a line rawerr must find
var want = regexp.MustCompile(`// want (\d+) `)

// check rawerr finds each way of turning an error into text in testdata/shapes, a line each, and nothing on the lines that keep an error an error
func TestShapes(t *testing.T) {
	r := root(t)
	found, err := Check(r, "./internal/rawerr/testdata/shapes")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(r, "internal/rawerr/testdata/shapes/shapes.go"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	wanted := map[int]string{}
	sc := bufio.NewScanner(f)
	// going through the file's lines for each want comment
	for line := 1; sc.Scan(); line++ {
		if m := want.FindStringSubmatch(sc.Text()); m != nil {
			wanted[line] = m[1]
		}
	}
	if len(wanted) < 79 {
		t.Fatalf("testdata has %d shapes, want at least 79", len(wanted))
	}
	got := map[int]bool{}
	for _, fd := range found {
		got[fd.Line] = true
		if _, ok := wanted[fd.Line]; !ok {
			t.Errorf("found where nothing is printed: %s", fd)
		}
	}
	for line, n := range wanted {
		if !got[line] {
			t.Errorf("shape %s at line %d not found", n, line)
		}
	}
}

// allow is one allowed place, how many findings it may have and why each is safe
type allow struct {
	n   int
	why string
}

// allowed are the places that may turn an error into text, by file, function and what was found, each with how many times and why
// each is checked to be found exactly that many times, so a second one of the same rule in the same function fails, and one no longer found gets taken off
var allowed = map[string]allow{
	// pflag's error for a flag the code names that doesnt exist, a mistake in the code that panics in every test, it holds the flag's name alone
	"cmd/setdrift/flagrules.go belongsUnder: an error given to panic":  {2, "pflag's error for a missing flag, a code mistake, panics in tests"},
	"cmd/setdrift/flagrules.go turnsOn: an error given to panic":       {1, "pflag's error for a missing flag, a code mistake, panics in tests"},
	"cmd/setdrift/flagrules.go cannotUseWith: an error given to panic": {2, "pflag's error for a missing flag, a code mistake, panics in tests"},
	// reads client-go's text to take the file's name and the parser's message apart, gives back the name and the message in redact.ParseError's form, never the text
	"cmd/setdrift/kubeconfig.go hiddenKubeconfig: Error() of an error": {1, "takes client-go's text apart, gives back its parts redacted"},
	// takes the request's URL out of the text, the error it gives unwraps to the one it came from, and Scrub, which prints it, finds its text changed so keeps only the form of what it wraps
	"cmd/setdrift/kubeconfig.go hideRequestURL: Error() of an error": {1, "takes the URL out, Scrub keeps only the forms of what it wraps"},
	// the text is only searched for client-go's fixed words, credentials, refused and certificate, each error given back wraps the error with %w for Scrub
	"cmd/setdrift/kubeconfig.go explainUnreachable: Error() of an error": {1, "only searched for fixed words, never given back"},
	// the API server's status message is only searched for RBAC's fixed escalation words, never given back, pinned by TestNotCheckedEscalation
	"pkg/verify/dryrun.go isEscalation: the field Message of k8s.io/apimachinery/pkg/apis/meta/v1.Status": {1, "only searched for fixed words, never given back, TestNotCheckedEscalation"},
	// reads the line number the YAML parser's text starts with, only the number is given back
	"cmd/setdrift/snapshotscan.go parseLine: Error() of an error": {1, "reads the line number alone"},
	// the role syncer's dry run is denied by its admission policy, which the API server's message names; only searched for the policy's name, never given back
	"internal/rolesync/sync.go deniedBy: the field Message of k8s.io/apimachinery/pkg/apis/meta/v1.Status": {1, "only searched for the policy's name, pinned by TestRoleSyncKind"},

	// the scrubbers themselves, which read an error's text to make it safe, pinned by TestScrubReviewForms, TestEncodedSecretsHidden, TestErrorTextStatus, TestRefusedBy and TestEndlessChain
	"internal/errclass/errclass.go URLKept: the field Op of net/url.Error":                                {2, "the method, kept only as a plain word"},
	"internal/errclass/errclass.go URLKept: the field URL of net/url.Error":                               {1, "parsed for its host alone"},
	"internal/errclass/errclass.go kept.form: Error() of an error":                                        {2, "the words Replace keeps, each checked"},
	"internal/errclass/errclass.go spans: Error() of an error":                                            {2, "finds where each wrapped error's text is"},
	"internal/errclass/errclass.go wrapped: an error given to slices.DeleteFunc as S":                     {1, "drops nils from the wrapped errors"},
	"internal/errclass/errclass.go words: an error given to reflect.TypeOf as any":                        {1, "reads the type's package"},
	"internal/errclass/errclass.go typeName: an error given to reflect.TypeOf as any":                     {1, "the type's name alone"},
	"internal/errclass/errclass.go requestURLs: the field URL of net/url.Error":                           {2, "taken out of the words"},
	"internal/errclass/errclass.go class: the field Op of net.OpError":                                    {1, "compared with dial"},
	"internal/errclass/errclass.go host: the field URL of net/url.Error":                                  {1, "parsed for its host alone"},
	"internal/errclass/errclass.go host: the field Name of net.DNSError":                                  {1, "the host looked up, kept by design"},
	"pkg/redact/cloudtext.go awsText: the field ServiceID of github.com/aws/smithy-go.OperationError":     {1, "the SDK's own name for the service"},
	"pkg/redact/cloudtext.go awsText: the field OperationName of github.com/aws/smithy-go.OperationError": {1, "the SDK's own name for the operation"},
	"pkg/redact/errtext.go statusText: the field Message of k8s.io/apimachinery/pkg/apis/meta/v1.Status":  {1, "only the API server's own sentences are read from it"},
	"pkg/redact/errtext.go statusClass: the field Message of k8s.io/apimachinery/pkg/apis/meta/v1.Status": {1, "only searched for fixed words"},
	"pkg/redact/parse.go ParseLine: Error() of an error":                                                  {1, "reads the line number alone"},

	// SetDrift's own words or a fixed answer, each pinned by the test named
	"pkg/azureinventory/arm.go tokenError.DescribeError: the field ErrorCode of github.com/Azure/azure-sdk-for-go/sdk/azcore/internal/exported.ResponseError": {1, "CloudText keeps a plain code alone, TestTokenFailurePrintsNoText"},
	"internal/text/keytemplate.go ParseKeyTemplate: Error() of an error":                                                                                      {1, "the parser's words about the user's own template, a credential in them taken out, TestKeyTemplateErrorHidesCredential"},
	"pkg/collect/access.go Identity: Error() of an error":                                                                                                     {1, "the user name a refusal names, never the rest, TestIdentityTakesTheNameAlone"},
	"pkg/collect/kbuild/kbuild.go buildOne: Error() of an error":                                                                                              {1, "matched for a fixed kind of failure, TestBuildErrorTakesNoText"},
	"pkg/collect/kbuild/kbuild.go BuildError: Error() of an error":                                                                                            {1, "matched for a fixed kind of failure, TestBuildErrorTakesNoText"},
	"pkg/collect/kbuild/kbuild.go failure: Error() of an error":                                                                                               {1, "compared with the package's own sentinel, TestBuildErrorTakesNoText"},
	"pkg/collect/kbuild/offline.go offlineError.Is: Error() of an error":                                                                                      {1, "compared with kustomize's fixed words, TestOfflineErrorIsHTTP"},
	"pkg/collect/kbuild/offline.go noGitFound: Error() of an error":                                                                                           {1, "searched for fixed words, TestOfflineNoGit"},
	"pkg/verify/dryrun.go explainApplyError: Error() of an error":                                                                                             {1, "searched for fixed words, the answer is fixed, TestExplainApplyErrorTakesNoText"},

	// the URL hideRequestURL takes out, and the host a lookup failed for
	"cmd/setdrift/kubeconfig.go hideRequestURL: the field URL of net/url.Error":     {2, "taken out of the words, TestScrubReviewForms"},
	"cmd/setdrift/kubeconfig.go explainUnreachable: the field Name of net.DNSError": {1, "the host looked up, kept by design"},
}

// scope is what TestNoRawErrorText checks, every package of the module, wherever the code that sends an error sits
var scope = []string{"./..."}

// check the scope reaches each binary, in-cluster package and public package, so taking one out fails here
func TestScope(t *testing.T) {
	cmd := exec.Command("go", append([]string{"list"}, scope...)...)
	cmd.Dir = root(t)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"cmd/agent", "cmd/gatekeeper", "cmd/setdrift", "internal/agent", "internal/gatekeeper", "internal/gatekeeper/contract", "internal/uplink", "pkg/translate", "pkg/profile", "pkg/redact"} {
		if !strings.Contains(string(out), "setdrift.io/setdrift-engine/"+p+"\n") {
			t.Errorf("scope leaves out %s", p)
		}
	}
}

// check no non-test file of the module turns an error into text as it is
// each error printed, logged, written or sent goes through redact.Scrub, redact.ErrorText or errclass.Replace, so what an API server, a webhook or the network sent never reaches stdout, stderr, a log or a file
func TestNoRawErrorText(t *testing.T) {
	found, err := Check(root(t), scope...)
	if err != nil {
		t.Fatal(err)
	}
	raw, stale := sortOut(found, allowed)
	for _, f := range raw {
		t.Errorf("an error turned into text as it is: %s", f)
	}
	for _, key := range stale {
		t.Errorf("allowed %s is no longer found, take it off", strconv.Quote(key))
	}
}

// check each test an allowed place says pins it is there
func TestAllowedPinned(t *testing.T) {
	out, err := exec.Command("git", "-C", root(t), "grep", "-h", "^func Test", "--untracked", "--", "*_test.go").Output()
	if err != nil {
		t.Skip("no git")
	}
	for key, a := range allowed {
		for _, name := range regexp.MustCompile(`\bTest\w+`).FindAllString(a.why, -1) {
			if !strings.Contains(string(out), "func "+name+"(") {
				t.Errorf("%s is pinned by %s, which isnt there", key, name)
			}
		}
	}
}

// sortOut takes what Check found and the allowed places, and gives back what isnt allowed, each finding past an allowed place's count included, and each allowed place found fewer times than its count
func sortOut(found []Finding, allowed map[string]allow) ([]Finding, []string) {
	var raw []Finding
	seen := map[string]int{}
	for _, f := range found {
		key := f.File + " " + f.Func + ": " + f.What
		if a, ok := allowed[key]; ok && seen[key] < a.n {
			seen[key]++
			continue
		}
		raw = append(raw, f)
	}
	var stale []string
	for key, a := range allowed {
		if seen[key] < a.n {
			stale = append(stale, key)
		}
	}
	return raw, stale
}

// check sortOut lets an allowed place through as many times as allowed, keeps another rule in the same function and a second of the same rule, and names an allowed place found fewer times
func TestSortOut(t *testing.T) {
	f := Finding{File: "a.go", Func: "f", What: "Error() of an error"}
	found := []Finding{f, {File: "a.go", Func: "f", What: "an error given to panic"}, f}
	raw, stale := sortOut(found, map[string]allow{"a.go f: Error() of an error": {1, "why"}, "b.go g: Error() of an error": {1, "why"}})
	if len(raw) != 2 || raw[0].What != "an error given to panic" || raw[1] != f || len(stale) != 1 || stale[0] != "b.go g: Error() of an error" {
		t.Errorf("raw %v, stale %v", raw, stale)
	}
	// checking another rule in an allowed function isnt let through, even while the allowed rule has room left
	if raw, _ := sortOut(found[1:2], map[string]allow{"a.go f: Error() of an error": {2, "why"}}); len(raw) != 1 {
		t.Errorf("another rule let through: raw %v", raw)
	}
	// checking a place allowed twice and found once is stale
	if _, stale := sortOut([]Finding{f}, map[string]allow{"a.go f: Error() of an error": {2, "why"}}); len(stale) != 1 {
		t.Errorf("found once of two: stale %v", stale)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
