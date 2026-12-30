// tests that the files SetDrift reads back keep their ids as written, that a profile and a snapshot hide keys only in their text, and that ExportHider finds the keys of every manifest in an export

package kustomize

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// hexPart is a made-up hex key part with digits, the shape a hider takes as a secret, uidPart a made-up uuid, built in two parts so secret scanners dont flag this file
const (
	hexPart = "9f86d081884c" + "7d659a2feaa0"
	uidPart = "3b1f6c2e-8d4a-4f7b-" + "9c1e-5a2d7e4f8b06"
)

// keyedSnapshot gives back a snapshot whose kube-system uid is also an annotation key's name, and whose ServiceAccount's name holds a key's part, with a profile and findings quoting the keys
func keyedSnapshot() *snapshotv1alpha1.Snapshot {
	ks := typed("v1", "Namespace", "", "kube-system", "")
	ks.SourceUid = uidPart
	cm := typed("v1", "ConfigMap", "shop", "cfg", `,"data":{"x":"y"}`)
	cm.ManifestJson = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"cfg","namespace":"shop","annotations":{"acme.com/` + uidPart + `":"a","acme.com/` + hexPart + `":"b"}}}`
	cm.Findings = []*snapshotv1alpha1.Finding{{Code: "TEST", Message: "annotation acme.com/" + hexPart + " is read by nothing here"}}
	return &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Classification: &snapshotv1alpha1.Platform{
			Evidence: []*snapshotv1alpha1.PlatformEvidence{{Source: "object", Detail: "annotation acme.com/" + hexPart}},
		}},
		Resources: []*snapshotv1alpha1.Resource{ks, cm, typed("v1", "ServiceAccount", "shop", "web-"+hexPart, "")},
		Findings:  []*snapshotv1alpha1.Finding{{Code: "TEST", Message: "seen acme.com/" + hexPart}},
		Inventory: &snapshotv1alpha1.Inventory{Profile: &snapshotv1alpha1.Profile{
			Cloud:     &snapshotv1alpha1.ProfileCloud{Account: uidPart},
			NodePools: []*snapshotv1alpha1.ProfileNodePool{{Name: "ng-1", Labels: []string{"acme.com/" + hexPart + "=x"}}},
			Evidence:  []*snapshotv1alpha1.ProfileEvidence{{Value: "label acme.com/" + hexPart, Source: "Node"}},
		}},
	}
}

// check that .setdrift-export keeps the kube-system uid as read when a key is named by it, and profile.json keeps its ids but hides the keys in its labels and evidence
func TestReadBackFilesKeepIDs(t *testing.T) {
	s := keyedSnapshot()
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	info, err := ReadExportInfo(root)
	if err != nil {
		t.Fatal(err)
	}
	// checking the uid read back is the cluster's, so verify's cluster identity and the salt stay the same
	if info.KubeSystemUID != uidPart {
		t.Errorf(".setdrift-export's kubeSystemUID is %q, want %q", info.KubeSystemUID, uidPart)
	}
	if got, want := ExportSalt(root), SnapshotSalt(s); got != want {
		t.Errorf("the export's salt %s isnt the snapshot's %s", got, want)
	}
	b, err := os.ReadFile(filepath.Join(root, ProfileDir, "profile.json")) // #nosec G304 -- a file the test wrote
	if err != nil {
		t.Fatal(err)
	}
	// checking the account, an id, is kept, and the label and evidence show the stand-in
	if !strings.Contains(string(b), uidPart) {
		t.Errorf("profile.json lost its account %s:\n%s", uidPart, b)
	}
	if strings.Contains(string(b), hexPart) {
		t.Errorf("profile.json shows the key part %s:\n%s", hexPart, b)
	}
}

// check that HideSnapshotText hides the keys in findings and evidence and keeps every manifest and name as read
func TestHideSnapshotText(t *testing.T) {
	s := keyedSnapshot()
	want := s.Resources[1].ManifestJson
	HideSnapshotText(SnapshotHider(s, SnapshotSalt(s)), s)
	if s.Resources[1].ManifestJson != want {
		t.Errorf("the manifest changed: %s", s.Resources[1].ManifestJson)
	}
	if s.Resources[2].Name != "web-"+hexPart {
		t.Errorf("the ServiceAccount's name changed: %s", s.Resources[2].Name)
	}
	for where, text := range map[string]string{
		"snapshot finding":     s.Findings[0].Message,
		"resource finding":     s.Resources[1].Findings[0].Message,
		"platform evidence":    s.Cluster.Classification.Evidence[0].Detail,
		"profile evidence":     s.Inventory.Profile.Evidence[0].Value,
		"profile pool's label": s.Inventory.Profile.NodePools[0].Labels[0],
	} {
		// the pool's label is hidden only in profile.json, the snapshot's profile keeps it as data
		if where == "profile pool's label" {
			if !strings.Contains(text, hexPart) {
				t.Errorf("%s was changed: %s", where, text)
			}
			continue
		}
		if strings.Contains(text, hexPart) || !strings.Contains(text, "redacted-key-") {
			t.Errorf("%s isnt hidden: %s", where, text)
		}
	}
	// a nil hider or snapshot changes nothing
	HideSnapshotText(nil, s)
	HideSnapshotText(SnapshotHider(s, ""), nil)
}

// check that ExportHider finds the keys in a JSON file and in the documents after one it cant read
func TestExportHiderReadsEveryDocument(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"a.yaml": "kind: [unclosed\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n  annotations:\n    acme.com/" + hexPart + "-yaml: x\n",
		"b.json": `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"b","annotations":{"acme.com/` + hexPart + `-json":"x"}}}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := ExportHider(root)
	for _, k := range []string{"acme.com/" + hexPart + "-yaml", "acme.com/" + hexPart + "-json"} {
		if _, ok := h.StandIn(k); !ok {
			t.Errorf("ExportHider didnt find %s", k)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
