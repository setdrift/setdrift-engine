// Package untrusted puts a snapshot or objects read from files through the redactor a capture uses, so no command shows a value an older version kept
// a file can be written by an older version or by anyone, so nothing in it is trusted to be redacted already
// diff, snapshot json and translate read files through it, and snapshot scan lists what it would hide
package untrusted

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Budget is the most time judging one file may take, a snapshot or export read for diff, snapshot json or translate, or a file snapshot scan reads
// past it a command never shows or passes what it didnt judge: diff, snapshot json and translate stop, and scan says the file wasnt checked whole
var Budget = 10 * time.Minute

// overBudget is the error given for what took longer than Budget to judge, diff, snapshot json and translate show nothing of it
func overBudget() error {
	return fmt.Errorf("checking its values for credentials took longer than %s, so none of it is shown (it may be crafted to be slow to read)", Budget)
}

// Snapshot takes a snapshot read from a file and puts every value in it through the redactor a capture uses, in place
// each manifest goes through the redact stage as an object just read from a cluster does, then its annotations and labels as on a ConfigMap, as snapshot scan judges them
// the finding messages go through redact.Message, as text from outside, and every other value outside the manifests through redact.Values
// it gives back an error, and changes nothing that could be shown, when a manifest doesnt parse or the judging runs past Budget
func Snapshot(ctx context.Context, s *snapshotv1alpha1.Snapshot) error {
	deadline := time.Now().Add(Budget)
	for i, r := range s.GetResources() {
		// checking if the budget ran out, if so nothing is shown, as a value not judged could be a credential
		if time.Now().After(deadline) {
			return overBudget()
		}
		// invoking redactResource to judge its manifest, its defined below
		if err := redactResource(ctx, r); err != nil {
			return fmt.Errorf("resource %d's manifest %w", i+1, err)
		}
	}
	if time.Now().After(deadline) {
		return overBudget()
	}
	// invoking redactRest for the values outside the manifests, its defined below
	return redactRest(s)
}

// redactResource takes one resource read from a file and puts its manifest through the redact stage, then hides what hideMetadata finds, in place
// the redactions and findings the redactor adds are kept beside the ones the file had, so diff says a value was redacted
func redactResource(ctx context.Context, r *snapshotv1alpha1.Resource) error {
	var m map[string]any
	// checking if the manifest parses as an object, one that doesnt is refused, its text is left out as it may hold secrets
	if err := json.Unmarshal([]byte(r.GetManifestJson()), &m); err != nil || m == nil {
		return errors.New("doesn't parse as a JSON object, so the snapshot isn't shown (content left out of this error, as it may hold secrets)")
	}
	o := resource.New(&unstructured.Unstructured{Object: m})
	// invoking the redact stage's Process on the object alone, as a capture runs it, its defined in pkg/redact/redact.go
	if _, _, err := (redact.SecretRedactor{}).Process(ctx, []*resource.Object{o}); err != nil {
		return fmt.Errorf("can't be redacted: %w", err)
	}
	// invoking hideMetadata to hide the annotation and label values judged as values, its defined below
	hideMetadata(o.Object)
	b, err := marshalPlain(o.Object)
	if err != nil {
		return fmt.Errorf("can't be encoded again: %w", err)
	}
	// checking if anything changed, if so the manifest and its hash are written again, the hash so a later check of it still holds
	if string(b) != r.GetManifestJson() {
		r.ManifestJson = string(b)
		if r.GetSha256() != "" {
			// invoking snapshot.ObjectSHA256, its defined in pkg/snapshot/seal.go
			r.Sha256 = snapshot.ObjectSHA256(r)
		}
	}
	// keeping each redaction and finding the redactor added that the file doesnt have yet
	for _, red := range o.Redactions {
		if !slices.ContainsFunc(r.Redactions, func(x *snapshotv1alpha1.Redaction) bool {
			return x.GetPath() == red.GetPath() && x.GetReason() == red.GetReason()
		}) {
			r.Redactions = append(r.Redactions, red)
		}
	}
	for _, f := range o.Findings {
		if !slices.ContainsFunc(r.Findings, func(x *snapshotv1alpha1.Finding) bool {
			return x.GetCode() == f.GetCode() && x.GetMessage() == f.GetMessage()
		}) {
			r.Findings = append(r.Findings, f)
		}
	}
	return nil
}

// Objects takes objects built from an export's files, as kustomize builds a translation, and puts each through the redact stage and hideMetadata, in place
// it gives back an error when the judging runs past Budget, so nothing it didnt judge is shown
func Objects(ctx context.Context, objs []*unstructured.Unstructured) error {
	deadline := time.Now().Add(Budget)
	for _, u := range objs {
		if time.Now().After(deadline) {
			return overBudget()
		}
		o := resource.New(u)
		// invoking the redact stage's Process on the object alone, its defined in pkg/redact/redact.go
		if _, _, err := (redact.SecretRedactor{}).Process(ctx, []*resource.Object{o}); err != nil {
			return err
		}
		hideMetadata(u.Object)
	}
	return nil
}

// Refuse takes objects built from an export's files and gives back an error when Objects would hide a value in any of them, the objects left as they are
// its for a command that sends the objects on, like verify's dry-run apply, hiding a value there would change what the cluster checks, so the export is refused whole
// an export this version wrote is already redacted, so only an older one, or one edited by hand, is refused
func Refuse(ctx context.Context, objs []*unstructured.Unstructured) error {
	copies := make([]*unstructured.Unstructured, len(objs))
	for i, u := range objs {
		copies[i] = u.DeepCopy()
	}
	// invoking Objects on the copies, its defined above
	if err := Objects(ctx, copies); err != nil {
		return err
	}
	n := 0
	for i := range objs {
		if !reflect.DeepEqual(objs[i].Object, copies[i].Object) {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	verb := "hold"
	if n == 1 {
		verb = "holds"
	}
	return fmt.Errorf("%s in the export %s a value that looks like a credential, so none of it is sent to the cluster. Run setdrift snapshot scan on the export to see where, then export again with this version", text.Plural(n, "object", "objects"), verb)
}

// MetadataOnly takes an object and gives back a ConfigMap holding only its annotations and labels, copies, nil when it has neither
// the redactor reads annotations on most kinds but only unmistakable credentials on a kind it leaves alone, like a CRD, and labels on none
// judging them on a ConfigMap reads them the same way on every kind
func MetadataOnly(obj map[string]any) map[string]any {
	meta, _ := obj["metadata"].(map[string]any)
	stubMeta := map[string]any{"name": "metadata"}
	for _, k := range []string{"annotations", "labels"} {
		if mm, ok := meta[k].(map[string]any); ok && len(mm) > 0 {
			stubMeta[k] = maps.Clone(mm)
		}
	}
	if len(stubMeta) == 1 {
		return nil
	}
	return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": stubMeta}
}

// hideMetadata takes an object and hides what snapshot scan lists in the annotations and labels, MetadataOnly gives what it judges, in place
// the annotations go through the redactor on a ConfigMap, and the labels through redact.Values, which reads values as snapshot scan reads labels
func hideMetadata(obj map[string]any) {
	stub := MetadataOnly(obj)
	if stub == nil {
		return
	}
	meta := obj["metadata"].(map[string]any)
	// invoking redact.Object on the ConfigMap, its defined in pkg/redact/redact.go
	o := resource.New(&unstructured.Unstructured{Object: stub})
	redact.Object(o)
	if ann, ok := o.Object["metadata"].(map[string]any)["annotations"]; ok {
		meta["annotations"] = ann
	}
	// invoking redact.Values on the labels, its defined in pkg/redact/embedded.go
	if lb, ok := meta["labels"].(map[string]any); ok && len(lb) > 0 {
		if v, paths := redact.Values(lb); len(paths) > 0 {
			meta["labels"] = v
		}
	}
}

// redactRest takes a snapshot and puts its values outside the manifests through the redactor, in place
// each finding's message goes through redact.Message, then the rest, the manifests left out, through redact.Values and back into the snapshot
func redactRest(s *snapshotv1alpha1.Snapshot) error {
	// invoking redactMessages for the snapshot's own findings and each resource's, its defined below
	redactMessages(s.Findings)
	for _, r := range s.GetResources() {
		redactMessages(r.Findings)
	}
	// each manifest is left out by clearing it and putting it back after, so its not judged again as a plain value
	manifests := make([]string, len(s.GetResources()))
	for i, r := range s.GetResources() {
		manifests[i], r.ManifestJson = r.GetManifestJson(), ""
	}
	defer func() {
		for i, r := range s.GetResources() {
			r.ManifestJson = manifests[i]
		}
	}()
	j, err := protojson.Marshal(s)
	if err != nil {
		return errors.New("doesn't encode as JSON, so it isn't shown (content left out of this error, as it may hold secrets)")
	}
	var v any
	if err := json.Unmarshal(j, &v); err != nil {
		return errors.New("doesn't encode as JSON, so it isn't shown (content left out of this error, as it may hold secrets)")
	}
	// invoking redact.Values, its defined in pkg/redact/embedded.go, nothing found means nothing to write back
	v, paths := redact.Values(v)
	if len(paths) == 0 {
		return nil
	}
	back, err := json.Marshal(v)
	if err != nil {
		return errors.New("can't be encoded again after its values were redacted, so it isn't shown")
	}
	out := &snapshotv1alpha1.Snapshot{}
	// checking if it decodes as a snapshot again, a placeholder where a number was wouldnt, so its refused rather than shown
	if err := protojson.Unmarshal(back, out); err != nil {
		return errors.New("can't be decoded again after its values were redacted, so it isn't shown")
	}
	// the redacted copy holds no manifests, so each resource keeps its own manifest, put back by the defer above
	if len(out.GetResources()) != len(s.GetResources()) {
		return errors.New("can't be decoded again after its values were redacted, so it isn't shown")
	}
	for i, r := range out.GetResources() {
		r.Sha256 = s.Resources[i].GetSha256()
	}
	// replacing what s holds with the redacted copy, the defer above then puts each manifest back on the copy's resources
	proto.Reset(s)
	proto.Merge(s, out)
	return nil
}

// redactMessages takes findings and puts each message through redact.Message, in place, its defined in pkg/redact/message.go
// an older version wrote an error from a cluster into a finding as it came, and the error can quote a credential
func redactMessages(fs []*snapshotv1alpha1.Finding) {
	for _, f := range fs {
		f.Message = redact.Message(f.GetMessage())
	}
}

// marshalPlain takes a value and encodes it as json.Marshal does but without HTML escaping, as the snapshot writes manifests
func marshalPlain(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
