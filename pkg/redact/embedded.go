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

// skipGroups are the API groups whose objects are left alone but for unmistakable credentials, their content is meant to be committed (sealed ciphertext) or names secrets rather than holding them
// no key's name makes a value in them a secret, a CRD's schema has properties named password that only describe a field, but a real credential in one, like an AWS key in a description, is replaced, as the gatekeeper refuses one anywhere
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

var trackingIDShape = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?:[a-z0-9.-]*/[A-Za-z][A-Za-z0-9]*:[a-z0-9-]*/[a-z0-9]([a-z0-9.:-]*[a-z0-9])?$`)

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
// b is what its annotations may still decode, lb what its names may still have judged
func redactEmbedded(o *resource.Object, b *budget, lb *labelBudget) {
	// invoking embeddedSecrets to replace the secret values and record each, its defined below
	all, forms := embeddedSecrets(o, b, lb)
	// one Labeler for the object, so two secret-looking keys in the findings dont look the same, its defined in label.go
	labels := Labeler{budget: lb}
	// shown lists the first three paths of some found values with why, and how many more there are after that
	shown := func(found []embeddedFinding) []string {
		paths := make([]string, 0, min(len(found), 4))
		for i, f := range found {
			// checking if three are listed already, if so the rest is a count
			if i == 3 {
				paths = append(paths, fmt.Sprintf("and %d more", len(found)-3))
				break
			}
			// invoking Path so a key that looks like a secret isnt shown
			paths = append(paths, fmt.Sprintf("%s (%s)", labels.Path(f.path), f.why))
		}
		return paths
	}
	// splitting the values that couldnt be checked in full from those that looked like a secret, invoking notChecked, its defined in preview.go
	var found, unchecked []embeddedFinding
	for _, f := range all {
		if notChecked(f.why) {
			unchecked = append(unchecked, f)
		} else {
			found = append(found, f)
		}
	}
	// checking if a value couldnt be checked in full, if so its own finding says so, as it wasnt found to be a secret, invoking notCheckedFinding, its defined below
	if len(unchecked) > 0 {
		notCheckedFinding(o, unchecked, "Keep compressed values under 1 MiB once inflated and no more than 4 layers deep, or move the value into a Secret")
	}
	// checking if no value looked like a secret, if so the object gets no other finding
	if len(found) == 0 {
		return
	}
	paths := shown(found)
	gvk := o.GroupVersionKind()
	// checking if a value uses $(VAR) or $$, which Kubernetes expands only in a literal value, so it cant move into a Secret
	expands := slices.ContainsFunc(o.Redactions, func(r *snapshotv1alpha1.Redaction) bool { return r.Expands })
	// checking if a value is somewhere no Secret reference can replace, invoking Movable, its defined in moved.go
	unmovable := slices.ContainsFunc(found, func(f embeddedFinding) bool { _, ok := Movable(gvk.Group, gvk.Kind, f.path); return !ok })
	// checking if every value can move into a Secret, if so the export still applies the workload
	if !expands && !unmovable {
		// invoking AddFinding to warn where the values were and which Secret to create, MovedSecretName is defined in moved.go
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "SECRET_IN_MANIFEST",
			"holds what looks like a secret value in %s; it was redacted, and the export reads it from the Secret %s instead, "+
				"written with placeholders under redacted/. Create that Secret with the real values before applying, or the Pods won't start",
			strings.Join(paths, ", "), MovedSecretName(gvk.Kind, o.GetName()))
		return
	}
	// checking if a value uses $(VAR) or $$, if so the warning names each reason it stays in place and how to fix each
	if expands {
		var why []string
		// checking if a value uses $(VAR), if so the secret part goes in its own env var
		if forms.vars || !forms.dollars {
			why = append(why, "A value uses $(VAR), which Kubernetes expands only in a literal value and not in one read from a Secret, so the export can't move it. "+
				"Put the secret part in its own env var read from a Secret (valueFrom.secretKeyRef) and refer to it with $(VAR)")
		}
		// checking if a value uses $$, if so it goes in a Secret with a single $
		if forms.dollars {
			why = append(why, "A value uses $$, which Kubernetes reads as $ only in a literal value, so read from a Secret it would stay $$ and the export can't move it. "+
				"Put the value in a Secret with a single $ for each $$, and read it with valueFrom.secretKeyRef")
		}
		// checking if another value is somewhere no Secret reference can replace, if so that reason is named too
		if unmovable {
			why = append(why, "A value is also in a field the export can't read from a Secret. "+
				"Move it into a Secret and reference it (env valueFrom.secretKeyRef, or a Secret volume)")
		}
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "SECRET_IN_MANIFEST",
			"holds what looks like a secret value in %s; it was redacted, so this resource is kept out of the applied manifests. %s",
			strings.Join(paths, ", "), strings.Join(why, ". "))
		return
	}
	// invoking AddFinding to warn where the secret values were and how to fix it, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "SECRET_IN_MANIFEST",
		"holds what looks like a secret value in %s; it was redacted, so this resource is kept out of the applied manifests. "+
			"Move the value into a Secret and reference it (env valueFrom.secretKeyRef, or a Secret volume)",
		strings.Join(paths, ", "))
}

// notCheckedFinding adds the VALUE_NOT_CHECKED warning for the values found that couldnt be checked in full, the first three paths with why and how many more, and hint, how to keep them in
func notCheckedFinding(o *resource.Object, found []embeddedFinding, hint string) {
	// one Labeler for the finding, so a key that looks like a secret isnt shown, its defined in label.go
	var labels Labeler
	paths := make([]string, 0, min(len(found), 4))
	for i, f := range found {
		// checking if three are listed already, if so the rest is a count
		if i == 3 {
			paths = append(paths, fmt.Sprintf("and %d more", len(found)-3))
			break
		}
		paths = append(paths, fmt.Sprintf("%s (%s)", labels.Path(f.path), f.why))
	}
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "VALUE_NOT_CHECKED",
		"holds encoded text in %s that couldn't be checked in full; it was redacted, since what wasn't checked could hold a secret, so this resource is kept out of the applied manifests. %s",
		strings.Join(paths, ", "), hint)
}

// embeddedSecrets takes an object thats not a Secret, replaces the secret values in its fields and records each as a SECRET_VALUE redaction
// it gives back each value it replaced, its path and why, and nothing for an object thats dropped anyway or in a group in skipGroups
// and which of $(VAR) and $$ the values it marked as unable to move used
// b is what its annotations may still decode, lb what its names may still have judged
func embeddedSecrets(o *resource.Object, b *budget, lb *labelBudget) ([]embeddedFinding, expandForms) {
	group := o.GroupVersionKind().Group
	// checking if the object will be dropped anyway, if so its left alone
	if o.Partial {
		return nil, expandForms{}
	}
	var found []embeddedFinding
	// redact records one dropped value, for the finding and as a SECRET_VALUE redaction that keeps the resource out of the applied set
	redact := func(path, why string) {
		found = append(found, embeddedFinding{path, why})
		o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
			Path:   path,
			Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE,
		})
	}
	// checking if its the object that goes into the snapshot, not a copy found inside one, if so each value the gatekeeper would stop on as it inflates is replaced first
	// an object in a group left alone goes into the snapshot too, so it gets this one check, invoking previewInflate, its defined in preview.go
	// a copy found inside an annotation has only its gzipped words counted, from what the object it was in may still decode, invoking judgeOnly, its defined in preview.go
	if b.preview {
		b.preview = false
		o.Inflates = previewInflate(o.Object, maxFieldInflate, redact)
	} else {
		judgeOnly(o.Object, b, redact)
	}
	// checking if its in a group meant to hold references or ciphertext, if so only what is unmistakably a credential is replaced, invoking unmistakable, its defined below
	// its annotations are judged as any kind's are, after, since what a group holds describes its own fields, not what is written on the object
	if skipGroups[group] {
		o.Object, _ = unmistakable(o.Object, "", redact).(map[string]any)
		// invoking redactAnnotations, its defined below
		if meta, ok := o.Object["metadata"]; ok {
			redactAnnotations(meta, b, redact, dropLink(o))
		}
		return found, expandForms{}
	}
	refs := referenceKeys[group]
	// invoking holdName to keep a ConstraintTemplate's kind out of the walk, its put back when this returns, its defined in known.go
	defer holdName(o)()
	// invoking holdGKEImage to keep GKE's pinned token-broker-adc-init image out of the walk, its put back when this returns, its defined in settings.go
	defer holdGKEImage(o)()
	kind := o.GroupVersionKind().Kind
	var held map[string]any
	// checking if its a kind the export can move values out of, if so the values are kept as they were, to see which use $(VAR) or $$
	if _, ok := PodSpec(group, kind); ok {
		held, _ = deepCopy(o.Object).(map[string]any)
	}
	start := len(o.Redactions)
	// invoking inlineStore to replace the values a SecretStore's fake provider holds inline, its defined below
	inlineStore(o.Object, group, kind, redact)
	// invoking blankPlainSecretFields to replace the fields the object's API defines to hold a secret, whatever the value looks like, its defined in fields.go
	blankPlainSecretFields(o, redact)
	// going through the top-level fields in a fixed order
	for _, key := range slices.Sorted(maps.Keys(o.Object)) {
		v := o.Object[key]
		// checking which top-level field this is, apiVersion and kind are skipped, status is searched only for protected settings and metadata only partly
		switch key {
		case "apiVersion", "kind":
			continue
		case "status":
			// invoking blankProtected to replace the values of protected settings a controller copied into status, its defined below
			o.Object[key] = blankProtected(v, key, redact)
			continue
		case "metadata":
			// names and labels are not secret, annotations rarely are, so only unmistakable values count there
			// invoking redactAnnotations to drop those, its defined below
			redactAnnotations(v, b, redact, dropLink(o))
			continue
		}
		// checking if its a ConfigMap's binaryData, if so each value is decoded and judged as text
		if key == "binaryData" {
			// invoking walkBinary to judge each decoded value, its defined below
			walkBinary(v, lb, redact)
			continue
		}
		// invoking protected and checking if the field holds protected settings, if so every value under it is replaced, its defined below
		if protected(key) {
			o.Object[key] = blankAll(v, key, redact)
			continue
		}
		// invoking walk to replace secret values anywhere under this field, its defined below
		o.Object[key] = walk(v, key, refs, lb, redact)
	}
	// checking if the values were kept, if so invoking markExpands to mark the ones that cant move for using $(VAR) or $$, its defined in moved.go
	var forms expandForms
	if held != nil {
		forms = markExpands(held, group, kind, o.Redactions[start:])
	}
	return found, forms
}

// shapeKinds are the kinds of credential the gatekeeper refuses as they are, by their fixed prefix or structure, the formats and URL rules of internal/gatekeeper/contract/detect.go
// a group left alone is judged by these alone, so a setting a schema's description shows, like password: changeme, keeps its CRD in the applied set as the gatekeeper passes it
var shapeKinds = map[string]bool{
	"a private key": true, "an AWS access key": true, "a JSON web token": true, "a URL with a password": true, "a URL with a token as its user": true,
	"a GitHub token": true, "a GitHub fine-grained token": true, "a Slack token": true, "a Stripe key": true, "a Google API key": true,
	"a SetDrift API token": true, "an Azure storage account key": true,
}

// keyStart matches a private key as the gatekeeper does, its BEGIN line and the start of the key itself, base64 after any PEM header lines, raw or with JSON's escaped newlines
// so a placeholder after the BEGIN line, like the <private-key> in a CRD description's example layout, isnt one, valuePatterns' private key takes the BEGIN line alone
var keyStart = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]{0,40}PRIVATE KEY-----(?:\s|\\[nr])*(?:[A-Za-z-]{2,20}: [^\n\\]{1,200}(?:\s|\\[nr])+)*[A-Za-z0-9+/]{32}`)

// shapeSet is the patterns of shapeKinds, from valuePatterns, a private key by keyStart
var shapeSet = func() *patternSet {
	var ps []valuePattern
	for _, p := range valuePatterns {
		// checking if its a private key, if so its the gatekeeper's pattern
		if p.what == "a private key" {
			p = valuePattern{p.what, keyStart, nil}
		}
		if shapeKinds[p.what] {
			ps = append(ps, p)
		}
	}
	return newPatternSet(ps, locators, true)
}()

// unmistakable takes a value and its path and gives it back with each string holding a credential the gatekeeper refuses as it is replaced, by shapeSet alone, never by a key's name, calling redact for each
// one encoded or escaped is replaced already, by previewInflate, which judges the shapes a string doesnt show as it is, see preview.go
// the vendors' example keys are no credential's shape, so a CRD's description showing one is kept, matched exactly, see examples.go
func unmistakable(v any, path string, redact func(path, why string)) any {
	// checking what kind of value it is, maps and lists are gone through, strings are matched
	switch n := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(n)) {
			n[k] = unmistakable(n[k], strings.TrimPrefix(path+"."+k, "."), redact)
		}
	case []any:
		for i := range n {
			n[i] = unmistakable(n[i], fmt.Sprintf("%s[%d]", path, i), redact)
		}
	case string:
		// invoking matchValueIn and checking if it holds one of the shapes, if so only where it is is replaced, invoking scrub, its defined in patterns.go and scrub.go
		if why := matchValueIn(shapeSet, n); why != "" {
			redact(path, why)
			return scrub(n)
		}
	}
	return v
}

// inlineStore takes an object and, when its an External Secrets SecretStore or ClusterSecretStore, replaces each value its fake provider holds inline, data[].value and data[].valueMap, calling redact for each
// the fake provider serves those values as if from a secret manager, so each is a secret value whatever its key is called
func inlineStore(obj map[string]any, group, kind string, redact func(path, why string)) {
	// checking if its a store
	if group != "external-secrets.io" || (kind != "SecretStore" && kind != "ClusterSecretStore") {
		return
	}
	data, _, _ := unstructured.NestedSlice(obj, "spec", "provider", "fake", "data")
	// going through the items, replacing the value and every value in the valueMap of each
	for i, item := range data {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		path := fmt.Sprintf("spec.provider.fake.data[%d]", i)
		// checking if it has a value, if so its replaced
		if v, ok := m["value"].(string); ok && v != "" && v != Placeholder {
			m["value"] = Placeholder
			redact(path+".value", "a value a fake secret store serves")
		}
		// checking if it has a valueMap, if so every value in it is replaced, invoking blankAll, its defined below
		if vm, ok := m["valueMap"]; ok {
			m["valueMap"] = blankAll(vm, path+".valueMap", func(p, _ string) { redact(p, "a value a fake secret store serves") })
		}
	}
	// checking if there were items, if so theyre set back, NestedSlice gives a copy
	if len(data) > 0 {
		_ = unstructured.SetNestedSlice(obj, data, "spec", "provider", "fake", "data")
	}
}

// redactAnnotations takes an object's metadata and replaces each annotation thats unmistakably a credential, calling redact with its path and why
// a Secret's go through it too, after its data, so a credential in another annotation isnt left in an export
// b is what they may still decode, an annotation the budget ran out on is replaced whole
// an annotation that is only a link with a token in its path, like a shared document's or a dashboard's, is dropped and drop called with its path instead
// the token opens what it links to, so it never leaves the cluster, but the link is no setting the object needs, so the object is still applied
func redactAnnotations(meta any, b *budget, redact func(path, why string), drop func(path string)) {
	// invoking annotations to read each that's a string, even when another isnt, its defined below
	ann, raw := annotations(meta)
	// going through the annotations in sorted order
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		// checking if its Argo CD's tracking id in its usual form, if so its a name, not a secret
		if k == argoTrackingID && trackingIDShape.MatchString(ann[k]) {
			continue
		}
		// invoking matchValue and checking if this annotation is unmistakably a credential, if so its value is dropped, its defined in patterns.go
		if why := matchValue(ann[k]); why != "" {
			// invoking linkOnly and checking if its only a link, if so its dropped, its defined below
			if why == urlPathWhy && linkOnly(ann[k]) {
				delete(raw, k)
				drop("metadata.annotations." + k)
				continue
			}
			// invoking scrub to replace only the secret lines of a longer annotation, its defined in scrub.go
			raw[k] = scrub(ann[k])
			redact("metadata.annotations."+k, why)
			continue
		}
		// checking if the key names a secret and the value mixes letters and digits, or the value assigns one, like a check's config
		if name := k[strings.LastIndexByte(k, '/')+1:]; !knownAnnotation(k) && !readsShell(ann[k]) && !enumValues[ann[k]] && (namedSecret(name, ann[k]) && mixedValue(ann[k]) || assignedSecret(ann[k])) {
			raw[k] = Placeholder
			redact("metadata.annotations."+k, "secret-like annotation")
			continue
		}
		// invoking decodedSecret and checking if it holds a secret once decoded, as JSON, base64, gzip or more than one of those, its defined in copies.go
		if out, why, ok := decodedSecret(ann[k], maxLayers, b); ok {
			raw[k] = out
			redact("metadata.annotations."+k, why)
			continue
		}
		// invoking knownAnnotation and candidateWhy for a random token under a key that says nothing, alone or in a k=v, list, hidden whole, theyre defined in candidate.go
		// digests, hashes, UUIDs, ULIDs and request ids arent random by randomLooking's rules, so theyre kept
		if !knownAnnotation(k) {
			if why := annotationWhy(ann[k]); why != "" {
				raw[k] = Placeholder
				redact("metadata.annotations."+k, why)
			}
		}
	}
}

// enumValues are settings an annotation with a secret-like name takes, like cert-manager's private-key-encoding
var enumValues = map[string]bool{"PKCS1": true, "PKCS8": true}

// mixedValue tells if v is one word with both letters and digits or both cases
func mixedValue(v string) bool {
	return !strings.ContainsAny(v, " /,.:") && (mixedCase(v) || strings.ContainsAny(v, "0123456789") && strings.Trim(v, "0123456789") != "")
}

// urlPathWhy is why a token in a URL's path is redacted, the name of its pattern in patterns.go
const urlPathWhy = "a token in a URL's path"

// linkOnly tells if an annotation's value is one URL and nothing else, a link a person or tool put there
func linkOnly(v string) bool {
	return (strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://")) && !strings.ContainsAny(v, " \t\r\n")
}

// dropLink gives back the drop redactAnnotations calls for an object, it records the dropped link as an annotation removed like last-applied, which doesnt keep the object out of the applied set
func dropLink(o *resource.Object) func(path string) {
	return func(path string) {
		o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
			Path:   path,
			Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_LAST_APPLIED_CONFIGURATION,
		})
	}
}

// annotations takes an object's metadata and gives back its annotations that are strings, and the map they are in, so one replaced is set there
// a value that isnt a string, like true unquoted in a file, is left out, the others are still read
func annotations(meta any) (map[string]string, map[string]any) {
	m, _ := meta.(map[string]any)
	raw, _ := m["annotations"].(map[string]any)
	out := map[string]string{}
	// going through the annotations, keeping the strings
	for k, v := range raw {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out, raw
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
// a Secret gives a hit for each value thats not the placeholder and for its last-applied annotation, and obj itself isnt changed
func Scan(obj map[string]any) []Hit {
	m, _ := deepCopy(obj).(map[string]any)
	u := &unstructured.Unstructured{Object: m}
	// one Labeler for the object, so two secret-looking keys dont look the same, its defined in label.go
	// it holds the object's budget for judging names, every name judged in the scan takes from it
	labels := Labeler{budget: newLabelBudget()}
	// checking if its a Secret, if so each value thats not the placeholder is a hit, as an older tool or a person can have written it, invoking secretHits, its defined in secretscan.go
	if u.GroupVersionKind().Group == "" && u.GetKind() == "Secret" {
		return secretHits(obj, &labels)
	}
	o := resource.New(u)
	var hits []Hit
	// invoking embeddedSecrets on the copy with a full budget, its defined above and newBudget in copies.go, reading its values as the gatekeeper inflates them as the redactor does
	b := newBudget()
	b.preview = true
	found, _ := embeddedSecrets(o, b, labels.budget)
	for _, f := range found {
		// invoking PathIn so a key that looks like a secret, or holds one between its dots, isnt shown, its defined in label.go
		hits = append(hits, Hit{Path: labels.PathIn(obj, f.path), Why: f.why})
	}
	// going through the links with a token that were dropped, each is a value the redactor takes out
	for _, r := range o.Redactions {
		if r.GetReason() == snapshotv1alpha1.RedactionReason_REDACTION_REASON_LAST_APPLIED_CONFIGURATION {
			hits = append(hits, Hit{Path: labels.PathIn(obj, r.GetPath()), Why: urlPathWhy})
		}
	}
	// checking the rest of metadata, the redactor reads only its annotations, so a value anywhere else in it, labels or a field of its own, is found too
	// a name or label shaped like an ID isnt a credential to judge, so its the same judging as values outside an object
	if meta, ok := obj["metadata"]; ok {
		rest := meta
		if mm, ok := meta.(map[string]any); ok {
			rest = maps.Clone(mm)
			delete(rest.(map[string]any), "annotations")
			delete(rest.(map[string]any), "managedFields")
		}
		walk(deepCopy(rest), "metadata", nil, labels.budget, func(path, why string) {
			hits = append(hits, Hit{Path: labels.PathIn(obj, path), Why: why})
		})
	}
	// invoking nestedSecretHits to find a Secret inside the object, like in a List or a Template's objects, its defined in secretscan.go
	hits = append(hits, nestedSecretHits(obj, false, &labels)...)
	// invoking keyHits to find a key that looks like a credential itself, its defined below
	return append(hits, keyHits(obj, &labels)...)
}

// wordsKey matches a key of lower-case words run together in camel case, the last one maybe ending in digits, like previousSnapshotSha256
var wordsKey = regexp.MustCompile(`^[a-z]{2,}(?:[A-Z][a-z]{2,})*(?:[A-Z][a-z]*[0-9]+)?$`)

// keyHits takes a value and the Labeler its paths are shown with, and gives back a hit for each key in it that looks like a credential itself, as the redactor keeps keys
func keyHits(root any, labels *Labeler) []Hit {
	var hits []Hit
	var each func(v any, path string)
	each = func(v any, path string) {
		switch n := v.(type) {
		case map[string]any:
			// going through the keys in sorted order
			for _, k := range slices.Sorted(maps.Keys(n)) {
				p := k
				if path != "" {
					p = path + "." + k
				}
				// invoking secretLabel to check if the key looks like a secret, its defined in label.go, a key of words run together is a name there (keySpans)
				if labels.judging().secretLabel(k) {
					hits = append(hits, Hit{Path: labels.PathIn(root, p), Why: "a key that looks like a credential"})
				}
				each(n[k], p)
			}
		case []any:
			for i, it := range n {
				each(it, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	}
	each(root, "")
	return hits
}

// Values takes v, a document parsed from JSON or YAML thats not a Kubernetes object, such as an EKS add-on's configuration, and drops its secret values
// it uses the same detection as manifests, replacing each with Placeholder, and gives back v and the paths it replaced, e.g. agent.apiKey
// the paths are for showing, a key that looks like a secret is given as its stand-in (Labeler in label.go)
func Values(v any) (any, []string) {
	var paths []string
	labels := Labeler{budget: newLabelBudget()}
	// invoking judge to replace each gzipped word past what one object may inflate, so the walk inflates no more, its defined in reading.go
	v = NewReading().judge(v, "", nil, func(path string, _ []pathStep) { paths = append(paths, labels.Path(path)) })
	// invoking walk with a redact that only records the path, without the leading dot, its defined below
	v = walk(v, "", nil, labels.budget, func(path, _ string) {
		paths = append(paths, labels.Path(strings.TrimPrefix(path, ".")))
	})
	return v, paths
}

// ScanValues takes v, a document parsed from JSON or YAML thats not a Kubernetes object, and gives back a hit for each value Values would replace, by path and rule
// v itself is not changed, the paths are given as Values gives them
// what it inflates is bounded as one object's reading is, invoking NewReading, its defined in reading.go
func ScanValues(v any) []Hit {
	return NewReading().ScanValues(v)
}

// scanValues is ScanValues on a value a Reading judged already
func scanValues(v any) []Hit {
	var hits []Hit
	labels := Labeler{budget: newLabelBudget()}
	// invoking walk on a copy with a redact that only records the path and rule, without the leading dot
	// invoking PathIn so each key is judged whole, its defined in label.go
	walk(deepCopy(v), "", nil, labels.budget, func(path, why string) {
		hits = append(hits, Hit{Path: labels.PathIn(v, strings.TrimPrefix(path, ".")), Why: why})
	})
	// invoking nestedSecretHits to find a Secret among the values, like one in a top-level array, its defined in secretscan.go
	hits = append(hits, nestedSecretHits(v, true, &labels)...)
	// invoking keyHits to find a key that looks like a credential itself, its defined above
	return append(hits, keyHits(v, &labels)...)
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
		// invoking decodedSecret and checking if it holds a secret once decoded, like a copy of an object in an annotation, its defined in copies.go
		if out, _, ok := decodedSecret(s, maxLayers, newBudget()); ok {
			return out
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
func walk(v any, path string, refs map[string]bool, b *labelBudget, redact func(path, why string)) any {
	// checking what kind of value it is, maps go to walkMap, lists are walked item by item, strings are matched
	switch n := v.(type) {
	case map[string]any:
		// invoking walkMap for a map, its defined below
		return walkMap(n, path, refs, b, redact)
	case []any:
		// invoking listStrings for the items' strings as they are, for the join across them below, its defined below
		idx, vals := listStrings(n)
		// invoking toolArgItems for the items that are a password after a tool's flag, like the one after docker login -p in container args, its defined in patterns.go
		tools := toolArgItems(n)
		// going through each list item, labelled by its name when it has one, by its index otherwise
		for i, item := range n {
			label := fmt.Sprint(i)
			// checking if the item before is a flag with a secret-like name, like --db-pass in container args, if so this item is its value
			// invoking secretFlag and plausibleAssigned to check, theyre defined in assign.go and patterns.go
			// checking if the item is a password a tool's flag takes, if so its dropped
			if s, ok := item.(string); ok && tools[i] && s != Placeholder {
				n[i] = Placeholder
				redact(fmt.Sprintf("%s[%s]", path, label), "a password after a tool's flag")
				continue
			}
			if s, ok := item.(string); ok && i > 0 {
				if prev, ok := n[i-1].(string); ok && prev != Placeholder && (secretFlag(prev) || passwordShort(n[:i-1], prev, s)) && !strings.HasPrefix(s, "-") && plausibleAssigned(s) {
					n[i] = Placeholder
					redact(fmt.Sprintf("%s[%s]", path, label), "a value after the flag "+b.label(prev))
					continue
				}
			}
			// checking if the item is a map
			if m, ok := item.(map[string]any); ok {
				// checking if it has a name, if so thats its label in the path
				// invoking secretLabel to keep the index for a name that looks like a secret itself, walkMap replaces that name in the item too, its defined in label.go
				// invoking variableItem to keep an admission policy variable's name, a CEL identifier, its defined in known.go
				if name, ok := m["name"].(string); ok && (!b.secretLabel(name) || variableItem(path, name)) {
					label = name
				}
			}
			n[i] = walk(item, fmt.Sprintf("%s[%s]", path, label), refs, b, redact)
		}
		// invoking listJoin for a token cut across the list's items, like two env vars of one container, its defined below
		listJoin(n, idx, vals, path, b, redact)
		return n
	case string:
		// invoking judge and checking if the string is a secret with no name to go on, if so its dropped, its defined in assign.go
		if why := judge(n); why != "" {
			redact(path, why)
			// invoking scrub to replace only where the secret is, its defined in scrub.go
			return scrub(n)
		}
		// invoking secretCopyText and checking if the string is a Secret's manifest, like a ConfigMap key holding one under any name, if so its replaced whole, its defined in copies.go
		if secretCopyText(n) {
			redact(path, secretCopyWhy)
			return Placeholder
		}
	}
	return v
}

// passwordShort tells if -p after a user flag gives a password, not a port, or the database a MySQL client reads there
func passwordShort(before []any, prev, v string) bool {
	return prev == "-p" && !readsShell(v) && !slices.ContainsFunc(before, mysqlClient) && strings.Trim(v, "0123456789:.") != "" && slices.ContainsFunc(before, func(a any) bool { return a == "-u" || a == "--user" })
}

// mysqlClient tells if a list item runs a MySQL or MariaDB client, by its name or path
func mysqlClient(a any) bool {
	s, _ := a.(string)
	switch s[strings.LastIndexByte(s, '/')+1:] {
	case "mysql", "mysqldump", "mysqladmin", "mysqlimport", "mariadb", "mariadb-dump", "mariadb-admin":
		return true
	}
	return false
}

// listStrings gives the indexes of a list's items that are strings, or name and value pairs like env vars, and the strings, each item's string or value
func listStrings(n []any) (idx []int, vals []string) {
	if len(n) < 2 {
		return nil, nil
	}
	for i, item := range n {
		s, ok := item.(string)
		if m, isMap := item.(map[string]any); isMap {
			s, ok = m["value"].(string)
		}
		if ok && s != Placeholder && len(s) >= minRunPiece {
			idx, vals = append(idx, i), append(vals, s)
		}
	}
	return idx, vals
}

// listJoin takes a list, its strings by listStrings as they were before the walk, and its path and hides, whole, the strings of a token cut across its items (siblingJoin in candidate.go)
func listJoin(n []any, idx []int, vals []string, path string, b *labelBudget, redact func(path, why string)) {
	if len(vals) < 2 {
		return
	}
	why, took := siblingJoin(vals)
	for _, t := range took {
		i := idx[t]
		label := fmt.Sprint(i)
		if m, isMap := n[i].(map[string]any); isMap {
			if name, ok := m["name"].(string); ok && !b.secretLabel(name) {
				label = name
			}
			if m["value"] != Placeholder {
				m["value"] = Placeholder
				redact(fmt.Sprintf("%s[%s].value", path, label), why)
			}
			continue
		}
		if n[i] != Placeholder {
			n[i] = Placeholder
			redact(fmt.Sprintf("%s[%s]", path, label), why)
		}
	}
}

// walkMap takes a map and its path and gives it back with secret values replaced, its walk for a map
// a map holding a name and a value, like an env var, is a pair, the name says whether the value is a secret
func walkMap(n map[string]any, path string, refs map[string]bool, b *labelBudget, redact func(path, why string)) map[string]any {
	// invoking siblingStrings for the string values as they are, for the join across them below, its defined below
	keys, vals := siblingStrings(n)
	// inner records the keys whose values were hidden whole for a credential of their own, not a random token, which a join with a sibling doesnt need
	inner := map[string]bool{}
	redact = sibling(redact, path, inner)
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
			if why, whole := namedWhy(by, "name", val, b); why != "" {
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
			n[k] = walk(n[k], p, refs, b, redact)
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
			if why, whole := namedWhy(k, "key", s, b); why != "" {
				n[k] = replaced(s, whole)
				redact(p, why)
				continue
			}
			// invoking secretCopyText and checking if its a Secret's manifest, judged by what it holds and not by the key's name, if so its replaced whole, its defined in copies.go
			if secretCopyText(s) {
				n[k] = Placeholder
				redact(p, secretCopyWhy)
			}
		}
	}
	// invoking siblingJoin for a token cut across the map's string values as they were, like a ConfigMap's part1 and part2, each value it took is hidden whole, its defined in candidate.go
	// the values as they were, as one half hidden by itself above leaves the other half to the join
	if len(inner) > 0 {
		k2, v2 := keys[:0:0], vals[:0:0]
		for i, k := range keys {
			if !inner[k] {
				k2, v2 = append(k2, k), append(v2, vals[i])
			}
		}
		keys, vals = k2, v2
	}
	if len(vals) > 1 {
		if why, took := siblingJoin(vals); why != "" {
			for _, i := range took {
				if n[keys[i]] != Placeholder {
					n[keys[i]] = Placeholder
					redact(path+"."+keys[i], why)
				}
			}
		}
	}
	return n
}

// sibling wraps redact to record in inner each key of the map at path hidden for anything but a random token, a credential by itself or a secret-like name
func sibling(redact func(path, why string), path string, inner map[string]bool) func(path, why string) {
	return func(p, why string) {
		if k, ok := strings.CutPrefix(p, path+"."); ok && !strings.Contains(why, "random-looking") {
			inner[strings.TrimSuffix(k, ".value")] = true
		}
		redact(p, why)
	}
}

// siblingStrings gives a map's keys whose values are strings not hidden yet, in sorted order, and those strings
func siblingStrings(n map[string]any) (keys, vals []string) {
	for _, k := range slices.Sorted(maps.Keys(n)) {
		if s, ok := n[k].(string); ok && s != Placeholder && len(s) >= minRunPiece {
			keys, vals = append(keys, k), append(vals, s)
		}
	}
	return keys, vals
}

// namedWhy takes a name, what kind of name it is, key or name, and the string under it, and tells why the string is a secret, or empty when it isnt one
// a credential pattern wins, then the name, then the checks that need no name
// whole says the name made it a secret, so the value goes whole, otherwise only where the secret is
func namedWhy(name, kind, s string, b *labelBudget) (why string, whole bool) {
	// invoking namedSecret to check if the name is secret-like and the value could be the secret, its defined in names.go
	named := namedSecret(name, s)
	// invoking matchValue to check the credential patterns first, so the finding names the kind of credential, its defined in patterns.go
	if why := matchValue(s); why != "" {
		return why, named
	}
	// checking if the name made it a secret
	if named {
		// invoking Label so a name that also looks like a secret itself isnt shown, its defined in label.go
		return "secret-like " + kind + " " + b.label(name), true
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
	// invoking shortToken for a short random token as the whole value, its defined in entropy.go
	if shortToken(s) {
		return "a random-looking value", false
	}
	// invoking holdsPayload and judgeRestOf for the checks that need no name, the patterns already ran, theyre defined in payload.go and assign.go
	payload := holdsPayload(s)
	if why := judgeRestOf(s, payload); why != "" {
		return why, false
	}
	// checking if it holds a config file, if so each line and key in it is judged as a top-level one is, invoking payloadSecrets, its defined in payload.go
	if payload {
		return payloadSecretsAfterRest(s), false
	}
	// invoking candidateWhy for each candidate in a value with no config file in it, like a token in a line of prose, its defined in candidate.go
	return candidateWhy(s), false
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
func walkBinary(v any, budget *labelBudget, redact func(path, why string)) {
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
		// invoking gunzip and checking if its gzipped, if so its inflated text is judged, and a value that couldnt be inflated in full is replaced, its defined in decode.go
		if g, short, ok := gunzip(b); ok {
			if short != "" {
				m[k] = base64.StdEncoding.EncodeToString([]byte(Placeholder))
				redact("binaryData."+k, short+" in binaryData")
				continue
			}
			b = g
		}
		text := string(b)
		// invoking matchValue on the decoded value, and on its text when its text, checking for a credential, its defined in patterns.go
		why := matchValue(text)
		// checking if nothing matched and its text, if so the name checks inside it run too
		if why == "" && printable(text) {
			// invoking namedWhy on the key and the decoded text, its defined above
			why, _ = namedWhy(k, "key", text, budget)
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
