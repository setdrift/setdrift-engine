// finds the keys that look like secrets in an export, so every text written about it shows each as its stand-in (redact.KeyHider)
// the salt is made from the cluster's identity, its name and its kube-system uid, so the export, its translations, verify and a later export of the cluster show one key as one stand-in

package kustomize

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/apimachinery/pkg/util/yaml"

	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// SnapshotHider takes a snapshot and a salt, and gives back a KeyHider holding the keys of every resource in it
func SnapshotHider(s *snapshotv1alpha1.Snapshot, salt string) *redact.KeyHider {
	h := redact.NewKeyHider(salt)
	// going through the resources, adding each one's keys
	for _, r := range s.GetResources() {
		h.AddManifest(r.GetManifestJson())
	}
	return h
}

// SnapshotSalt takes a snapshot and gives back the salt its keys' stand-ins are made with, from its cluster's identity
func SnapshotSalt(s *snapshotv1alpha1.Snapshot) string {
	uid := ""
	// going through the resources to find the kube-system Namespace, as exportInfo does
	for _, r := range s.GetResources() {
		if r.ApiVersion == "v1" && r.Kind == "Namespace" && r.Name == "kube-system" {
			uid = r.SourceUid
		}
	}
	// invoking clusterSalt, its defined below
	return clusterSalt(s.GetCluster().GetName(), uid)
}

// ExportSalt takes a cluster's directory in an export and gives back the salt its keys' stand-ins are made with, the salt SnapshotSalt gave its snapshot
// an export whose ExportInfoFile cant be read takes the directory's name for the cluster's
func ExportSalt(root string) string {
	info, err := ReadExportInfo(root)
	if err != nil || info == nil {
		return clusterSalt(filepath.Base(root), "")
	}
	return clusterSalt(info.Cluster, info.KubeSystemUID)
}

// clusterSalt takes a cluster's name and kube-system uid and gives back a salt made from them
// its kept nowhere, so no file holds a random-looking value a scanner reads as a credential, and a cluster's stand-ins stay the same across exports
func clusterSalt(cluster, uid string) string {
	sum := sha256.Sum256([]byte("setdrift key stand-ins\x00" + cluster + "\x00" + uid))
	return hex.EncodeToString(sum[:16])
}

// ExportHider takes a cluster's directory in an export and gives back a KeyHider holding the keys of every manifest in it, with the export's salt
// its for what reads an export, like translate and verify, a manifest that cant be read holds no keys it knows
func ExportHider(root string) *redact.KeyHider {
	h := redact.NewKeyHider(ExportSalt(root))
	// going through the files, reading each manifest, a walk error leaves the keys found so far
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		// a manifest, held back ones included, like redacted/....yaml.redacted
		name := d.Name()
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".redacted") {
			return nil
		}
		b, err := os.ReadFile(path) //#nosec G304 -- a file in the export the user named
		if err != nil {
			return nil
		}
		// invoking addManifests to add each document's keys, its defined below
		addManifests(h, b)
		return nil
	})
	return h
}

// addManifests takes a file of YAML documents and adds the keys of each one thats an object
func addManifests(h *redact.KeyHider, b []byte) {
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(b), 4096)
	for {
		var obj map[string]any
		err := dec.Decode(&obj)
		if obj != nil {
			h.AddObject(obj)
		}
		// checking if its the end, or a document that cant be read, if so the rest isnt read
		if err != nil {
			return
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
