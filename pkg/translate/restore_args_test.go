// checks that no value from the export reaches aws, az, gcloud, crane or kubectl in a translation's RESTORE.md as an option, a file or a web address, and that prose and table cells never render one as a link or HTML

package translate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// hostileArgs are export values a CLI could read as something else, or markdown could render, each holds evil so the scan can tell them from RESTORE.md's own words
var hostileArgs = []string{
	"--evil=1", "-evil", "@evil", "x=@evil", "file://evil", "fileb://evil", "FILE://evil", "https://evil.example", "a,evil", "a|evil",
	"evil\nrm -rf ~", "`evil`", "[x](https://evil.example)<img src=evil>", "evil\u202e", "evil\u200b", "evil\u3164", "evil\u034f",
	"http://evil``a`<img src=evil>`b``", "a@evil`[x](https://evil.example)`",
}

// argStarts are the starts of a value a cloud CLI or kubectl reads as an option, a file, a page to fetch or JSON
var argStarts = []string{"-", "@", "[", "{", "file://", "fileb://", "http://", "https://"}

// hostileRestore gives back the translation's RESTORE.md for each target, with v in every value the export supplies, and in the target profile's region and registry
func hostileRestore(v string) map[platform.Distribution]string {
	imgs := []Image{
		{Ref: v, Host: "111122223333.dkr.ecr.us-east-2.amazonaws.com", Repo: v, Tag: ":" + v, Cloud: "aws", Region: v},
		{Ref: v, Host: v, Repo: "shop/web", Cloud: "aws", Region: "us-east-2"},
		{Ref: v, Host: "acmeshop.azurecr.io", Repo: v, Cloud: "azure", To: v, ToRepo: v},
		{Ref: "acmeshop.azurecr.io/shop/" + v, Host: "acmeshop.azurecr.io", Repo: "shop/" + v, Tag: "@sha256:" + v, Cloud: "azure"},
	}
	ids := []Identity{
		{Namespace: v, ServiceAccount: v, Cloud: "aws", ID: "arn:aws:iam::111122223333:role/" + v},
		{Namespace: "shop", ServiceAccount: v, Cloud: "aws", ID: v},
		{Namespace: v, ServiceAccount: v, Cloud: "azure", ID: v},
		{Namespace: "shop", ServiceAccount: v, Cloud: "gcp", ID: v},
		{Namespace: v, ServiceAccount: "web", Cloud: "gcp", ID: "web@example-project.iam.gserviceaccount.com"},
	}
	out := map[platform.Distribution]string{}
	// rendering RESTORE.md for each target
	for _, to := range []platform.Distribution{platform.AKS, platform.EKS, platform.GKE} {
		r := &Result{From: platform.Unknown, To: to, Dir: "translations/tx", Images: imgs, Identities: ids, NetworkPolicyEngine: "Calico", NetworkPolicies: 1,
			Patches:        []Patch{{Kind: "ConfigMap", Namespace: v, Name: v, Delete: true, Why: []string{"left out: " + v}}},
			CloudResources: []CloudResource{{Ref: "Bucket " + v, Cloud: "AWS", Operator: "ACK", Retain: "x", Choice: Equivalent, Equivalent: []string{"Bucket " + v}}},
			PolicyKinds:    []PolicyKindUse{{Key: v, Engines: "Cilium", EnforcedBy: []string{"Cilium"}, Count: 1, Engine: v, Choice: Require}},
			Profile:        &targetprofile.Profile{Target: targetprofile.Target{Region: v, Registry: v}},
		}
		shape := Shape{Nodes: 2, MilliCPU: 4000, MemoryBytes: 16 << 30, PodCIDRs: []string{v}, ServiceCIDRs: []string{v}}
		// invoking restore to write RESTORE.md, its defined in restore.go
		out[to] = restore(r, RestoreInfo{Cluster: v, SourceVersion: v, Volumes: []string{v + "/" + v}, Shape: shape})
	}
	return out
}

// shellWordsOf splits a command the way sh reads it into words, with quotes taken off and backslashes applied
func shellWordsOf(cmd string) []string {
	var out []string
	var cur strings.Builder
	in, quote := false, rune(0)
	rs := []rune(cmd)
	// reading the command rune by rune
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch {
			case r == '"':
				quote = 0
			case r == '\\' && i+1 < len(rs) && strings.ContainsRune("$`\"\\", rs[i+1]):
				i++
				cur.WriteRune(rs[i])
			default:
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == '\\' && i+1 < len(rs):
			i++
			cur.WriteRune(rs[i])
			in = true
		case r == ' ' || r == '\t' || r == '|' || r == ';' || r == '&' || r == '(' || r == ')' || r == '>' || r == '<':
			// checking if a word ends here
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
			// a comment runs to the end
			if r == ' ' && i+1 < len(rs) && rs[i+1] == '#' {
				return out
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	// checking if a word is left
	if in {
		out = append(out, cur.String())
	}
	return out
}

// badWords gives back the words of cmd that carry an export value (one holding evil) a CLI could read as something else, and how many words it has
// a word starting with - may only be an option RESTORE.md wrote, so its name before = must not hold evil, and no word or option value may start with -, @, [, {, file://, fileb:// or a web address and hold evil
func badWords(cmd string) (bad []string, words int) {
	for _, w := range shellWordsOf(cmd) {
		words++
		// checking if the word isnt an export value
		if !strings.Contains(strings.ToLower(w), "evil") {
			continue
		}
		value := w
		// checking if its an option, if so its name must be RESTORE.md's and its value is checked
		if strings.HasPrefix(w, "-") {
			name, v, ok := strings.Cut(w, "=")
			if strings.Contains(strings.ToLower(name), "evil") || !ok {
				bad = append(bad, w)
				continue
			}
			value = v
		}
		// checking if an option's value has an @ after any =, az reads key=@path as a file
		for _, after := range strings.Split(value, "=")[1:] {
			if !strings.HasPrefix(w, "-") {
				break
			}
			if strings.HasPrefix(strings.TrimLeftFunc(after, unicode.IsSpace), "@") {
				bad = append(bad, w)
				break
			}
		}
		// checking if the value starts as one a CLI reads as something else
		for _, pre := range argStarts {
			if strings.HasPrefix(strings.ToLower(strings.TrimLeftFunc(value, unicode.IsSpace)), pre) {
				bad = append(bad, w)
				break
			}
		}
		// checking if the value holds a line break or a character a reader can't see
		if strings.IndexFunc(w, unseen) >= 0 {
			bad = append(bad, w)
		}
	}
	return bad, words
}

// unseen reports if r is a rune a reader can't see as written, a control character, a format character (bidi, zero-width) or a blank letter
func unseen(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) ||
		slices.Contains([]rune{'\u115F', '\u1160', '\u2800', '\u3164', '\uFFA0'}, r)
}

// fenced gives back md's fenced blocks of lang, and md with every fenced block taken out
func fenced(md, lang string) (blocks []string, rest string) {
	var b strings.Builder
	lines := strings.Split(md, "\n")
	// going through the lines, a line of three or more backticks opens a block that a run as long closes
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		n := len(l) - len(strings.TrimLeft(l, "`"))
		// checking if its an opening fence
		if n < 3 {
			b.WriteString(l + "\n")
			continue
		}
		var body []string
		for i++; i < len(lines) && strings.TrimRight(lines[i], " ") != l[:n]; i++ {
			body = append(body, lines[i])
		}
		// checking if its the language asked for
		if l[n:] == lang {
			blocks = append(blocks, strings.Join(body, "\n"))
		}
	}
	return blocks, b.String()
}

// codeSpans gives back the code spans in md, outside fenced blocks, and the prose around them with each span made a space
func codeSpans(md string) (spans []string, prose string) {
	var b strings.Builder
	// going through md, a backslash escapes the next rune, a run of backticks opens a span that a run as long closes
	for i := 0; i < len(md); i++ {
		c := md[i]
		if c == '\\' && i+1 < len(md) {
			b.WriteString(md[i : i+2])
			i++
			continue
		}
		if c != '`' {
			b.WriteByte(c)
			continue
		}
		n := len(md[i:]) - len(strings.TrimLeft(md[i:], "`"))
		fence := md[i : i+n]
		// finding a closing run of exactly n backticks
		end := -1
		for j := i + n; j < len(md); {
			k := strings.Index(md[j:], fence)
			if k < 0 {
				break
			}
			k += j
			// checking if the run is exactly n long
			if k+n >= len(md) || md[k+n] != '`' {
				end = k
				break
			}
			j = k + n + len(md[k+n:]) - len(strings.TrimLeft(md[k+n:], "`"))
		}
		// checking if the span isnt closed, if so the backticks are text
		if end < 0 {
			b.WriteString(fence)
			i += n - 1
			continue
		}
		spans = append(spans, md[i+n:end])
		b.WriteByte(' ')
		i = end + n - 1
	}
	return spans, b.String()
}

// hostileProblems gives back what is wrong in a RESTORE.md written with v in every export value
// every command of every shell block, and every command in a code span, splits into words none of which is an option, file or web address the export supplied
// the prose outside code spans and blocks renders no link, image or HTML, has no bare address a renderer links, no hidden character, and every table row keeps its columns
func hostileProblems(md string) (problems []string, words int) {
	sh, rest := fenced(md, "sh")
	// going through every command of every shell block, commandLines is defined in restore_shell_test.go
	for _, block := range sh {
		for _, cmd := range commandLines(block) {
			bad, n := badWords(cmd)
			words += n
			for _, w := range bad {
				problems = append(problems, "command "+cmd+"  <<  "+w)
			}
			// checking if the command spans lines, a value with a line break in it runs the rest as another command
			if strings.Contains(strings.ToLower(cmd), "evil") && strings.Contains(cmd, "\n") {
				problems = append(problems, "command spans lines: "+cmd)
			}
		}
	}
	// checking if the JSON blocks still parse, a value that ends a JSON string would add to the policy
	jsonBlocks, _ := fenced(md, "json")
	for _, j := range jsonBlocks {
		if !json.Valid([]byte(j)) {
			problems = append(problems, "JSON block doesn't parse: "+j)
		}
	}
	spans, prose := codeSpans(rest)
	// going through the code spans that are commands, a reader copies them as they are
	for _, s := range spans {
		for _, tool := range []string{"aws ", "az ", "gcloud ", "crane ", "kubectl "} {
			if strings.HasPrefix(s, tool) {
				bad, n := badWords(s)
				words += n
				for _, w := range bad {
					problems = append(problems, "code span "+s+"  <<  "+w)
				}
			}
		}
	}
	// taking off the backslash escapes, what is left that reads as a link or HTML would render as one
	text := strings.NewReplacer(`\\`, "", `\[`, "", `\]`, "", `\<`, "", `\>`, "", `\&`, "", `\|`, "", "\\`", "").Replace(prose)
	for _, bad := range []string{"](", "<img", "evil.example"} {
		if strings.Contains(strings.ToLower(text), bad) {
			problems = append(problems, "prose renders "+bad)
		}
	}
	// checking if a raw backtick from the value is left in the prose, it would open a code span the value controls
	if strings.Contains(text, "`evil") || strings.Contains(text, "evil`") {
		problems = append(problems, "prose has a raw backtick from the value")
	}
	// checking if a hidden character reached the document as it is
	if i := strings.IndexFunc(md, func(r rune) bool { return r != '\n' && unseen(r) }); i >= 0 {
		problems = append(problems, "hidden character in the document near "+md[max(0, i-40):i])
	}
	// checking if every row of each table has as many cells as its header, a | from a value would add one
	cols := 0
	for _, l := range strings.Split(rest, "\n") {
		// checking if its a table row
		if !strings.HasPrefix(l, "|") {
			cols = 0
			continue
		}
		_, row := codeSpans(l)
		n := strings.Count(strings.ReplaceAll(row, `\|`, ""), "|")
		if cols == 0 {
			cols = n
		} else if n != cols {
			problems = append(problems, "table row has the wrong number of cells: "+l)
		}
	}
	return problems, words
}

// check that a translation's RESTORE.md passes no export value to a CLI as an option, a file or a web address, and renders none as markdown, for every target and every kind of hostile value
func TestTranslateRestoreArgsChecked(t *testing.T) {
	for _, v := range hostileArgs {
		total := 0
		for to, md := range hostileRestore(v) {
			problems, words := hostileProblems(md)
			total += words
			for _, p := range problems {
				t.Errorf("value %q, %s: %s", v, to, p)
			}
			// checking if the value is still there to read, so the test checks something
			if !strings.Contains(strings.ToLower(md), "evil") {
				t.Errorf("value %q, %s: the value isn't in RESTORE.md:\n%s", v, to, md)
			}
			// checking if the create command stayed in its block, a profile region it can't take leaves the placeholder, not the command to run by hand
			if sh, _ := fenced(md, "sh"); to == platform.AKS && !strings.Contains(strings.Join(sh, "\n"), "az aks create --resource-group '<resource group>' --name '<new cluster>' --location '<location>'") {
				t.Errorf("value %q, %s: the create command left its block:\n%s", v, to, md)
			}
		}
		// checking if the commands rendered, so the scan checks something
		if total < 100 {
			t.Errorf("value %q: only %d words in the commands", v, total)
		}
	}
}

// check that a lost zone redundancy row names a StorageClass from the export as text, never a link or HTML
func TestTranslateRestoreLostEscaped(t *testing.T) {
	const name = "[x](https://evil.example)<img src=evil>"
	sc := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: '" + name + "'}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_ZRS}"
	objs := []*unstructured.Unstructured{u(t, sc)}
	d := Decision{Feature: "zone-redundancy/" + name, Choose: MultiAZ}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// taking the decision the translation asked for, with its basis, multi-az lists the redundancy as lost
	if got := decisionFor(r, d.Feature); got != nil {
		d = *got
		d.Choose = MultiAZ
	}
	if r, err = Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{d}, Source{}); err != nil {
		t.Fatal(err)
	}
	// checking if the redundancy is listed, so the test checks something
	if len(r.Lost) != 1 {
		t.Fatalf("lost: %+v", r.Lost)
	}
	md := restore(r, RestoreInfo{Cluster: "prod"})
	problems, _ := hostileProblems(md)
	for _, p := range problems {
		t.Errorf("%s\n%s", p, md)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
