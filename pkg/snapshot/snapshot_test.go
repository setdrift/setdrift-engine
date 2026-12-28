// tests building snapshots, the guards against partial objects and unredacted Secrets, and reading them back

package snapshot

import (
	"encoding/base64"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// obj takes a type, namespace and name and builds an Object of that kind for the tests
func obj(apiVersion, kind, ns, name string) *resource.Object {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace(ns)
	u.SetName(name)
	return resource.New(u)
}

// check that resources come out sorted, core group first, a duplicate is dropped with a finding, and the caller's findings are left alone
func TestBuild(t *testing.T) {
	// a findings slice with spare room, so an append inside Build would show in its backing array
	findings := make([]*snapshotv1alpha1.Finding, 0, 4)
	// objects out of order, with a duplicate ConfigMap and the same kind at another version
	objs := []*resource.Object{
		obj("v1", "Service", "b", "web"),
		obj("apps/v1", "Deployment", "a", "web"),
		obj("v1", "ConfigMap", "a", "x"),
		obj("v1", "ConfigMap", "a", "x"), // duplicate
		obj("v1beta1", "ConfigMap", "a", "y"),
	}
	// invoking Build with the caller's findings, its defined in snapshot.go
	s, err := Build(Meta{Findings: findings}, objs)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	// listing each resource as kind, namespace and name
	for _, r := range s.Resources {
		got = append(got, r.Kind+"/"+r.Namespace+"/"+r.Name)
	}
	want := []string{"ConfigMap/a/x", "ConfigMap/a/y", "Service/b/web", "Deployment/a/web"}
	// checking if the duplicate was dropped
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// going through the resources to check each is in its sorted place
	for i := range want {
		// checking if this one is out of order
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v (core group first, then group, kind, namespace, name)", got, want)
		}
	}
	// checking if the duplicate gave the one DUPLICATE_RESOURCE finding
	if len(s.Findings) != 1 || s.Findings[0].Code != "DUPLICATE_RESOURCE" {
		t.Errorf("findings %v", s.Findings)
	}
	// checking if Build appended into the caller's slice
	if findings[:1][0] != nil {
		t.Error("Build wrote into the caller's Findings backing array")
	}
}

// check that a metadata-only object cant reach a snapshot
func TestBuildRejectsPartial(t *testing.T) {
	o := obj("v1", "Pod", "a", "p")
	o.Partial = true
	// invoking Build and checking if it took the partial object, its defined in snapshot.go
	if _, err := Build(Meta{}, []*resource.Object{o}); err == nil {
		t.Error("metadata-only object accepted")
	}
}

// check that a Secret value that isnt a placeholder is refused, even with a redaction record, while placeholders and custom kinds named Secret pass
func TestBuildRejectsUnredactedSecret(t *testing.T) {
	o := obj("v1", "Secret", "a", "db")
	o.Object["data"] = map[string]any{"password": "aHVudGVyMg==", "user": "YWRtaW4="}
	o.Redactions = []*snapshotv1alpha1.Redaction{{Path: "data.user"}}
	// both keys are refused, password lacks a record and user is a real value, the sorted check names password first
	if _, err := Build(Meta{}, []*resource.Object{o}); err == nil || !strings.Contains(err.Error(), "data.password") {
		t.Errorf("unredacted value accepted: %v", err)
	}
	// a redaction record for every key isnt enough, the values are still real
	o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{Path: "data.password"})
	if _, err := Build(Meta{}, []*resource.Object{o}); err == nil {
		t.Error("Secret with redaction records but its real values accepted")
	}
	// stringData is checked too, unencoded
	p := obj("v1", "Secret", "a", "plain")
	p.Object["stringData"] = map[string]any{"token": "s3cr3t"}
	p.Redactions = []*snapshotv1alpha1.Redaction{{Path: "stringData.token"}}
	if _, err := Build(Meta{}, []*resource.Object{p}); err == nil {
		t.Error("stringData with its real value accepted")
	}
	// the placeholders themselves pass
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	o.Object["data"] = map[string]any{"password": enc(redact.Placeholder), "user": enc(redact.Placeholder)}
	p.Object["stringData"] = map[string]any{"token": redact.Placeholder}
	pull := obj("v1", "Secret", "a", "pull")
	pull.Object["data"] = map[string]any{".dockerconfigjson": enc(redact.DockerConfigJSONPlaceholder), ".dockercfg": enc(redact.DockerCfgPlaceholder)}
	pull.Redactions = []*snapshotv1alpha1.Redaction{{Path: "data..dockerconfigjson"}, {Path: "data..dockercfg"}}
	if _, err := Build(Meta{}, []*resource.Object{o, p, pull}); err != nil {
		t.Errorf("redacted Secrets refused: %v", err)
	}
	// not a core Secret, thats the embedded-secret redactor's business, not a guard here
	cr := obj("example.com/v1", "Secret", "a", "x")
	cr.Object["data"] = map[string]any{"k": "v"}
	if _, err := Build(Meta{}, []*resource.Object{cr}); err != nil {
		t.Errorf("custom kind refused: %v", err)
	}
}

// check that Unmarshal refuses another schema version, no version, empty input and YAML, and takes the current version
func TestUnmarshalChecksSchema(t *testing.T) {
	// going through a snapshot of another version and one with no version
	for name, in := range map[string]*snapshotv1alpha1.Snapshot{
		"other version": {SchemaVersion: "setdrift.snapshot.v2"},
		"no version":    {Id: "x"},
	} {
		// invoking Marshal to encode it, its defined in snapshot.go
		b, err := Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		// invoking Unmarshal and checking if it took the snapshot, its defined in snapshot.go
		if _, err := Unmarshal(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// checking if empty input is taken
	if _, err := Unmarshal(nil); err == nil {
		t.Error("empty input accepted")
	}
	// checking if YAML is taken
	if _, err := Unmarshal([]byte("apiVersion: v1\n")); err == nil {
		t.Error("YAML accepted")
	}
	// a snapshot of the current version must decode
	b, _ := Marshal(&snapshotv1alpha1.Snapshot{SchemaVersion: SchemaVersion})
	// checking if the current version is refused
	if _, err := Unmarshal(b); err != nil {
		t.Errorf("current version refused: %v", err)
	}
}

// check that neither the manifest nor the inspect JSON escapes &, < and >
func TestNoHTMLEscaping(t *testing.T) {
	o := obj("v1", "ConfigMap", "a", "x")
	// a value with &, < and >, which JSON would escape by default
	o.Object["data"] = map[string]any{"cmd": "a && b <c>"}
	s, err := Build(Meta{}, []*resource.Object{o})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the manifest escaped the value
	if m := s.Resources[0].ManifestJson; !strings.Contains(m, "a && b <c>") {
		t.Errorf("manifest escaped: %s", m)
	}
	// invoking MarshalInspectJSON to render the inspect JSON, its defined in snapshot.go
	js, err := MarshalInspectJSON(s)
	if err != nil {
		t.Fatal(err)
	}
	// checking if the inspect JSON escaped the value
	if !strings.Contains(string(js), "a && b <c>") {
		t.Errorf("inspect JSON escaped: %s", js)
	}
}

// check that the JSON export writes beside each .pb reads back as the same snapshot, protobuf goes through Parse too, and JSON that isnt a snapshot is refused
func TestParseJSONRoundTrip(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{SchemaVersion: SchemaVersion, Id: "x",
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "a",
			ManifestJson: `{"apiVersion":"v1","data":{"k":"v <&>"},"kind":"ConfigMap"}`}}}
	// invoking MarshalInspectJSON to write the JSON that export puts beside each .pb, its defined in snapshot.go
	js, err := MarshalInspectJSON(s)
	if err != nil {
		t.Fatal(err)
	}
	// invoking Parse to read it back, its defined in snapshot.go
	back, err := Parse(js)
	if err != nil {
		t.Fatal(err)
	}
	// checking if the snapshot read back differs
	if !proto.Equal(s, back) {
		t.Errorf("round trip:\n got %v\nwant %v", back, s)
	}
	// encoding the same snapshot as protobuf
	pb, _ := Marshal(s)
	// checking if protobuf goes through Parse to the same snapshot
	if fromPB, err := Parse(pb); err != nil || !proto.Equal(s, fromPB) {
		t.Errorf("protobuf through Parse: %v", err)
	}
	// checking if JSON that isnt a snapshot is taken
	if _, err := Parse([]byte(`{"hello": 1}`)); err == nil {
		t.Error("JSON that is no snapshot parsed")
	}
}

// check that snapshot JSON that doesnt decode is refused without its content, since protojson's message quotes the token it stopped at
func TestParseErrorHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	for _, in := range []string{
		`{"cluster":"` + v + `"}`,
		`{"capturedAt":"` + v + `"}`,
		`{"` + v + `":1}`,
		`{"schemaVersion":"` + v + `"}`,
	} {
		// invoking Parse, its defined in snapshot.go
		_, err := Parse([]byte(in))
		if err == nil || strings.Contains(err.Error(), v[4:12]) {
			t.Errorf("%s: got %v, want it refused without its content", in, err)
		}
	}
}

// check that a schema version this setdrift doesnt read is named, so the user knows to upgrade
func TestParseNamesNewerSchema(t *testing.T) {
	for _, v := range []string{"setdrift.snapshot.v1alpha3", "setdrift.snapshot.v2"} {
		// invoking Parse, its defined in snapshot.go
		_, err := Parse([]byte(`{"schemaVersion":"` + v + `"}`))
		if err == nil || !strings.Contains(err.Error(), v) {
			t.Errorf("%s: got %v, want it named", v, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
