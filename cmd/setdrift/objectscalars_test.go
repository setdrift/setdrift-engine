// tests that snapshot scan and export find a credential in any field of an object, kind, apiVersion, metadata and status included

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scalarFiles are manifests with a credential in a field the redactor used to skip, each with the object and path scan must list
var scalarFiles = []struct {
	name, body, want string
}{
	{"kind", "apiVersion: v1\nkind: {password: Hunter2Hunter2}\nmetadata: {name: shop}\n", "kind.password"},
	{"apiversion", "apiVersion: AKIAIOSFODNN7EXAMPLE\nkind: ConfigMap\nmetadata: {name: shop, namespace: acme}\n", "ConfigMap acme/shop  apiVersion"},
	{"label", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop, namespace: acme, labels: {k: AKIAIOSFODNN7EXAMPLE}}\n", "ConfigMap acme/shop  metadata.labels.k"},
	{"annotation", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop, namespace: acme, annotations: {a: AKIAIOSFODNN7EXAMPLE, b: {c: 1}}}\n", "ConfigMap acme/shop  metadata.annotations.a"},
	{"status", "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: shop, namespace: acme}\nstatus: {k: AKIAIOSFODNN7EXAMPLE}\n", "Deployment acme/shop  status.k"},
	{"list item", "apiVersion: v1\nkind: List\nitems:\n- {password: Hunter2Hunter2}\n", "  password"},
	{"list item with a kind", "apiVersion: v1\nkind: List\nitems:\n- {kind: ConfigMap, password: Hunter2Hunter2}\n", "ConfigMap   password"},
	{"top-level field", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop, namespace: acme}\npassword: Hunter2Hunter2\n", "ConfigMap acme/shop  password"},
}

// holdsValue tells if text holds one of the fake credentials in scalarFiles
func holdsValue(text string) bool {
	return strings.Contains(text, "Hunter2") || strings.Contains(text, "AKIAIOSFODNN7EXAMPLE")
}

// check that scan lists each value by its path, ends with status 1 and never prints the value
func TestSnapshotScanEveryScalar(t *testing.T) {
	for _, c := range scalarFiles {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "shop.yaml")
			if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := runCmd(t, "snapshot", "scan", p)
			var ee *exitError
			// checking if it ended with status 1, listed the path and kept the value out
			if !errors.As(err, &ee) || ee.code != 1 {
				t.Fatalf("err = %v, want exit status 1, stderr %s", err, stderr)
			}
			if !strings.Contains(stdout, c.want) {
				t.Errorf("stdout lacks %q:\n%s", c.want, stdout)
			}
			if holdsValue(stdout + stderr) {
				t.Error("the output holds the value")
			}
		})
	}
}

// check that export never writes or prints the value, it either redacts it or refuses a file a cluster could never hold
func TestExportEveryScalar(t *testing.T) {
	for _, c := range scalarFiles {
		t.Run(c.name, func(t *testing.T) {
			in, out := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(in, "shop.yaml"), []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "test", "-o", out)
			// checking if the value is in what it printed, or in its error
			if holdsValue(stdout + stderr) {
				t.Error("the output holds the value")
			}
			if err != nil && holdsValue(err.Error()) {
				t.Error("the error holds the value")
			}
			// going through every file the export wrote, none may hold the value
			walkErr := filepath.Walk(out, func(p string, fi os.FileInfo, err error) error {
				if err != nil || fi.IsDir() {
					return err
				}
				b, err := os.ReadFile(p) //#nosec G304 -- a file this test's export wrote
				if err != nil {
					return err
				}
				if holdsValue(string(b)) {
					t.Errorf("%s holds the value", p)
				}
				return nil
			})
			if walkErr != nil {
				t.Fatal(walkErr)
			}
		})
	}
}

// slackToken is a fake Slack bot token, split so the secret scan doesnt take this file for one
const slackToken = "xoxb-" + "123456789012-1234567890123-abcdefghijklmnopqrstuvwx"

// identityFiles are manifests with a credential in a field that names the object, each with the line scan must print, the field hidden and its path kept
var identityFiles = []struct {
	name, body, want string
}{
	{"kind", "apiVersion: v1\nkind: AKIAIOSFODNN7EXAMPLE\nmetadata: {name: shop, namespace: acme}\n", "(kind hidden) acme/shop  kind"},
	{"name", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + slackToken + ", namespace: acme}\n", "ConfigMap acme/(name hidden)  metadata.name"},
	{"namespace", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop, namespace: " + slackToken + "}\n", "ConfigMap (namespace hidden)/shop  metadata.namespace"},
	// a kind with no namespace and no CRD gets a SCOPE_UNKNOWN finding, which must not name it
	{"kind of unknown scope", "apiVersion: acme.io/v1\nkind: AKIAIOSFODNN7EXAMPLE\nmetadata: {name: web}\n", "(kind hidden) web  kind"},
}

// check that scan never prints a credential in the fields that name an object, its stand-in takes its place in the label and the path is kept
// and that export keeps the object out and never writes or prints the value
func TestSnapshotScanHidesIdentity(t *testing.T) {
	for _, c := range identityFiles {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "shop.yaml")
			if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := runCmd(t, "snapshot", "scan", p)
			var ee *exitError
			// checking if it ended with status 1, printed the stand-in and the path, and kept the value out
			if !errors.As(err, &ee) || ee.code != 1 {
				t.Fatalf("err = %v, want exit status 1, stderr %s", err, stderr)
			}
			if !strings.Contains(stdout, c.want) {
				t.Errorf("stdout lacks %q:\n%s", c.want, stdout)
			}
			if holdsIdentity(stdout + stderr) {
				t.Errorf("the output holds the value:\n%s", stdout)
			}
			// checking if export keeps the object out without the value anywhere
			out := t.TempDir()
			stdout, stderr, err = runCmd(t, "export", "--from-dir", filepath.Dir(p), "--cluster-name", "test", "-o", out)
			if err != nil {
				t.Fatalf("export: %v, stderr %s", err, stderr)
			}
			if holdsIdentity(stdout + stderr) {
				t.Error("the export's output holds the value")
			}
			walkErr := filepath.Walk(out, func(p string, fi os.FileInfo, err error) error {
				if err != nil || fi.IsDir() {
					return err
				}
				b, err := os.ReadFile(p) //#nosec G304 -- a file this test's export wrote
				if err != nil {
					return err
				}
				if holdsIdentity(string(b)) {
					t.Errorf("%s holds the value", p)
				}
				return nil
			})
			if walkErr != nil {
				t.Fatal(walkErr)
			}
		})
	}
}

// holdsIdentity tells if text holds one of the fake credentials in identityFiles
func holdsIdentity(text string) bool {
	return strings.Contains(text, "AKIAIOSFODNN7EXAMPLE") || strings.Contains(text, "xoxb-")
}

// check that scan never prints a credential in a file's path, in the layout older exports wrote, namespaces/<namespace>/<kind>/<name>.yaml
// a part of the path that holds a hidden namespace or name, like app-<name>.yaml, is its stand-in, and so is a part that holds a name another file hides
func TestSnapshotScanHidesPath(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "namespaces", slackToken, "configmap")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(dir, "app-AKIAIOSFODNN7EXAMPLE.yaml"):  "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app-AKIAIOSFODNN7EXAMPLE, namespace: " + slackToken + "}\ndata: {a: b}\n",
		filepath.Join(root, "ev.yaml"):                       "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: AKIAIOSFODNN7EXAMPLE}\n",
		filepath.Join(root, "AKIAIOSFODNN7EXAMPLE-old.yaml"): "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop, namespace: acme, labels: {k: Hunter2Hunter2Hunter2}}\nstatus: {k: AKIAIOSFODNN7EXAMPLE}\n",
	}
	for p, body := range files {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runCmd(t, "snapshot", "scan", root)
	var ee *exitError
	// checking if it ended with status 1, printed the stand-ins in the path and kept the values out
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("err = %v, want exit status 1, stderr %s", err, stderr)
	}
	for _, want := range []string{
		filepath.Join("namespaces", "(namespace hidden)", "configmap", "(name hidden)") + "  ConfigMap (namespace hidden)/(name hidden)  metadata.namespace",
		filepath.Join(root, "(name hidden)") + "  ConfigMap acme/shop  status.k",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if holdsIdentity(stdout + stderr) {
		t.Errorf("the output holds the value:\n%s", stdout)
	}
}

// check that export counts the objects it left out for a credential in a field that names them, on stdout, in README.md and in RESTORE.md, with --no-snapshot too, and names none
func TestExportCountsLeftOut(t *testing.T) {
	in := t.TempDir()
	body := "apiVersion: v1\nkind: Namespace\nmetadata: {name: " + slackToken + "}\n---\n" +
		"apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: shop, namespace: " + slackToken + "}\n---\n" +
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: AKIAIOSFODNN7EXAMPLE, namespace: acme}\n---\n" +
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop, namespace: acme}\ndata: {a: b}\n"
	if err := os.WriteFile(filepath.Join(in, "shop.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	const want = "3 resources left out because a name, namespace or kind holds a credential"
	for _, flags := range [][]string{nil, {"--no-snapshot"}} {
		out := t.TempDir()
		stdout, stderr, err := runCmd(t, append([]string{"export", "--from-dir", in, "--cluster-name", "test", "-o", out}, flags...)...)
		if err != nil {
			t.Fatalf("export %v: %v, stderr %s", flags, err, stderr)
		}
		// checking if stdout counts them and nothing printed holds a value
		if !strings.Contains(stdout, want) {
			t.Errorf("%v: stdout lacks %q:\n%s", flags, want, stdout)
		}
		if holdsIdentity(stdout + stderr) {
			t.Errorf("%v: the output holds the value", flags)
		}
		// checking if README.md and RESTORE.md count them too
		for _, f := range []string{"README.md", "RESTORE.md"} {
			b, err := os.ReadFile(filepath.Join(out, "clusters", "test", f)) //#nosec G304 -- a file this test's export wrote
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), want) {
				t.Errorf("%v: %s lacks %q", flags, f, want)
			}
			if holdsIdentity(string(b)) {
				t.Errorf("%v: %s holds the value", flags, f)
			}
		}
	}
}

// check that scan hides a part of a path that holds a credential by itself, as an export changes a name it puts in a path, and in the error for a file it cant read
// a ClusterRole system:<token> is written as system_<token>, an apiVersion <token>/v1 gives the kind directory widget.<token>, a long name is cut and hashed,
// a kustomization.yaml names its namespace only in its directory, a part can be URL-encoded, and a snapshot that doesnt parse is an error naming its path
func TestSnapshotScanHidesPathParts(t *testing.T) {
	long := slackToken + "-" + strings.Repeat("a", 180) + "-0123456789"
	cases := []struct {
		name, path, body, want string
	}{
		{"colon", "cluster/clusterrole.rbac.authorization.k8s.io/system_" + slackToken + ".yaml",
			"apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata: {name: \"system:" + slackToken + "\"}\n", "clusterrole.rbac.authorization.k8s.io/(hidden)  ClusterRole (name hidden)"},
		{"kind directory", "namespaces/shop/widget." + slackToken + "/web.yaml",
			"apiVersion: " + slackToken + "/v1\nkind: Widget\nmetadata: {name: web, namespace: shop}\n", "namespaces/shop/(hidden)/web.yaml  Widget shop/web  apiVersion"},
		{"long name", "namespaces/shop/configmap/" + long[:200] + ".yaml",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + long + ", namespace: shop}\n", "configmap/(hidden)  ConfigMap shop/(name hidden)"},
		{"kustomization", "namespaces/" + slackToken + "/kustomization.yaml",
			"apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nnamespace: " + slackToken + "\nresources: []\n", "namespaces/(hidden)/kustomization.yaml"},
		{"another directory", "namespaces/" + slackToken + "-old/x.yaml",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x, namespace: shop}\ndata: {k: " + slackToken + "}\n", "namespaces/(hidden)/x.yaml  ConfigMap shop/x  data.k"},
		{"encoded", "namespaces/system%3A" + slackToken + "/x.yaml",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x, namespace: shop}\ndata: {k: " + slackToken + "}\n", "namespaces/(hidden)/x.yaml  ConfigMap shop/x  data.k"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			p := filepath.Join(root, filepath.FromSlash(c.path))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := runCmd(t, "snapshot", "scan", root)
			var ee *exitError
			// checking if it ended with status 1, printed the stand-in and kept the value out
			if !errors.As(err, &ee) || ee.code != 1 {
				t.Fatalf("err = %v, want exit status 1, stderr %s", err, stderr)
			}
			if !strings.Contains(stdout, filepath.FromSlash(c.want)) {
				t.Errorf("stdout lacks %q:\n%s", c.want, stdout)
			}
			if holdsIdentity(stdout + stderr) {
				t.Errorf("the output holds the value:\n%s", stdout)
			}
		})
	}
	// a snapshot that doesnt parse, in a directory named after a credential
	t.Run("error", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "namespaces", slackToken)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "snapshot.pb"), []byte("not a snapshot"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, err := runCmd(t, "snapshot", "scan", dir)
		// checking if it failed, with the path hidden in the error
		if err == nil {
			t.Fatal("scan read a file thats not a snapshot")
		}
		if holdsIdentity(err.Error()+stderr) || !strings.Contains(err.Error(), "(hidden)") {
			t.Errorf("err = %v, want the path hidden", err)
		}
	})
}

// check that an object the input has twice, kept out for a credential in its name, counts once
func TestExportCountsDuplicateOnce(t *testing.T) {
	in := t.TempDir()
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + slackToken + ", namespace: shop}\n---\n" +
		"apiVersion: v1\nkind: Namespace\nmetadata: {name: " + slackToken + "}\n---\n" +
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: inside, namespace: " + slackToken + "}\n---\n" +
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web, namespace: shop}\ndata: {a: b}\n"
	for _, f := range []string{"a.yaml", "b.yaml"} {
		if err := os.WriteFile(filepath.Join(in, f), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "test", "-o", t.TempDir(), "--no-snapshot")
	if err != nil {
		t.Fatalf("export: %v, stderr %s", err, stderr)
	}
	// checking if each is counted once
	if want := "3 resources left out because"; !strings.Contains(stdout, want) {
		t.Errorf("stdout lacks %q:\n%s", want, stdout)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
