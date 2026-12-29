// Package exportset tells which of a snapshot's objects export writes, and the manifest it writes for each one
// export and the agent's change check both use it, so the objects a snapshot is sent for are the ones export would write

package exportset

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/lifecycle"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the label and annotations `helm install` and `helm upgrade` check before they take over an object that exists already
// normalize removes them from the snapshot, so a drift comparison doesnt show them, the export writes them back
const (
	HelmManagedBy        = "app.kubernetes.io/managed-by"
	HelmReleaseName      = "meta.helm.sh/release-name"
	HelmReleaseNamespace = "meta.helm.sh/release-namespace"
)

// FluxHelmName is the label helm-controller puts on what a HelmRelease installs, the classifier keeps it as evidence
const FluxHelmName = "helm.toolkit.fluxcd.io/name"

// AWSAuthNodeRolesDropped is the code normalize.AWSAuthNodeRolesDropped in pkg/normalize/awsauth.go puts on an aws-auth whose node role mappings it left out
const AWSAuthNodeRolesDropped = "AWS_AUTH_NODE_ROLES_DROPPED"

// NotWritten tells if the export leaves r out though the snapshot has it, thats the platform's own objects, finished Jobs, objects being deleted and an aws-auth left empty
// invoking Platform, RanOnce and EmptyAWSAuth (defined below) and lifecycle.Deleting (defined in pkg/lifecycle/lifecycle.go) to tell
func NotWritten(r *snapshotv1alpha1.Resource) bool {
	return Platform(r) || RanOnce(r) || lifecycle.Deleting(r) || EmptyAWSAuth(r)
}

// Platform tells if the platform manages r (e.g. eks), then a new cluster gets its own copy and the export leaves it out
func Platform(r *snapshotv1alpha1.Resource) bool {
	return r.GetProvenance().GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM
}

// RanOnce tells if r is a finished Job (lifecycle.RanOnce), the snapshot keeps it as a record of what ran
// the export leaves it out since applying it would run it again, and RESTORE.md lists it
func RanOnce(r *snapshotv1alpha1.Resource) bool {
	return hasFinding(r, lifecycle.RanOnce)
}

// EmptyAWSAuth tells if r is kube-system's aws-auth with nothing left once normalize left out its node role mappings, no data at all
// applied, it would map nothing and only take the new cluster's aws-auth over, so the export leaves it out and RESTORE.md names the roles
func EmptyAWSAuth(r *snapshotv1alpha1.Resource) bool {
	if r.GetApiVersion() != "v1" || r.GetKind() != "ConfigMap" || r.GetNamespace() != "kube-system" || r.GetName() != "aws-auth" || !hasFinding(r, AWSAuthNodeRolesDropped) {
		return false
	}
	var m struct {
		Data       map[string]any `json:"data"`
		BinaryData map[string]any `json:"binaryData"`
	}
	// checking if the manifest reads, if not its written as any other
	if json.Unmarshal([]byte(r.GetManifestJson()), &m) != nil {
		return false
	}
	return len(m.Data) == 0 && len(m.BinaryData) == 0
}

// hasFinding tells if r has a finding with the code
func hasFinding(r *snapshotv1alpha1.Resource, code string) bool {
	return slices.ContainsFunc(r.GetFindings(), func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == code })
}

// Kept gives back the objects of s the export writes, sorted by api version, kind, namespace and name, so the order the capture read them in doesnt matter
func Kept(s *snapshotv1alpha1.Snapshot) []*snapshotv1alpha1.Resource {
	// invoking NotWritten to leave out what the export leaves out, its defined above
	kept := slices.DeleteFunc(slices.Clone(s.GetResources()), NotWritten)
	slices.SortFunc(kept, func(a, b *snapshotv1alpha1.Resource) int {
		return cmp.Or(cmp.Compare(a.GetApiVersion(), b.GetApiVersion()), cmp.Compare(a.GetKind(), b.GetKind()),
			cmp.Compare(a.GetNamespace(), b.GetNamespace()), cmp.Compare(a.GetName(), b.GetName()))
	})
	return kept
}

// Manifest takes r and gives back the json manifest the export writes for it, with Helm's ownership metadata when a Helm release installed it, by hand or through a Flux HelmRelease
// without it, objects applied before their release is installed make `helm install` or helm-controller fail with invalid ownership metadata
// a low-confidence guess at Helm gets nothing
// fluxReleases holds the Helm release of each Flux HelmRelease in the snapshot, from FluxReleases below
func Manifest(r *snapshotv1alpha1.Resource, fluxReleases map[string]string) ([]byte, error) {
	// invoking HelmRelease for the release that installed r by hand, its defined below
	rel := HelmRelease(r)
	// checking if no Helm release installed r by hand, if so it may be a Flux HelmRelease's, fluxRelease is defined below
	if rel == "" {
		rel = fluxRelease(r, fluxReleases)
	}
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
	setMeta("labels", HelmManagedBy, "Helm")
	setMeta("annotations", HelmReleaseName, name)
	setMeta("annotations", HelmReleaseNamespace, ns)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// leaving <, > and & as they are, the yaml step would turn them back anyway
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b.Bytes()), nil
}

// HelmRelease gives back "<namespace>/<release>" of the Helm release that installed r by hand, or "" when helm didnt or only a low-confidence label says so
func HelmRelease(r *snapshotv1alpha1.Resource) string {
	p := r.GetProvenance()
	// checking if helm didnt install it, or only the low-confidence label says so
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_HELM || p.GetEvidence()["confidence"] == "low" {
		return ""
	}
	return p.GetManager()
}

// fluxRelease gives back "<namespace>/<release>" of the Helm release a Flux HelmRelease installed r as, or "" when no HelmRelease did
// helm-controller writes the release annotations through the Helm SDK, and the classifier keeps them as evidence, see pkg/provenance/provenance.go
// snapshots from before that have only the HelmRelease's name, so its release comes from the HelmRelease in the snapshot, when its there
func fluxRelease(r *snapshotv1alpha1.Resource, fluxReleases map[string]string) string {
	p := r.GetProvenance()
	// checking if a Flux HelmRelease applied r, its evidence names the HelmRelease, a Kustomization's names none
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_FLUX || p.GetEvidence()[FluxHelmName] == "" {
		return ""
	}
	// checking if the evidence has the release annotations, if so theyre what Helm checks, the object's namespace stands in for a missing release namespace, as in the classifier
	if name := p.GetEvidence()[HelmReleaseName]; name != "" {
		ns := p.GetEvidence()[HelmReleaseNamespace]
		if ns == "" {
			ns = r.Namespace
		}
		return ns + "/" + name
	}
	return fluxReleases[p.GetManager()]
}

// FluxReleases maps each Flux HelmRelease in resources, as "<namespace>/<name>", to "<namespace>/<release>" of the Helm release it installs
// as helm-controller works them out, in fluxcd/helm-controller api/v2/helmrelease_types.go and internal/action/install.go
// the release name is spec.releaseName, else "<spec.targetNamespace>-<name>" when a target namespace is set, else the HelmRelease's name, shortened by fluxShortName
// the release namespace is spec.targetNamespace, else the HelmRelease's namespace
// spec.storageNamespace only says where Helm keeps its release records, the annotations dont name it
func FluxReleases(resources []*snapshotv1alpha1.Resource) map[string]string {
	out := map[string]string{}
	// going through the resources for Flux HelmReleases
	for _, r := range resources {
		// invoking kube.Group for the api group and checking if its a HelmRelease, its defined in internal/kube/kube.go
		if kube.Group(r.ApiVersion) != "helm.toolkit.fluxcd.io" || r.Kind != "HelmRelease" {
			continue
		}
		var m map[string]any
		// checking if the manifest cant be read, if so its release isnt known and its objects get no Helm metadata
		if err := json.Unmarshal([]byte(r.ManifestJson), &m); err != nil {
			continue
		}
		target, _, _ := unstructured.NestedString(m, "spec", "targetNamespace")
		name, _, _ := unstructured.NestedString(m, "spec", "releaseName")
		// checking if no release name is set, if so its made from the target namespace and the HelmRelease's name
		if name == "" {
			name = r.Name
			if target != "" {
				name = target + "-" + r.Name
			}
		}
		// checking if no target namespace is set, if so the release is in the HelmRelease's own namespace
		if target == "" {
			target = r.Namespace
		}
		// invoking fluxShortName to keep the name within Helm's limit, its defined below
		out[r.Namespace+"/"+r.Name] = target + "/" + fluxShortName(name)
	}
	return out
}

// fluxShortName shortens a release name past Helm's 53 characters as helm-controller does, in its internal/release/name.go
// the first 40 characters, a dash and the first 12 hex digits of the name's sha256
func fluxShortName(name string) string {
	// checking if the name fits, if so its kept
	if len(name) <= 53 {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return name[:40] + "-" + hex.EncodeToString(sum[:])[:12]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
