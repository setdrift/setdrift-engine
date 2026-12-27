// drops secret values found outside Secrets, like literal env values, keys in ConfigMaps and credentials in custom resources
// each is replaced with Placeholder and recorded as a SECRET_VALUE redaction, so the resource is written for reference only (kustomize.ReferenceOnly) like a Secret, applying it would overwrite the real value
// a value counts when its unmistakably a credential (valuePatterns) anywhere, or when its non-empty under a secret-like name (secretName), a map key, the name of a name/value pair such as an env var, or a flag before it in a list
// a string with no name to go on also counts when it assigns a secret-like name, holds a credential once decoded, or looks like a random token (judge in assign.go)
// a value found by its name is replaced whole, one found by its content only where the secret is, line by line when it has more than one (scrub in scrub.go)

package redact

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// skipGroups are the API groups whose objects are left alone, their content is meant to be committed (sealed ciphertext) or names secrets rather than holding them
// External Secrets isnt one, an ExternalSecret's target template and a SecretStore's provider can hold literal values, its references are in referenceKeys instead
var skipGroups = map[string]bool{
	"bitnami.com":                true, // SealedSecrets, ciphertext thats safe in Git
	"secrets-store.csi.x-k8s.io": true, // SecretProviderClass, references only
	"apiextensions.k8s.io":       true, // CRD schemas describe fields, they hold no values
}

// referenceKeys are, for each API group, the keys whose values name a secret rather than hold one
// External Secrets' secretKey is the key in the Secret it writes, remoteKey and property the place in the remote store it reads
var referenceKeys = map[string]map[string]bool{
	"external-secrets.io": {"secretKey": true, "remoteKey": true, "property": true},
}

// argoTrackingID is the annotation Argo CD's annotation tracking writes, <app>:<group>/<kind>:<namespace>/<name>, and trackingIDShape that form with Kubernetes names
// it names an object, so its never a secret, but a kind like ExternalSecret followed by a colon reads as an assigned secret, and without it provenance cant tell Argo CD manages the object
const argoTrackingID = "argocd.argoproj.io/tracking-id"

// its groups are the app, the group, the kind, the namespace and the name
var trackingIDShape = regexp.MustCompile(`^([a-z0-9](?:[a-z0-9._-]*[a-z0-9])?):([a-z0-9.-]*)/([A-Za-z][A-Za-z0-9]*):([a-z0-9-]*)/([a-z0-9](?:[a-z0-9.:-]*[a-z0-9])?)$`)

// trackingID takes an annotation's value and tells if its Argo CD's tracking id in its usual form with no part holding a credential, by nameWhy
// such an id is kept as it is, one with a part that holds one, like a token as its app, is judged as any annotation is
func trackingID(s string) bool {
	m := trackingIDShape.FindStringSubmatch(s)
	// checking if its in the usual form
	if m == nil {
		return false
	}
	// going through the parts, invoking nameWhy on each, its defined below
	for _, part := range m[1:] {
		if nameWhy(part) != "" {
			return false
		}
	}
	return true
}

// HasCredential tells if s holds a value thats unmistakably a credential, by valuePatterns, for text from outside like an error message
func HasCredential(s string) bool { return matchValue(s) != "" }

// CredentialKind gives back what kind of credential s unmistakably holds, like "an AWS access key", or empty when none
// it names the first pattern that matched and never any part of s, so the result is safe to store and show
// the names are for people and may change between versions, so match on them only to show them
func CredentialKind(s string) string { return matchValue(s) }

// embeddedFinding is one redacted value, its path and why it was taken for a secret, for the finding redactEmbedded adds
type embeddedFinding struct{ path, why string }

// redactEmbedded takes an object thats not a Secret and drops the secret values found in its fields, replacing each with Placeholder
// it then adds a SECRET_IN_MANIFEST warning naming where, and how to move the value into a Secret
func redactEmbedded(o *resource.Object) {
	// invoking embeddedSecrets to replace the secret values and record each, its defined below
	found := embeddedSecrets(o)
	// checking if no value was dropped, if so the object gets no finding
	if len(found) == 0 {
		return
	}
	paths := make([]string, 0, len(found))
	// one Labeler for the object, so two secret-looking keys in the finding dont look the same, its defined in label.go
	var labels Labeler
	// listing the first three paths with why, and how many more there are after that
	for i, f := range found {
		// checking if three are listed already, if so the rest is a count
		if i == 3 {
			paths = append(paths, fmt.Sprintf("and %d more", len(found)-3))
			break
		}
		// invoking Path so a key that looks like a secret isnt shown
		paths = append(paths, fmt.Sprintf("%s (%s)", labels.Path(f.path), f.why))
	}
	gvk := o.GroupVersionKind()
	// checking if every value can move into a Secret, invoking Movable, its defined in moved.go, if so the export still applies the workload
	if !slices.ContainsFunc(found, func(f embeddedFinding) bool { _, ok := Movable(gvk.Group, gvk.Kind, f.path); return !ok }) {
		// invoking AddFinding to warn where the values were and which Secret to create, MovedSecretName is defined in moved.go
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "SECRET_IN_MANIFEST",
			"holds what looks like a secret value in %s; it was redacted, and the export reads it from the Secret %s instead, "+
				"written with placeholders under redacted/. Create that Secret with the real values before applying, or the Pods won't start",
			strings.Join(paths, ", "), MovedSecretName(gvk.Kind, o.GetName()))
		return
	}
	// invoking AddFinding to warn where the secret values were and how to fix it, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "SECRET_IN_MANIFEST",
		"holds what looks like a secret value in %s; it was redacted, so this resource is kept out of the applied manifests. "+
			"Move the value into a Secret and reference it (env valueFrom.secretKeyRef, or a Secret volume)",
		strings.Join(paths, ", "))
}

// embeddedSecrets takes an object thats not a Secret, replaces the secret values in its fields and records each as a SECRET_VALUE redaction
// it gives back each value it replaced, its path and why, and nothing for an object thats dropped anyway or in a group in skipGroups
func embeddedSecrets(o *resource.Object) []embeddedFinding {
	group := o.GroupVersionKind().Group
	// checking if the object will be dropped anyway, or is in a group meant to hold references or ciphertext, if so its left alone
	if o.Partial || skipGroups[group] {
		return nil
	}
	refs := referenceKeys[group]
	var found []embeddedFinding
	// redact records one dropped value, for the finding and as a SECRET_VALUE redaction that keeps the resource out of the applied set
	redact := func(path, why string) {
		found = append(found, embeddedFinding{path, why})
		o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
			Path:   path,
			Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE,
		})
	}
	_, kindOK := o.Object["kind"].(string)
	_, versionOK := o.Object["apiVersion"].(string)
	// checking if kind or apiVersion is missing or isnt a string, if so its not a Kubernetes object and every field is walked like any other document
	if !kindOK || !versionOK {
		// invoking holdIdentity to keep the fields that name it and Argo CD's tracking id out of the walk, theyre put back when this returns, its defined below
		defer holdIdentity(o.Object)()
		for _, key := range slices.Sorted(maps.Keys(o.Object)) {
			// invoking walkField to judge the field by its name and content, its defined below
			o.Object[key] = walkField(o.Object[key], key, refs, redact)
		}
		return found
	}
	// invoking holdName to keep a ConstraintTemplate's kind out of the walk, its put back when this returns, its defined in known.go
	defer holdName(o)()
	// invoking holdGKEImage to keep GKE's pinned token-broker-adc-init image out of the walk, its put back when this returns, its defined in settings.go
	defer holdGKEImage(o)()
	// going through the top-level fields in a fixed order
	for _, key := range slices.Sorted(maps.Keys(o.Object)) {
		v := o.Object[key]
		// checking which top-level field this is, apiVersion and kind name the object and are never replaced, metadata and status hold names and state, so a name never makes a value a secret there
		switch key {
		case "apiVersion", "kind":
			// identityHits judges them, its defined below
			continue
		case "status":
			// invoking blankProtected to replace the values of protected settings a controller copied into status, then matchAll for any other credential, theyre defined below
			o.Object[key] = matchAll(blankProtected(v, key, redact), key, contentWhy, redact)
			continue
		case "metadata":
			// invoking matchMetadata to search every value in it, annotations read from the map itself so one thats not a string doesnt hide the rest, its defined below
			matchMetadata(v, redact)
			continue
		}
		// checking if its a ConfigMap's binaryData, if so each value is decoded and judged as text
		if key == "binaryData" {
			// invoking walkBinary to judge each decoded value, its defined below
			walkBinary(v, redact)
			continue
		}
		// invoking walkField to judge the field by its name and content, its defined below
		o.Object[key] = walkField(v, key, refs, redact)
	}
	return found
}

// walkField takes a top-level field of an object and its key and gives it back with secret values replaced, calling redact for each one it drops
// a string is judged by its key as a map's value is, since a field like a ConfigMap's password isnt one the kind has, anything else is walked
func walkField(v any, key string, refs map[string]bool, redact func(path, why string)) any {
	// invoking protected and checking if the field holds protected settings, if so every value under it is replaced, its defined below
	if protected(key) {
		return blankAll(v, key, redact)
	}
	s, ok := v.(string)
	// checking if its a map or a list, if so walk searches it, its defined below
	if !ok {
		return walk(v, key, refs, redact)
	}
	// checking if the key names a secret in this API group, if so its value is judged by its content alone, invoking judge, its defined in assign.go
	if refs[key] {
		if why := judge(s); why != "" {
			redact(key, why)
			return scrub(s)
		}
		return s
	}
	// invoking namedWhy to check the value by pattern, by its key and with no name to go on, its defined below
	if why, whole := namedWhy(key, "key", s); why != "" {
		redact(key, why)
		return replaced(s, whole)
	}
	return s
}

// matchMetadata takes an object's metadata and replaces every value in it that holds a credential by its content, by matchAll below
// names and labels are not secret and annotations rarely are, so a name never makes a value one there
// the name, namespace and generateName name the object and are never replaced, identityHits judges them
// the annotations are read from the map itself, GetAnnotations gives none when one of them isnt a string
func matchMetadata(v any, redact func(path, why string)) {
	m, ok := v.(map[string]any)
	// checking if metadata is a map, anything else is searched as it is
	if !ok {
		matchAll(v, "metadata", contentWhy, redact)
		return
	}
	// going through the fields in a fixed order
	for _, k := range slices.Sorted(maps.Keys(m)) {
		// checking if its a field that names the object, if so its left to identityHits
		if identityMeta[k] {
			continue
		}
		ann, ok := m[k].(map[string]any)
		// checking if its anything but the annotations, if so matchAll searches all of it
		if k != "annotations" || !ok {
			m[k] = matchAll(m[k], "metadata."+k, metadataWhy, redact)
			continue
		}
		// going through the annotations in sorted order
		for _, a := range slices.Sorted(maps.Keys(ann)) {
			// checking if its Argo CD's tracking id in its usual form with no credential in it, if so its a name, not a secret, invoking trackingID, its defined above
			if s, ok := ann[a].(string); ok && a == argoTrackingID && trackingID(s) {
				continue
			}
			ann[a] = matchAll(ann[a], "metadata.annotations."+a, metadataWhy, redact)
		}
	}
}

// matchAll takes a value, its path and how to judge a string by its path, and replaces every string in it that holds a credential, calling redact for each
// its for fields where a name never makes a value a secret, like metadata and status
func matchAll(v any, path string, why func(path, s string) string, redact func(path, why string)) any {
	// checking what kind of value it is, maps and lists are gone through, strings judged
	switch n := v.(type) {
	case map[string]any:
		// going through the keys in sorted order, so the redactions come out the same every run
		for _, k := range slices.Sorted(maps.Keys(n)) {
			n[k] = matchAll(n[k], path+"."+k, why, redact)
		}
	case []any:
		// going through each item by its index
		for i, item := range n {
			n[i] = matchAll(item, fmt.Sprintf("%s[%d]", path, i), why, redact)
		}
	case string:
		// invoking why and checking if it holds a credential, if so scrub replaces only where it is, its defined in scrub.go
		if w := why(path, n); w != "" {
			redact(path, w)
			return scrub(n)
		}
	}
	return v
}

// contentWhy takes a string with no name to go on and tells why its a secret by its content, or empty when it isnt one
// its the checks the spec path makes, the patterns, a secret-like setting in it and a credential once decoded, but not the random-looking check, state like a digest or an ID often looks random
// the path isnt used, its there so contentWhy can be given to matchAll
func contentWhy(_, s string) string {
	// invoking matchValue to check the credential patterns, its defined in patterns.go
	if why := matchValue(s); why != "" {
		return why
	}
	// checking if its a pointer to a cloud secret manager, if so its not a secret, pointer is defined in names.go
	if pointer.MatchString(s) {
		return ""
	}
	// invoking judgeDecoded for the assignment and decode checks, its defined in assign.go
	return judgeDecoded(s)
}

// NameCredential takes a string that names something, like an object or a part of a file's path, and tells what kind of credential it holds, judged as a name is (nameWhy), or empty when it holds none
func NameCredential(s string) string { return nameWhy(s) }

// nameWhy takes a string that names an object, its namespace or its owner and tells why its a secret, or empty when it isnt one
// its the patterns but the bootstrap token's, whose shape an Event's name has, and a credential once decoded, a name never assigns a setting
func nameWhy(s string) string {
	// invoking matchName to check the patterns, its defined in patterns.go
	if why := matchName(s); why != "" {
		return why
	}
	// checking if its a pointer to a cloud secret manager, if so its not a secret, pointer is defined in names.go
	if pointer.MatchString(s) {
		return ""
	}
	// invoking judgeDecodedRest for the decode checks, its defined in assign.go
	return judgeDecodedRest(nil, s)
}

// ownerName matches the path of an owner's name in metadata
var ownerName = regexp.MustCompile(`^metadata\.ownerReferences\[\d+\]\.name$`)

// metadataWhy is contentWhy for a value in metadata, a uid, a resourceVersion or an owner's name is judged as a name, by nameWhy
func metadataWhy(path, s string) string {
	// checking if its a field that names something
	if path == "metadata.uid" || path == "metadata.resourceVersion" || ownerName.MatchString(path) {
		return nameWhy(s)
	}
	return contentWhy(path, s)
}

// identityMeta are the fields of metadata that name an object, with apiVersion and kind theyre its identity
var identityMeta = map[string]bool{"name": true, "namespace": true, "generateName": true}

// identityFields are the fields that name an object, as paths
// theyre never replaced, two objects whose names were replaced would have the same one and the snapshot would keep only the first, Process in redact.go keeps such an object out instead
var identityFields = [][]string{{"apiVersion"}, {"kind"}, {"metadata", "name"}, {"metadata", "namespace"}, {"metadata", "generateName"}}

// identityHits takes an object as decoded JSON and gives back each field that names it and holds a credential, by nameWhy, its path and why, never the value
func identityHits(obj map[string]any) []embeddedFinding {
	var out []embeddedFinding
	// going through the fields in order
	for _, f := range identityFields {
		s, ok, _ := unstructured.NestedString(obj, f...)
		// checking if its a string that holds a credential
		if !ok {
			continue
		}
		if why := nameWhy(s); why != "" {
			out = append(out, embeddedFinding{strings.Join(f, "."), why})
		}
	}
	return out
}

// holdIdentity takes a document thats not a Kubernetes object and takes out of it the fields that name it and Argo CD's tracking id in its usual form with no credential in it, so walking it leaves them as they are
// identityHits judges the names, and a tracking id names an object, as matchMetadata keeps it
// it gives back the func that puts them back
func holdIdentity(obj map[string]any) func() {
	var restore []func()
	// hold takes a map and a key and takes out its value when its a string, keeping how to put it back
	hold := func(m map[string]any, k string, keep func(string) bool) {
		if s, ok := m[k].(string); ok && keep(s) {
			delete(m, k)
			restore = append(restore, func() { m[k] = s })
		}
	}
	always := func(string) bool { return true }
	hold(obj, "apiVersion", always)
	hold(obj, "kind", always)
	// checking if metadata is a map, if so its names and the tracking id are held too
	if meta, ok := obj["metadata"].(map[string]any); ok {
		for k := range identityMeta {
			hold(meta, k, always)
		}
		if ann, ok := meta["annotations"].(map[string]any); ok {
			hold(ann, argoTrackingID, trackingID)
		}
	}
	return func() {
		// putting back each one held
		for _, r := range restore {
			r()
		}
	}
}

// Hit is a value Scan found that the redactor would replace, where it is and why, never the value
type Hit struct {
	// Path is the field, like data.app.env or spec.template.spec.containers[api].env[DB_PASS].value
	Path string
	// Why says what kind of secret it looks like, or the name that made it one
	Why string
}

// Scan takes an object as decoded JSON, a manifest from an export or a snapshot, and gives back the values in it the redactor would replace today
// a value already replaced isnt found again, so an export this version wrote gives none, and one an older version wrote gives what that version missed
// Secrets give only the fields that name them, their values were always replaced, and obj itself isnt changed
// a field that names the object, like metadata.name, is never replaced, the object is kept out of the snapshot instead (Process in redact.go), so its found in an export or snapshot an older version wrote
func Scan(obj map[string]any) []Hit {
	m, _ := deepCopy(obj).(map[string]any)
	u := &unstructured.Unstructured{Object: m}
	// checking if its a Secret, its values were replaced whatever the version, only the fields that name it can hold one, invoking identityHits, its defined above
	if u.GroupVersionKind().Group == "" && u.GetKind() == "Secret" {
		var hits []Hit
		for _, f := range identityHits(m) {
			hits = append(hits, Hit{Path: f.path, Why: f.why})
		}
		return hits
	}
	o := resource.New(u)
	var hits []Hit
	// one Labeler for the object, so two secret-looking keys dont look the same, its defined in label.go
	var labels Labeler
	// invoking identityHits for the fields that name it, then embeddedSecrets on the copy for the rest, theyre defined above
	for _, f := range append(identityHits(m), embeddedSecrets(o)...) {
		// invoking Path so a key that looks like a secret isnt shown
		hits = append(hits, Hit{Path: labels.Path(f.path), Why: f.why})
	}
	return hits
}

// Values takes v, a document parsed from JSON or YAML thats not a Kubernetes object, such as an EKS add-on's configuration, and drops its secret values
// it uses the same detection as manifests, replacing each with Placeholder, and gives back v and the paths it replaced, e.g. agent.apiKey
// the paths are for showing, a key that looks like a secret is given as its stand-in (Labeler in label.go)
func Values(v any) (any, []string) {
	var paths []string
	var labels Labeler
	// invoking walk with a redact that only records the path, without the leading dot, its defined below
	v = walk(v, "", nil, func(path, _ string) {
		paths = append(paths, labels.Path(strings.TrimPrefix(path, ".")))
	})
	return v, paths
}

// FieldValue takes the path of a live object's field, as diff writes paths like spec.template.spec.containers[web].env[DB_TOKEN].value, and its value v
// it gives back v with secret values replaced by Placeholder, so values read from a cluster, which the redactor never saw, can be shown outside it
// it uses the same detection as manifests, a value thats unmistakably a credential, or a plausible value under a secret-like name, the field's own or the name of the list item its in as for an env var
// v itself is not changed
func FieldValue(path string, v any) any {
	// invoking fieldNames to get the field's own name and its list item's name, its defined below
	key, label := fieldNames(path)
	// invoking underProtected and checking if the field is in protected settings, if so every value in it is hidden, its defined below
	if underProtected(path) {
		return blankAll(deepCopy(v), path, func(string, string) {})
	}
	// checking if the value is a string, if so its checked here against both names
	if s, ok := v.(string); ok {
		// invoking gkeImageField to keep GKE's pinned token-broker-adc-init image, as the walk does for its ConfigMap, its defined in settings.go
		if gkeImageField(path, s) {
			return s
		}
		// invoking namedSecret and checking if either name says secret, if so only the placeholder is given back, its defined in names.go
		if namedSecret(key, s) || namedSecret(label, s) {
			return Placeholder
		}
		// checking if its a container's image, if so its judged as a reference, as walkMap does, imageField and judgeImage are defined in image.go
		if i := strings.LastIndex(path, "."); i >= 0 && imageField(path[:i], key) {
			// invoking scrub to replace it, its defined in scrub.go
			if judgeImage(s) != "" {
				return scrub(s)
			}
			return s
		}
		// invoking judge and checking if the value holds a secret, if so its replaced where it is, as walk does, judge is defined in assign.go and scrub in scrub.go
		if judge(s) != "" {
			return scrub(s)
		}
		return s
	}
	// invoking deepCopy and Values to search a map or list without changing the caller's value, theyre defined below and above
	out, _ := Values(deepCopy(v))
	return out
}

// MayHoldSecret takes the path of a field, as diff writes paths, and its value and tells if the value could be a credential, so a person can be offered to report it as one
// a string under a secret-like name counts whatever it looks like, the field's own name or its list item's as for an env var, and so does one FieldValue would hide or one that holds a credential by its content
// an empty or redacted string, or a value thats not a string, never counts
func MayHoldSecret(path string, v any) bool {
	s, ok := v.(string)
	// checking if theres a string to report, an empty or redacted one has nothing in it
	if !ok || s == "" || strings.Contains(s, Placeholder) {
		return false
	}
	// invoking fieldNames to get the field's own name and its list item's name, its defined below
	key, label := fieldNames(path)
	// invoking secretName and checking if either name says secret, its defined in names.go
	if secretName(key) || secretName(label) {
		return true
	}
	// invoking judge and checking if the value holds a secret by its content, its defined in assign.go
	if judge(s) != "" {
		return true
	}
	// invoking FieldValue and checking if it would hide the value, as for an image with a credential in it or a protected setting
	return FieldValue(path, s) != any(s)
}

// fieldNames takes a path and gives back its last key and the label of the last list item in it, value and DB_TOKEN for ...env[DB_TOKEN].value
func fieldNames(path string) (key, label string) {
	key = path
	// checking if the path has a dot or a closing bracket, if so the key is what comes after the last one
	if i := strings.LastIndexAny(path, ".]"); i >= 0 {
		key = path[i+1:]
	}
	// checking if the path has a list item, if so the label is what is inside its brackets, without quotes
	if i := strings.LastIndex(path, "["); i >= 0 {
		// checking if that bracket is closed
		if j := strings.Index(path[i:], "]"); j > 0 {
			label = strings.Trim(path[i+1:i+j], `"`)
		}
	}
	return key, label
}

// deepCopy takes decoded JSON and gives back a copy, so walk's replacements dont change the caller's value
func deepCopy(v any) any {
	// checking if its a map or a list, those are copied one element at a time, anything else is a value and given back as is
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		// copying each entry, nested ones included
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		// copying each item, nested ones included
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}

// walk takes a decoded value and its path and gives it back with secret values replaced, calling redact for each one it drops
// refs are the keys whose values name a secret in this object's API group, from referenceKeys, nil for none
func walk(v any, path string, refs map[string]bool, redact func(path, why string)) any {
	// checking what kind of value it is, maps go to walkMap, lists are walked item by item, strings are matched
	switch n := v.(type) {
	case map[string]any:
		// invoking walkMap for a map, its defined below
		return walkMap(n, path, refs, redact)
	case []any:
		// going through each list item, labelled by its name when it has one, by its index otherwise
		for i, item := range n {
			label := fmt.Sprint(i)
			// checking if the item before is a flag with a secret-like name, like --db-pass in container args, if so this item is its value
			// invoking secretFlag and plausibleAssigned to check, theyre defined in assign.go and patterns.go
			if s, ok := item.(string); ok && i > 0 {
				if prev, ok := n[i-1].(string); ok && prev != Placeholder && secretFlag(prev) && !strings.HasPrefix(s, "-") && plausibleAssigned(s) {
					n[i] = Placeholder
					redact(fmt.Sprintf("%s[%s]", path, label), "a value after the flag "+Label(prev))
					continue
				}
			}
			// checking if the item is a map
			if m, ok := item.(map[string]any); ok {
				// checking if it has a name, if so thats its label in the path
				// invoking secretLabel to keep the index for a name that looks like a secret itself, walkMap replaces that name in the item too, its defined in label.go
				// invoking variableItem to keep an admission policy variable's name, a CEL identifier, its defined in known.go
				if name, ok := m["name"].(string); ok && (!secretLabel(name) || variableItem(path, name)) {
					label = name
				}
			}
			n[i] = walk(item, fmt.Sprintf("%s[%s]", path, label), refs, redact)
		}
		return n
	case string:
		// invoking judge and checking if the string is a secret with no name to go on, if so its dropped, its defined in assign.go
		if why := judge(n); why != "" {
			redact(path, why)
			// invoking scrub to replace only where the secret is, its defined in scrub.go
			return scrub(n)
		}
	}
	return v
}

// walkMap takes a map and its path and gives it back with secret values replaced, its walk for a map
// a map holding a name and a value, like an env var, is a pair, the name says whether the value is a secret
func walkMap(n map[string]any, path string, refs map[string]bool, redact func(path, why string)) map[string]any {
	pair := false
	// checking if the map has a string name
	if name, ok := n["name"].(string); ok {
		// invoking protected and checking if the name says protected settings, if so its value is replaced whole, whatever it holds
		if _, has := n["value"]; has && protected(name) {
			n["value"] = blankAll(n["value"], path+".value", redact)
			pair = true
		}
		// checking if it also has a string value, if so its a pair and the value is judged by the name
		if val, ok := n["value"].(string); ok && !pair {
			pair = true
			p := path + ".value"
			by := name
			// checking if its a probe's Cookie header, if so its judged by its value alone, a probe sends a fixed cookie, not a session
			if strings.EqualFold(name, "cookie") && strings.HasSuffix(path, "httpHeaders["+name+"]") {
				by = ""
			}
			// invoking namedWhy to check the value by pattern, by the name and with no name to go on, its defined below
			if why, whole := namedWhy(by, "name", val); why != "" {
				// invoking replaced to replace the value whole or where the secret is, its defined below
				n["value"] = replaced(val, whole)
				redact(p, why)
			}
		}
	}
	// going through the keys in sorted order
	for _, k := range slices.Sorted(maps.Keys(n)) {
		p := path + "." + k
		// invoking protected and checking if this key holds protected settings, if so every value under it is replaced whatever its name, its defined below
		if protected(k) {
			n[k] = blankAll(n[k], p, redact)
			continue
		}
		// checking if its the value of a pair the name said is protected, if so its done already
		if k == "value" && pair {
			continue
		}
		s, ok := n[k].(string)
		// checking what to do with this entry, anything but a string is walked, a pair's value is already done, any other string is judged by its key
		switch {
		case !ok:
			n[k] = walk(n[k], p, refs, redact)
		case k == "value" && pair:
			// handled with its name above
		case imageField(path, k):
			// a container's image, judged as a reference, invoking judgeImage, its defined in image.go
			if why := judgeImage(s); why != "" {
				n[k] = scrub(s)
				redact(p, why)
			}
		case variableName(path, k, s):
			// an admission policy variable's name, a CEL identifier its path shows already, invoking variableName, its defined in known.go
		case refs[k]:
			// a key that names a secret in this API group, its value is judged by its content alone
			if why := judge(s); why != "" {
				n[k] = scrub(s)
				redact(p, why)
			}
		default:
			// invoking namedWhy to check the value by pattern, by its key and with no name to go on, its defined below
			if why, whole := namedWhy(k, "key", s); why != "" {
				n[k] = replaced(s, whole)
				redact(p, why)
			}
		}
	}
	return n
}

// namedWhy takes a name, what kind of name it is, key or name, and the string under it, and tells why the string is a secret, or empty when it isnt one
// a credential pattern wins, then the name, then the checks that need no name
// whole says the name made it a secret, so the value goes whole, otherwise only where the secret is
func namedWhy(name, kind, s string) (why string, whole bool) {
	// invoking namedSecret to check if the name is secret-like and the value could be the secret, its defined in names.go
	named := namedSecret(name, s)
	// invoking matchValue to check the credential patterns first, so the finding names the kind of credential, its defined in patterns.go
	if why := matchValue(s); why != "" {
		return why, named
	}
	// checking if the name made it a secret
	if named {
		// invoking Label so a name that also looks like a secret itself isnt shown, its defined in label.go
		return "secret-like " + kind + " " + Label(name), true
	}
	// checking if its a pointer to a cloud secret manager, if so its not a secret, pointer is defined in names.go
	if pointer.MatchString(s) {
		return "", false
	}
	// checking if the name says its a hash, like configHash, and the value has a digest's shape, if so its the hash, the decode checks still run
	// invoking digestName and digestShape, theyre defined below
	if digestName(name) && digestShape(s) {
		return judgeDecoded(s), false
	}
	// invoking judgeRest for the checks that need no name, the patterns already ran, its defined in assign.go
	return judgeRest(s), false
}

// digestWords are the last words of a name that says its value is a hash of something, like configHash, podTemplateHash or config-checksum
// keyedWords mean the value is a key, a session or what makes one, so an HMAC key, a signing key, a salt, a seed or a session under such a name is still judged
var (
	digestWords = map[string]bool{"hash": true, "checksum": true, "digest": true, "fingerprint": true, "etag": true}
	keyedWords  = map[string]bool{"hmac": true, "key": true, "signing": true, "salt": true, "seed": true, "session": true, "cookie": true, "csrf": true, "nonce": true, "otp": true, "totp": true}
)

// digestName tells if a key or name says its value is a hash, its last word is one of digestWords, or ends in hash run together like confighash
// a secret-like name, like passwordHash, is judged by its name before this, a name with a word of keyedWords never counts
func digestName(name string) bool {
	// invoking segments to split the name into lower-case words, its defined in names.go
	segs := segments(name)
	// checking if theres a last word
	if len(segs) == 0 {
		return false
	}
	// checking each word for one that says its a key
	for _, s := range segs {
		if keyedWords[s] || strings.HasSuffix(s, "key") {
			return false
		}
	}
	last := segs[len(segs)-1]
	return digestWords[last] || strings.HasSuffix(last, "hash") || strings.HasSuffix(last, "checksum")
}

// digestLengths are the sizes in bytes of the usual digests, MD5, SHA-1, SHA-256 and SHA-512
var digestLengths = map[int]bool{16: true, 20: true, 32: true, 64: true}

// digestShape tells if s has the shape of a digest, hex of one of digestLengths, base64 of one, or prefixed sha256: or sha512-
// a random value of another length, like a 40-character AWS secret key, isnt one
func digestShape(s string) bool {
	// checking if its prefixed with the algorithm
	if strings.HasPrefix(s, "sha256:") || strings.HasPrefix(s, "sha512-") {
		return true
	}
	// checking if its hex of a digest
	if b, err := hex.DecodeString(s); err == nil {
		return digestLengths[len(b)]
	}
	// going through the base64 alphabets, padded and not
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		// checking if it decodes to a digest's length
		if b, err := enc.DecodeString(s); err == nil && digestLengths[len(b)] {
			return true
		}
	}
	return false
}

// replaced takes a value thats a secret and whether its name made it one, and gives back what takes its place
// a value its name made a secret is replaced whole, any other where the secret is, by scrub in scrub.go
func replaced(s string, whole bool) string {
	// checking if the name made it a secret
	if whole {
		return Placeholder
	}
	return scrub(s)
}

// walkBinary takes a ConfigMap's binaryData and replaces each value that, decoded, holds a credential, a private key in a .pem file for one
// the patterns never match base64 itself, so each value is decoded first, binary content that isnt text is left alone
func walkBinary(v any, redact func(path, why string)) {
	m, ok := v.(map[string]any)
	// checking if binaryData is a map, anything else is left as it is
	if !ok {
		return
	}
	// going through the keys in sorted order
	for _, k := range slices.Sorted(maps.Keys(m)) {
		s, ok := m[k].(string)
		// checking if the value is a string, anything else is left as it is
		if !ok {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(s)
		// checking if it decodes, a value that doesnt isnt judged
		if err != nil {
			continue
		}
		text := string(b)
		// invoking matchValue on the decoded value, and on its text when its text, checking for a credential, its defined in patterns.go
		why := matchValue(text)
		// checking if nothing matched and its text, if so the name checks inside it run too
		if why == "" && printable(text) {
			// invoking namedWhy on the key and the decoded text, its defined above
			why, _ = namedWhy(k, "key", text)
		}
		// checking if the decoded value holds a credential, if so its replaced with the placeholder in base64
		if why != "" {
			m[k] = base64.StdEncoding.EncodeToString([]byte(Placeholder))
			redact("binaryData."+k, why+" in binaryData")
		}
	}
}

// protected takes a key and tells if it holds settings a cloud keeps protected, so every value under it is a secret whatever its name
// like AKS ExtensionConfig's protectedParameters, a field named protectedSettings or configurationProtectedSettings
// the AKS extension configs aren't read at all (pkg/collect skips them), this is for a copy of those settings anywhere else
func protected(key string) bool {
	// invoking segments to split the key into lower-case words, its defined in names.go
	segs := segments(key)
	// checking if the key has protected before its last word, so protected alone or protectedMode doesnt count
	if len(segs) < 2 || !slices.Contains(segs[:len(segs)-1], "protected") {
		return false
	}
	// checking if the last word says settings
	switch segs[len(segs)-1] {
	case "parameters", "parameter", "settings", "setting":
		return true
	}
	return false
}

// underProtected takes a field's path, as diff writes them, and tells if one of its keys holds protected settings, by protected above
// a key can hold dots itself, like protected.settings, so every run of dotted parts is tried, and a CRD's schema, whose properties only describe fields, never counts
func underProtected(path string) bool {
	// checking if its a path in a CRD's schema
	if strings.Contains(path, "openAPIV3Schema") {
		return false
	}
	// going through the path's pieces between brackets, and each run of dotted parts in them
	for _, piece := range strings.FieldsFunc(path, func(r rune) bool { return r == '[' || r == ']' }) {
		parts := strings.Split(piece, ".")
		for i := range parts {
			for j := i + 1; j <= len(parts); j++ {
				// checking if these parts joined are a key that holds protected settings
				if protected(strings.Join(parts[i:j], ".")) {
					return true
				}
			}
		}
	}
	return false
}

// blankProtected takes a value and its path, and replaces every string under a key that holds protected settings, leaving the rest as it is
func blankProtected(v any, path string, redact func(path, why string)) any {
	// checking what kind of value it is, only maps and lists can hold a protected key
	switch n := v.(type) {
	case map[string]any:
		// going through the keys in sorted order
		for _, k := range slices.Sorted(maps.Keys(n)) {
			// invoking protected and checking if this key holds protected settings, if so all of it is replaced, else its searched further
			if protected(k) {
				n[k] = blankAll(n[k], path+"."+k, redact)
			} else {
				n[k] = blankProtected(n[k], path+"."+k, redact)
			}
		}
	case []any:
		// going through each item by its index
		for i, item := range n {
			n[i] = blankProtected(item, fmt.Sprintf("%s[%d]", path, i), redact)
		}
	}
	return v
}

// blankAll takes the value under a protected key and its path, and replaces every string in it with Placeholder, calling redact for each
// the keys are kept, so a reader still sees which settings there are, numbers and booleans are kept too
func blankAll(v any, path string, redact func(path, why string)) any {
	// checking what kind of value it is, maps and lists are gone through, strings replaced
	switch n := v.(type) {
	case map[string]any:
		// going through the keys in sorted order, so the redactions come out the same every run
		for _, k := range slices.Sorted(maps.Keys(n)) {
			n[k] = blankAll(n[k], path+"."+k, redact)
		}
	case []any:
		// going through each item by its index
		for i, item := range n {
			n[i] = blankAll(item, fmt.Sprintf("%s[%d]", path, i), redact)
		}
	case string:
		// checking if theres a value to replace, an empty one or the placeholder is left as it is
		if n != "" && n != Placeholder {
			redact(path, "a protected setting")
			return Placeholder
		}
	}
	return v
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
