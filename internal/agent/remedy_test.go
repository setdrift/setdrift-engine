package agent

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// printed finds each command a remedy prints, the one in brackets, or the find and the delete after it
var printed = []*regexp.Regexp{
	regexp.MustCompile(`\((kubectl .*?), if nothing else needs it\)`),
	regexp.MustCompile(`find it with (kubectl .*?), then run (kubectl .*?), if nothing else needs it`),
}

// words runs a printed command in a real shell, kubectl and grep giving back their arguments, in a directory with files a glob would match
func words(t *testing.T, cmd string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/matched-by-a-glob", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// a pipe into grep keeps kubectl's words too
	c := exec.Command("sh", "-c", `kubectl() { printf '%s\n' "$@"; }; grep() { cat; printf '%s\n' '|' "$@"; }; `+cmd)
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		t.Fatalf("%q doesn't run: %v", cmd, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
}

// checkCommands checks every command in msg names exactly the object, or finds it, nothing else
func checkCommands(t *testing.T, msg, kind, name, ns string) {
	t.Helper()
	var cmds []string
	for _, re := range printed {
		for _, m := range re.FindAllStringSubmatch(msg, -1) {
			cmds = append(cmds, m[1:]...)
		}
	}
	if len(cmds) == 0 {
		t.Errorf("no command in %q", msg)
	}
	for _, cmd := range cmds {
		// the placeholders a person fills in fail in a shell as they are, so theyre filled in here
		filled := strings.NewReplacer("<name>", "FILL_NAME", "<namespace>", "FILL_NS").Replace(cmd)
		w := words(t, filled)
		if !slices.Contains(w, "delete") {
			continue
		}
		want := []string{"delete", kind, name}
		if name == "" {
			want[2] = "FILL_NAME"
		}
		if kind == "rolebinding" {
			if ns == "" {
				want = append(want, "-n", "FILL_NS")
			} else {
				want = append([]string{"-n", ns}, want...)
			}
		}
		if !slices.Equal(w, want) {
			t.Errorf("%q runs as %q, want %q", cmd, w, want)
		}
	}
}

func TestRemedyCommandsAreSafeToPaste(t *testing.T) {
	const hex = "9f8e7d6c5b4a39281706f5e4d3c2b1a0"
	// each name as RBAC writes it, and whether it may be printed
	names := map[string]bool{
		"shop-admin": true, "acme.shop.admin": true, "system:shop": true, "*": true, "token-cleaner": true,
		"a$(id)": false, "a;rm": false, "a`id`": false, "-shop": false, "a b": false, "a'b": false, hex: false,
		"shop-cookie": true, "db-password:admin": true,
	}
	namespaces := map[string]bool{"shop": true, "acme-1": true, "": false, hex: false, "*": false, "a.b": false, "a;b": false}
	for name, keptName := range names {
		for _, kind := range []string{"ClusterRoleBinding", "RoleBinding"} {
			for ns, keptNs := range namespaces {
				for _, sa := range []string{"setdrift-agent", ""} {
					ref := name
					if kind == "RoleBinding" {
						ref += "/" + ns
					} else if ns != "shop" {
						continue
					}
					e := &ExcessPermissionError{Namespace: "setdrift", ServiceAccount: sa, Excess: []ExcessPermission{{Verb: "get", Resource: "secrets",
						GrantedBy: grantedBy(`RBAC: allowed by ` + kind + ` "` + ref + `" of ClusterRole "admin" to ServiceAccount "x/y"`)}}}
					// invoking errorText, what the agent prints
					msg := errorText(e)
					wantName, wantNs := "", ""
					// a name the words' redactor would change in a command isnt printed in one
					// cookie takes what follows a space, so its printed only where nothing does
					if keptName && !strings.Contains(name, "password") && (!strings.Contains(name, "cookie") || kind == "ClusterRoleBinding" || keptNs) {
						wantName = name
					}
					if keptNs {
						wantNs = ns
					}
					t.Run(kind+" "+ref+" "+sa, func(t *testing.T) {
						checkCommands(t, msg, strings.ToLower(kind), wantName, wantNs)
					})
				}
			}
		}
	}
}

// check a name the words' redactor would change is never put in a command, even where the sentence before it stays
func TestRemedyNameTheRedactorChanges(t *testing.T) {
	const name = "shop-token:abc"
	for _, granted := range []string{`ClusterRoleBinding "` + name + `"`, `RoleBinding "` + name + `/shop"`, `RoleBinding "` + name + `/"`} {
		if got := remedy(granted, "it", "setdrift", "setdrift-agent"); strings.Contains(got, "delete clusterrolebinding "+name) || strings.Contains(got, "delete rolebinding "+name) || !strings.Contains(got, "<name>") {
			t.Errorf("%q", got)
		}
	}
}

// check a message cut to its limit never cuts a command short, which could name another object
func TestRemedyCommandNeverCut(t *testing.T) {
	for pad := 0; pad < 400; pad += 3 {
		var excess []ExcessPermission
		for i := range 40 {
			ns := "shop-" + strings.Repeat("x-", i%3) + "a"
			excess = append(excess, ExcessPermission{Verb: "get", Resource: "secrets", Namespace: ns,
				GrantedBy: `RoleBinding "shop-` + strings.Repeat("a-", 20+i) + `end/` + ns + `"`})
		}
		e := &ExcessPermissionError{Namespace: "setdrift", ServiceAccount: "a" + strings.Repeat("-a", pad), Excess: excess}
		msg := e.Error()
		if len(msg) > maxMessage {
			t.Fatalf("%d bytes", len(msg))
		}
		for _, m := range regexp.MustCompile(`kubectl`).FindAllStringIndex(msg, -1) {
			if !strings.Contains(msg[m[0]:], "if nothing else needs it") {
				t.Fatalf("pad %d, a command is cut: %q", pad, msg[m[0]:])
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
