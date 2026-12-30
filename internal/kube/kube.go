// Package kube holds the small Kubernetes helpers several SetDrift packages share, an apiVersion's group, a managedFields entry decoded, and telling an error about one object apart from one that stops a run
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"setdrift.io/setdrift-engine/internal/deadline"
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

// metadataMaps are the metadata fields that hold a map, which a managedFields entry can keep owning after every key in them went to another manager
var metadataMaps = map[string]bool{"labels": true, "annotations": true}

// Lists is an object's finalizers, owner references and managedFields, what OwnsNothing reads, like a *unstructured.Unstructured
type Lists interface {
	GetFinalizers() []string
	GetOwnerReferences() []metav1.OwnerReference
	GetManagedFields() []metav1.ManagedFieldsEntry
}

// OwnsNothing tells if the managedFields entry e of object o is known to own nothing, its fields are empty or only metadata's labels or annotations with no key named in them, or a bare finalizers or owner references list that isnt the whole list
// the API server drops an entry once it owns no field, but keeps one left owning a bare map, like a kubectl label entry after another manager took the label with --force-conflicts (seen on kind 1.37)
// an entry that sets a key always names it, so a bare map owns nothing whatever the object holds there
// a bare list is different, an API server with a deduced schema, like an aggregated API without OpenAPI, takes every list as atomic and records owning one as f:finalizers: {}
// a deduced schema leaves every entry's list bare and a typed one names items, so a bare list owns nothing when o holds none, or when another entry names an item in it, its a leftover "." then
// an entry that records no fields, or that can't be read, isn't known to own nothing, a snapshot may not keep them
func OwnsNothing(e metav1.ManagedFieldsEntry, o Lists) bool {
	// invoking FieldSet to read the fields it owns, its defined above
	s, err := FieldSet(e)
	// checking if it records no fields or can't be read, if so what it owns isn't known
	if err != nil || s == nil {
		return false
	}
	return SetOwnsNothing(s, o)
}

// SetOwnsNothing tells if the field set s of object o owns nothing, the same way OwnsNothing does for an entry
func SetOwnsNothing(s *fieldpath.Set, o Lists) bool {
	// invoking namedLists for the metadata lists an entry of o names an item in, its defined below
	named := namedLists(o)
	// the metadata lists a bare entry owns nothing in, those o holds none of or whose items are named
	empty := map[string]bool{
		"finalizers":      len(o.GetFinalizers()) == 0 || named["finalizers"],
		"ownerReferences": len(o.GetOwnerReferences()) == 0 || named["ownerReferences"],
	}
	nothing := true
	// going over the fields it owns, its leaves, for one that isnt a bare metadata map or a bare list it owns nothing in
	s.Leaves().Iterate(func(p fieldpath.Path) {
		// checking if its anything but one of those with no key under it, if so its taken as a value
		if len(p) != 2 || p[0].FieldName == nil || *p[0].FieldName != "metadata" || p[1].FieldName == nil || !metadataMaps[*p[1].FieldName] && !empty[*p[1].FieldName] {
			nothing = false
		}
	})
	return nothing
}

// namedLists takes an object and tells which of its metadata lists, finalizers or ownerReferences, an entry of its managedFields names an item in, like v:"acme.io/cleanup" or k:{"uid":...}
// only a typed schema names items, so a bare entry beside a named one is a leftover "."
func namedLists(o Lists) map[string]bool {
	named := map[string]bool{}
	// going through each managedFields entry
	for _, e := range o.GetManagedFields() {
		// checking if the entry records no fields, if so it names nothing
		if e.FieldsV1 == nil {
			continue
		}
		var fields struct {
			Metadata map[string]map[string]json.RawMessage `json:"f:metadata"`
		}
		// checking if its fields cant be read this way, if so it names nothing
		if json.Unmarshal(e.FieldsV1.GetRawBytes(), &fields) != nil {
			continue
		}
		// going through both lists for an item under it, anything but "."
		for _, list := range []string{"finalizers", "ownerReferences"} {
			for k := range fields.Metadata["f:"+list] {
				if k != "." {
					named[list] = true
				}
			}
		}
	}
	return named
}

// Stopped takes a request's context and error and gives back the cancel or the deadline in place of the error once the context ended
// a server's answer that arrived meanwhile then stops the run, rather than being recorded as one request's failure by IsObjectError
// invoking deadline.Err, which also sees a deadline passed before its timer fired, its defined in internal/deadline/deadline.go
func Stopped(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if cause := deadline.Err(ctx); cause != nil {
		return cause
	}
	return err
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

// remoteForm tells if a value starts with a form kustomizeRemote matches, as written or lowercased
// kustomize lowercases a value with strings.ToLower before its github.com check, which turns a dotted İ into an ASCII i that (?i) never folds to, so gİthub.com/acme/shop is cloned from github.com
// matching the lowercased value too catches every such letter, since its the very string kustomize checks
func remoteForm(s string) bool {
	return kustomizeRemote.MatchString(s) || kustomizeRemote.MatchString(strings.ToLower(s))
}

// urlScheme matches a url scheme anywhere in a value, or an http or https scheme with no slashes at its start, which kustomize's loader still downloads since url.Parse reads the scheme
var urlScheme = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://|^\s*https?:`)

// KustomizeRemote takes a value from a kustomization and tells if kustomize would fetch it remotely instead of reading a local file
// a value on several lines is an inline document, matched only from its start, since a url inside it is content, not a path
// a value on one line is also matched after its first =, since kustomize splits a generator's key=path files entry there and downloads the path, and for a url scheme anywhere in it
func KustomizeRemote(ref string) bool {
	// checking the value from its start, an inline document too, by remoteForm, its defined above
	if remoteForm(ref) {
		return true
	}
	// checking if its on several lines, if so its an inline document and a url further in is content
	if strings.Contains(ref, "\n") {
		return false
	}
	_, path, kv := strings.Cut(ref, "=")
	// checking the part after its first = when it has one, and for a url scheme anywhere
	return kv && remoteForm(path) || urlScheme.MatchString(ref)
}

// KustomizeRemoteFile takes an entry of a generator's files list and tells if kustomize would fetch it remotely
// kustomize splits a files entry at its first = whatever the newlines, key before and path after, so the part after it is matched even on several lines
// a literals entry splits the same way but is never loaded, so only a files entry goes through this
func KustomizeRemoteFile(ref string) bool {
	// invoking KustomizeRemote to check the whole entry first, its defined above
	if KustomizeRemote(ref) {
		return true
	}
	_, path, kv := strings.Cut(ref, "=")
	// checking the part after its first =, the path kustomize loads, for anything it would fetch or an http or https scheme url.Parse reads
	return kv && remoteStart(path)
}

// httpStart matches an http or https scheme at the start of a value, with or without slashes, which url.Parse reads as a scheme and kustomize's loader downloads
var httpStart = regexp.MustCompile(`(?i)^\s*https?:`)

// remoteStart tells if a value starts with anything kustomize would fetch, a git or url form or an http scheme
func remoteStart(s string) bool { return remoteForm(s) || httpStart.MatchString(s) }

// tokenEnd matches what ends a url written in a value, whitespace or the quotes, brackets and commas around it in an inline document
var tokenEnd = regexp.MustCompile(`[\s\]}"',]`)

// KustomizeRemoteToken takes a value KustomizeRemote or KustomizeRemoteFile matched and gives back only the part kustomize would fetch, so a message never shows the rest of the value
// its the remote form at the start, else the part after the first =, else the first url scheme further in, cut where whitespace, a quote, a bracket or a comma ends it
func KustomizeRemoteToken(ref string) string {
	start := -1
	// checking where the remote part starts, at the start of the value, after its first =, or at the first url scheme in it
	if remoteForm(ref) {
		start = 0
	} else if i := strings.Index(ref, "="); i >= 0 && remoteStart(ref[i+1:]) {
		start = i + 1
	} else if loc := urlScheme.FindStringIndex(ref); loc != nil {
		start = loc[0]
	}
	// checking if nothing in it looks remote, if so theres no part to show
	if start < 0 {
		return ""
	}
	token := strings.TrimSpace(ref[start:])
	// cutting the token where the url ends
	if loc := tokenEnd.FindStringIndex(token); loc != nil {
		token = token[:loc[0]]
	}
	return token
}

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
			// checking if its a generator's files list, if so each entry is matched after its first = too, kustomize matches the field name ignoring case
			if strings.EqualFold(key, "files") {
				if ref, ok := remoteFiles(child); ok {
					return ref, true
				}
			}
			// checking if anything under the field is remote, if so thats the answer
			if ref, ok := KustomizeRemoteValue(child); ok {
				return ref, true
			}
		}
	case map[any]any:
		// a mapping with a key that isnt a string, as a yaml decoder gives it, is searched with its keys as strings
		m := make(map[string]any, len(v))
		for key, child := range v {
			m[fmt.Sprint(key)] = child
		}
		return KustomizeRemoteValue(m)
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

// remoteFiles takes the value of a files field and gives back the first entry kustomize would fetch, by KustomizeRemoteFile, its defined above
func remoteFiles(v any) (string, bool) {
	entries, _ := v.([]any)
	// checking each entry that is a string, anything else is searched by KustomizeRemoteValue
	for _, e := range entries {
		if s, ok := e.(string); ok && KustomizeRemoteFile(s) {
			return s, true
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
