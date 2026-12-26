// moves a workload's redacted env values, and command and args items, into a Secret with placeholders, so the workload is still applied
// the workload reads each value with valueFrom.secretKeyRef, an item becomes $(VAR) with VAR read the same way, and the Secret goes to redacted/ like any other
// redact.Movable in pkg/redact/moved.go decides which values can move, a workload with any other redacted value stays reference-only

package kustomize

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// movedFromEvidence is the provenance evidence a Secret made from a workload's values carries, naming the workload, it isnt in the cluster so the overview doesnt count it as read
const movedFromEvidence = "setdrift.io/moved-from"

// MadeByExport tells if r is a Secret the export made from a workload's values, not one the cluster has
func MadeByExport(r *snapshotv1alpha1.Resource) bool {
	_, ok := r.GetProvenance().GetEvidence()[movedFromEvidence]
	return ok
}

// movedKey is one key of a moved Secret and where its value is in the source workload, as a jq path, for RESTORE.md's copy command
type movedKey struct{ key, source string }

// movedSecret is a Secret the export made from a workload's redacted values
type movedSecret struct {
	// the workload the values came from, as the snapshot has it
	from *snapshotv1alpha1.Resource
	// the Secret's keys, in order
	keys []movedKey
}

// MoveEnvSecrets takes a snapshot and gives back the one the export writes, each workload whose redacted values can all move reading them from a new Secret
// s itself isnt changed, and when nothing moves its given back as is
func MoveEnvSecrets(s *snapshotv1alpha1.Snapshot) *snapshotv1alpha1.Snapshot {
	// invoking moveSecrets, its defined below
	out, _ := moveSecrets(s)
	return out
}

// moveSecrets is MoveEnvSecrets, also giving back each new Secret with where its values came from
func moveSecrets(s *snapshotv1alpha1.Snapshot) (*snapshotv1alpha1.Snapshot, map[*snapshotv1alpha1.Resource]*movedSecret) {
	names := map[string]bool{}
	// collecting the Secrets the snapshot has, a new one never takes a name in use
	for _, r := range s.GetResources() {
		// checking if its a core Secret
		if r.ApiVersion == "v1" && r.Kind == "Secret" {
			names[r.Namespace+"/"+r.Name] = true
		}
	}
	var resources []*snapshotv1alpha1.Resource
	moved := map[*snapshotv1alpha1.Resource]*movedSecret{}
	// going through the resources, moving the values out of each one that can
	for i, r := range s.GetResources() {
		// invoking moveOne to move r's values, its defined below
		w, secret, keys := moveOne(r, names)
		// checking if nothing moved, if so r stays as it is
		if w == nil {
			// checking if something moved before, if so r is copied over
			if resources != nil {
				resources = append(resources, r)
			}
			continue
		}
		// checking if this is the first move, if so the resources before it are copied over
		if resources == nil {
			resources = append([]*snapshotv1alpha1.Resource{}, s.Resources[:i]...)
		}
		resources = append(resources, w, secret)
		moved[secret] = &movedSecret{from: r, keys: keys}
	}
	// checking if nothing moved, if so the snapshot is given back as is
	if resources == nil {
		return s, nil
	}
	// cloning the snapshot without its resources, then giving the copy the new ones
	all := s.Resources
	s.Resources = nil
	out, _ := proto.Clone(s).(*snapshotv1alpha1.Snapshot)
	s.Resources = all
	out.Resources = resources
	return out, moved
}

// moveOne takes a resource and the Secret names in use, and when all its redacted values can move gives back the workload reading them from a new Secret, that Secret and its keys
// it gives back nils when r has no redacted values, or one that cant move
func moveOne(r *snapshotv1alpha1.Resource, names map[string]bool) (*snapshotv1alpha1.Resource, *snapshotv1alpha1.Resource, []movedKey) {
	group := kube.Group(r.ApiVersion)
	var values []redact.MovedValue
	// going through r's redactions, every one must be a secret value that can move
	for _, red := range r.Redactions {
		v, ok := redact.Movable(group, r.Kind, red.Path)
		// checking if its anything but a secret value that can move, or one using $(VAR) or $$, which Kubernetes doesnt expand in a value read from a Secret, if so r stays reference-only
		if red.Reason != snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE || !ok || red.Expands {
			return nil, nil, nil
		}
		values = append(values, v)
	}
	name := redact.MovedSecretName(r.Kind, r.Name)
	// checking if theres nothing to move, or the Secret's name is taken, if so r stays as it is
	if len(values) == 0 || names[r.Namespace+"/"+name] {
		return nil, nil, nil
	}
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(r.ManifestJson))
	// keeping numbers as they were written, a float64 would write a large one in another form
	dec.UseNumber()
	// decoding the manifest, one that doesnt parse stays reference-only
	if dec.Decode(&m) != nil {
		return nil, nil, nil
	}
	// invoking keyNames to give each value its key in the Secret, its defined below
	keys := keyNames(values)
	data := map[string]any{}
	var moved []movedKey
	// going through the values, moving each one
	for i, v := range values {
		// invoking moveValue to point the workload at the Secret, its defined below
		placeholder, source, ok := moveValue(m, v, name, keys[i])
		// checking if the value wasnt where its path says, if so r stays reference-only
		if !ok {
			return nil, nil, nil
		}
		data[keys[i]] = base64.StdEncoding.EncodeToString([]byte(placeholder))
		moved = append(moved, movedKey{keys[i], source})
	}
	b, err := json.Marshal(m)
	// checking if the workload marshals back, it always should
	if err != nil {
		return nil, nil, nil
	}
	w, _ := proto.Clone(r).(*snapshotv1alpha1.Resource)
	w.ManifestJson, w.Redactions, w.Sha256 = string(b), nil, ""
	// the Secret is managed like its workload, so --unmanaged-only writes both or neither, with evidence saying the export made it
	prov, _ := proto.Clone(r.GetProvenance()).(*snapshotv1alpha1.Provenance)
	// checking if the workload had no provenance, if so the Secret gets one only for the evidence
	if prov == nil {
		prov = &snapshotv1alpha1.Provenance{}
	}
	// checking if the evidence map is there
	if prov.Evidence == nil {
		prov.Evidence = map[string]string{}
	}
	prov.Evidence[movedFromEvidence] = r.Kind + "/" + r.Name
	secret := &snapshotv1alpha1.Resource{
		ApiVersion: "v1", Kind: "Secret", Namespace: r.Namespace, Name: name,
		Provenance: prov,
	}
	manifest := map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "data": data,
		"metadata": map[string]any{"name": name, "namespace": r.Namespace},
	}
	// checking if r is cluster-scoped, if so the Secret has no namespace either, the namespace it goes to when applied
	if r.Namespace == "" {
		delete(manifest["metadata"].(map[string]any), "namespace")
	}
	b, err = json.Marshal(manifest)
	if err != nil {
		return nil, nil, nil
	}
	secret.ManifestJson = string(b)
	// recording each key as a secret value, so the Secret is reference-only and RESTORE.md lists it
	for _, k := range moved {
		secret.Redactions = append(secret.Redactions, &snapshotv1alpha1.Redaction{
			Path: "data." + k.key, Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE,
		})
	}
	names[r.Namespace+"/"+name] = true
	return w, secret, moved
}

// keyNames gives each value its key in the Secret, an env var's own name, or container.args.N for an item
// a character a Secret key cant have becomes _, a name two values share gets the container's name in front,
// and a key still used twice, the same env var twice in one container, gets a short hash of where its value is, so no key is used twice
func keyNames(values []redact.MovedValue) []string {
	keys := make([]string, len(values))
	count := map[string]int{}
	// naming each value, counting how often each name comes up
	for i, v := range values {
		keys[i] = validKey(v.Env)
		// checking if its an item, those have no name of their own
		if v.Field != "" {
			keys[i] = fmt.Sprintf("%s.%s.%d", v.Container, v.Field, v.Index)
		}
		count[keys[i]]++
	}
	// going through again, putting the container in front of an env var name used twice
	for i, v := range values {
		// checking if its an env var name more than one value has
		if v.Field == "" && count[keys[i]] > 1 {
			keys[i] = validKey(v.Container + "." + v.Env)
		}
	}
	used := map[string]int{}
	// counting the keys now, a prefixed name can still match another key
	for _, k := range keys {
		used[k]++
	}
	seen := map[redact.MovedValue]int{}
	taken := map[string]bool{}
	// going through a last time, giving a key still used twice a hash of where its value is
	for i, v := range values {
		// the same env var can be in a container twice, its place among them tells the two apart
		nth := seen[v]
		seen[v]++
		// checking if the key is still shared, or a longer one was cut, if so a hash goes on the end
		if used[keys[i]] > 1 || taken[keys[i]] || len(keys[i]) > maxKey {
			sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%s/%s/%d/%d", v.List, v.Container, v.Env, v.Field, v.Index, nth)))
			suffix := "-" + hex.EncodeToString(sum[:4])
			// checking if the key with the hash is too long, if so its cut to fit
			if len(keys[i])+len(suffix) > maxKey {
				keys[i] = keys[i][:maxKey-len(suffix)]
			}
			keys[i] += suffix
		}
		// checking if the key is still taken, a hash matching another key, if so a count goes on the end
		base := keys[i]
		for n := 2; taken[keys[i]]; n++ {
			keys[i] = fmt.Sprintf("%s-%d", base, n)
		}
		taken[keys[i]] = true
	}
	return keys
}

// maxKey is the longest a Secret key can be
const maxKey = 253

// notKeyChar matches a character a Secret key cant have, a key is made of letters, digits, -, _ and .
var notKeyChar = regexp.MustCompile(`[^-._a-zA-Z0-9]`)

// validKey takes an env var name and gives back a Secret key for it, each character a key cant have replaced with _
// a key cant be . or start with .., so one that would gets _ in front
func validKey(name string) string {
	k := notKeyChar.ReplaceAllString(name, "_")
	// checking if its . or starts with .., which a key cant be
	if k == "." || strings.HasPrefix(k, "..") {
		k = "_" + k
	}
	return k
}

// moveValue takes the workload's manifest, where a value is, and the Secret and key it moves to, and points the workload at them
// it gives back the redacted value, for the Secret's placeholder, and where the value is in the source workload as a jq path, ok is false if the value isnt there
func moveValue(m map[string]any, v redact.MovedValue, secret, key string) (placeholder, source string, ok bool) {
	// invoking container to find the container in the Pod spec, its defined below
	c := container(m, v)
	// checking if the container is there
	if c == nil {
		return "", "", false
	}
	ref := map[string]any{"secretKeyRef": map[string]any{"name": secret, "key": key}}
	jqContainer := fmt.Sprintf(".%s.%s[] | select(.name == %s)", v.PodSpec, v.List, jqString(v.Container))
	env, _ := c["env"].([]any)
	// checking if its an env var, if so its value is replaced with the reference
	if v.Field == "" {
		// nth is the env var's place among the container's env vars by its name, total how many have that name
		nth, total, found := 0, 0, ""
		// going through the env vars to find it
		for _, e := range env {
			ev, _ := e.(map[string]any)
			// checking if its an env var by this name
			if ev == nil || ev["name"] != v.Env {
				continue
			}
			total++
			s, isString := ev["value"].(string)
			// checking if its the first one by this name still holding the redacted value, if so its moved
			if found != "" || !isString || !strings.Contains(s, redact.Placeholder) {
				continue
			}
			// checking if what was kept of it uses $(VAR) or $$, invoking Expands, its defined in pkg/redact/moved.go, if so it cant move
			if redact.Expands(s) {
				return "", "", false
			}
			nth, found = total-1, s
			delete(ev, "value")
			ev["valueFrom"] = ref
		}
		// checking if it was found
		if found == "" {
			return "", "", false
		}
		jqEnv := fmt.Sprintf("%s | .env[] | select(.name == %s)", jqContainer, jqString(v.Env))
		// checking if the container has the name more than once, if so the copy command picks this one by its place
		if total > 1 {
			return found, fmt.Sprintf("[%s][%d] | .value", jqEnv, nth), true
		}
		return found, jqEnv + " | .value", true
	}
	items, _ := c[v.Field].([]any)
	// checking if the item is there and holds the redacted value
	if v.Index >= len(items) {
		return "", "", false
	}
	s, isString := items[v.Index].(string)
	// checking if the item is a string holding the redacted value, and doesnt use $(VAR) or $$, invoking Expands, its defined in pkg/redact/moved.go
	if !isString || !strings.Contains(s, redact.Placeholder) || redact.Expands(s) {
		return "", "", false
	}
	// the env var the item reads, Kubernetes puts its value in place of $(VAR) when the container starts
	name := fmt.Sprintf("SETDRIFT_%s_%d", strings.ToUpper(v.Field), v.Index)
	// checking if the container already has an env var by that name, if so the value cant move
	for _, e := range env {
		// checking if its an env var with that name
		if ev, _ := e.(map[string]any); ev != nil && ev["name"] == name {
			return "", "", false
		}
	}
	c["env"] = append(env, map[string]any{"name": name, "valueFrom": ref})
	items[v.Index] = "$(" + name + ")"
	return s, fmt.Sprintf("%s | .%s[%d]", jqContainer, v.Field, v.Index), true
}

// container takes a manifest and where a value is, and gives back the container it names, or nil
func container(m map[string]any, v redact.MovedValue) map[string]any {
	var spec any = m
	// going down the Pod spec's path
	for _, k := range strings.Split(v.PodSpec, ".") {
		obj, _ := spec.(map[string]any)
		spec = obj[k]
	}
	obj, _ := spec.(map[string]any)
	list, _ := obj[v.List].([]any)
	// going through the containers to find the one by name
	for _, c := range list {
		// checking if its the container
		if cm, _ := c.(map[string]any); cm != nil && cm["name"] == v.Container {
			return cm
		}
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
