// puts Helm's ownership label and annotations back on the objects of a Helm release as they are written, so Helm can adopt them

package kustomize

import (
	"bytes"
	"encoding/json"
	"strings"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the label and annotations `helm install` and `helm upgrade` check before they take over an object that exists already
// normalize removes them from the snapshot, so a drift comparison doesnt show them, the export writes them back
const (
	helmManagedBy        = "app.kubernetes.io/managed-by"
	helmReleaseName      = "meta.helm.sh/release-name"
	helmReleaseNamespace = "meta.helm.sh/release-namespace"
)

// helmOwnership takes r and gives back its json manifest, with Helm's ownership metadata when a Helm release installed it
// without it, objects applied before their release is installed make `helm install` fail with invalid ownership metadata
// a low-confidence guess at Helm gets nothing, helmRelease is defined in restore_controllers.go
func helmOwnership(r *snapshotv1alpha1.Resource) ([]byte, error) {
	rel := helmRelease(r)
	// checking if no Helm release installed r, if so the manifest is written as it is
	if rel == "" {
		return []byte(r.ManifestJson), nil
	}
	ns, name, _ := strings.Cut(rel, "/")
	var m map[string]any
	// decoding with UseNumber so numbers are written back exactly as they were
	dec := json.NewDecoder(strings.NewReader(r.ManifestJson))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	meta, _ := m["metadata"].(map[string]any)
	// checking if the manifest has no metadata, if so theres nothing to name and its written as it is
	if meta == nil {
		return []byte(r.ManifestJson), nil
	}
	// setMeta sets key to value in the metadata map field, making the map when its missing
	setMeta := func(field, key, value string) {
		f, _ := meta[field].(map[string]any)
		if f == nil {
			f = map[string]any{}
			meta[field] = f
		}
		f[key] = value
	}
	// Helm itself sets these on every object it installs, so they match the source
	setMeta("labels", helmManagedBy, "Helm")
	setMeta("annotations", helmReleaseName, name)
	setMeta("annotations", helmReleaseNamespace, ns)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// leaving <, > and & as they are, the yaml step would turn them back anyway
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b.Bytes()), nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
