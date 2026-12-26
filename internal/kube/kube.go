// Package kube holds the small Kubernetes helpers several SetDrift packages share, an apiVersion's group, a managedFields entry decoded, and telling an error about one object apart from one that stops a run
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
)

// Group takes an apiVersion and gives back its API group, "apps" for apps/v1 and "" for the core group's v1
func Group(apiVersion string) string {
	g, _, ok := strings.Cut(apiVersion, "/")
	// checking if theres no slash, if so its the core group, which has no name
	if !ok {
		return ""
	}
	return g
}

// FieldSet decodes the fields a managedFields entry owns, so callers can tell which manager set what
// it gives back nil and no error for an entry that records no fields
func FieldSet(e metav1.ManagedFieldsEntry) (*fieldpath.Set, error) {
	// checking if the entry records no fields, if so it gives back nil
	if e.FieldsV1 == nil {
		return nil, nil
	}
	// invoking fieldpath.NewSet for an empty set to decode into
	s := fieldpath.NewSet()
	// decoding the raw fieldsV1 json into the set
	if err := s.FromJSON(bytes.NewReader(e.FieldsV1.GetRawBytes())); err != nil {
		return nil, err
	}
	return s, nil
}

// metadataMaps are the metadata fields that hold a map or a list, which a managedFields entry can keep owning after what was in them is gone
var metadataMaps = map[string]bool{"labels": true, "annotations": true, "finalizers": true, "ownerReferences": true}

// OwnsNothing tells if the managedFields entry e is known to own nothing obj holds, its fields are empty or only metadata's labels, annotations, finalizers or owner references, which obj lacks or holds empty
// the API server drops an entry once it owns no field, but keeps one left owning an empty map, like a kubectl label entry after another manager took the label and then dropped it
// an entry that records no fields, or that can't be read, isn't known to own nothing, a snapshot may not keep them
func OwnsNothing(e metav1.ManagedFieldsEntry, obj map[string]any) bool {
	// invoking FieldSet to read the fields it owns, its defined above
	s, err := FieldSet(e)
	// checking if it records no fields or can't be read, if so what it owns isn't known
	if err != nil || s == nil {
		return false
	}
	return SetOwnsNothing(s, obj)
}

// SetOwnsNothing tells if the field set s owns nothing obj holds, the same way OwnsNothing does for an entry
func SetOwnsNothing(s *fieldpath.Set, obj map[string]any) bool {
	meta, _ := obj["metadata"].(map[string]any)
	nothing := true
	// going over the fields it owns, its leaves, for one that holds a value
	s.Leaves().Iterate(func(p fieldpath.Path) {
		// checking if its one of metadata's maps or lists, if not its taken as a value
		if len(p) != 2 || p[0].FieldName == nil || *p[0].FieldName != "metadata" || p[1].FieldName == nil || !metadataMaps[*p[1].FieldName] {
			nothing = false
			return
		}
		// checking if obj holds anything in it, if so the entry owns that
		switch v := meta[*p[1].FieldName].(type) {
		case map[string]any:
			nothing = nothing && len(v) == 0
		case []any:
			nothing = nothing && len(v) == 0
		case nil:
		default:
			nothing = false
		}
	})
	return nothing
}

// IsObjectError tells if err is the API server's answer about one request (Forbidden, NotFound, Invalid, a conflict and so on), which a caller can record and go on from
// cancellation, a deadline, rejected credentials or a broken connection are not, those stop the run
func IsObjectError(err error) bool {
	// checking if the run was cancelled, timed out or the credentials were rejected, if so its not about one object
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || apierrors.IsUnauthorized(err) {
		return false
	}
	// an error carrying an API status came from the server about this request
	// anything else, like a broken connection, didnt come from the server
	var status apierrors.APIStatus
	return errors.As(err, &status)
}

// kustomizeRemote matches a value kustomize would fetch over the network, using kustomize's own rules from its internal/git/repospec.go and loader
// a url it downloads or clones, ssh https http or file, a git user@host form, or a github.com path, with or without the git:: prefix kustomize strips
var kustomizeRemote = regexp.MustCompile(`(?i)^\s*(git::)?((ssh|https?|file)://|[a-z][a-z0-9-]*@|github\.com[/:])`)

// KustomizeRemote takes a value from a kustomization and tells if kustomize would fetch it remotely instead of reading a local file
func KustomizeRemote(ref string) bool { return kustomizeRemote.MatchString(ref) }

// kustomizeNotPaths are the kustomization fields whose values are never paths kustomize loads, like labels or an inline patch, so a url in them is fine
var kustomizeNotPaths = map[string]bool{
	"apiVersion": true, "kind": true, "metadata": true, "namespace": true, "namePrefix": true, "nameSuffix": true,
	"commonLabels": true, "commonAnnotations": true, "labels": true, "images": true, "replicas": true,
	"literals": true, "patch": true, "buildMetadata": true, "sortOptions": true, "vars": true, "options": true,
	"generatorOptions": true,
}

// KustomizeRemoteValue takes a decoded kustomization, or a part of one, and gives back the first string kustomize would fetch remotely
// it looks at every value except those under kustomizeNotPaths, so a new kustomize field that names files is covered too
func KustomizeRemoteValue(v any) (string, bool) {
	// checking what kind of value it is, a map and a list are searched, a string is matched with kube.KustomizeRemote, its defined above
	switch v := v.(type) {
	case string:
		return v, KustomizeRemote(v)
	case map[string]any:
		// going through each field that can hold paths, in key order so the answer is the same every run
		for _, key := range slices.Sorted(maps.Keys(v)) {
			child := v[key]
			// checking if the field never holds paths, if so its skipped
			if kustomizeNotPaths[key] {
				continue
			}
			// checking if anything under the field is remote, if so thats the answer
			if ref, ok := KustomizeRemoteValue(child); ok {
				return ref, true
			}
		}
	case []any:
		// going through each item of the list
		for _, child := range v {
			// checking if the item is remote, if so thats the answer
			if ref, ok := KustomizeRemoteValue(child); ok {
				return ref, true
			}
		}
	}
	return "", false
}

// ManifestAnnotation takes a snapshot's manifest JSON and a key, and gives back that annotation, empty when the manifest has none
func ManifestAnnotation(manifest, key string) string {
	// the one part of the manifest ManifestAnnotation reads
	var m struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	// the error is ignored since its a snapshot's manifest, JSON the export wrote
	_ = json.Unmarshal([]byte(manifest), &m)
	return m.Metadata.Annotations[key]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
