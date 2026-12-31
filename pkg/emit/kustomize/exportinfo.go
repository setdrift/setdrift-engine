// records which cluster an export came from in .setdrift-export, so setdrift verify can tell if its checking the same cluster

package kustomize

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/netpolicy"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ExportInfoFile records which cluster an export came from, at the cluster directory's root, for setdrift verify
// it has no .yaml extension, so kubectl apply -R, argo cd and flux, which read .yaml, .yml and .json, skip it
const ExportInfoFile = ".setdrift-export"

// ExportInfo is what ExportInfoFile holds, the source cluster of an export and when it was taken
type ExportInfo struct {
	// Cluster is the name the export was written under
	Cluster string `json:"cluster"`
	// ProviderID is the cloud provider's id for the cluster, e.g. the eks arn, if known
	ProviderID string `json:"providerId,omitempty"`
	// KubeSystemUID is the kube-system Namespace's uid, every cluster has one, fixed for the cluster's life, so it tells clusters apart even when they share a name
	// its empty when the export didnt read it (e.g. with -n)
	KubeSystemUID string `json:"kubeSystemUID,omitempty"`
	// KubernetesVersion is the source cluster's kubernetes version
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	// ExportedAt is when the snapshot was taken, in rfc 3339
	ExportedAt string `json:"exportedAt,omitempty"`
	// Snapshot is the name of the snapshot file the export wrote to the export's snapshots/, empty when it went elsewhere, there was none, or the export is from an earlier version
	// translate and diff read that file, so they never take another cluster's snapshot taken in the same second
	Snapshot string `json:"snapshot,omitempty"`
	// SnapshotID is the id of the snapshot the export was written from, ExportSnapshot checks the file it reads holds that one
	SnapshotID string `json:"snapshotId,omitempty"`
	// PlatformDir is the platform set, e.g. platform/aws/eks, empty when the platform was not identified
	PlatformDir string `json:"platformDir,omitempty"`
	// SetDriftVersion is the setdrift version that took the snapshot
	SetDriftVersion string `json:"setdriftVersion,omitempty"`
	// Region is the aws region, when known
	Region string `json:"region,omitempty"`
	// NetworkPolicy is the engine that enforced NetworkPolicies on the source, like Calico, or none, empty when the export couldnt tell (it didnt read kube-system, or its from an earlier version)
	NetworkPolicy string `json:"networkPolicy,omitempty"`
	// NetworkPolicyVersions is each engine's version on the source, keyed by engine, like Calico: v3.31.4, empty for one whose version couldnt be read
	// an export from an earlier version doesnt have it, and its engines read as version unknown
	NetworkPolicyVersions map[string]string `json:"networkPolicyVersions,omitempty"`
	// NetworkPolicySettings is each engine's settings the policy table reads on the source, keyed by engine and then key, like Cilium's enable-k8s-cluster-network-policy
	// an engine whose ConfigMap the export didnt hold is missing, and reads as unknown
	NetworkPolicySettings map[string]map[string]string `json:"networkPolicySettings,omitempty"`
	// MovedSecrets are the Secrets the export made from workloads' redacted values, as namespace/name, so verify tells them from a Secret of the cluster's own with the same name
	// its always written, as [] when nothing moved, so verify tells an export that moved nothing from one from an earlier version, which doesnt have it, and explains no difference by a moved value
	MovedSecrets []string `json:"movedSecrets"`
	// CloudRead says the export read what the cloud holds about the cluster (export --cloud), false for an export without it or from an earlier version
	CloudRead bool `json:"cloudRead,omitempty"`
	// AWSAuthLeftOut says the export left out kube-system's aws-auth, as it held only the source cluster's node role mappings, see EmptyAWSAuth in kustomize.go
	// verify reads it to say why the kustomization builds nothing when aws-auth was all there was
	AWSAuthLeftOut bool `json:"awsAuthLeftOut,omitempty"`
	// AWSAuthNodeRoleARNs are the full ARNs of the node roles whose mappings the export left out of kube-system's aws-auth, sorted, whether or not it left aws-auth out too
	// ARNs and not names, as a staging cluster built by the same Terraform as prod has the same role names in another account
	// verify explains aws-auth differing from the cluster only when the cluster maps exactly these, an export from an earlier version doesnt have it, and the difference stays unexplained
	AWSAuthNodeRoleARNs []string `json:"awsAuthNodeRoleARNs,omitempty"`
}

// exportInfoHeader goes at the top of ExportInfoFile, so a person opening it knows what its for
const exportInfoHeader = "# Written by setdrift export and read by setdrift verify: the cluster this\n" +
	"# export came from. Not a Kubernetes manifest.\n"

// exportInfo builds the ExportInfo for s
func exportInfo(s *snapshotv1alpha1.Snapshot) ExportInfo {
	info := ExportInfo{
		Cluster:           s.GetCluster().GetName(),
		ProviderID:        s.GetCluster().GetProviderId(),
		KubernetesVersion: s.GetCluster().GetKubernetesVersion(),
		SetDriftVersion:   s.GetProducer().GetVersion(),
		SnapshotID:        s.GetId(),
		// an empty list rather than nil, so its written as [] and not left as null
		MovedSecrets: []string{},
	}
	// checking if the snapshot recorded when it was taken, if so its kept in utc
	if t := s.GetCapturedAt(); t != nil {
		info.ExportedAt = t.AsTime().UTC().Format(time.RFC3339)
	}
	// invoking exportPlatform for the platform set's directory, its defined in platformset.go
	_, info.PlatformDir = exportPlatform(s)
	// invoking sourceNetworkPolicy to tell if the source enforced NetworkPolicies, and with which versions, its defined below
	info.NetworkPolicy, info.NetworkPolicyVersions, info.NetworkPolicySettings = sourceNetworkPolicy(s)
	// checking if the inventory holds a cloud's part, if so export read the cloud
	inv := s.GetInventory()
	info.CloudRead = inv.GetAws() != nil || inv.GetAzure() != nil || inv.GetGcp() != nil
	// going through the resources to find the kube-system Namespace
	for _, r := range s.GetResources() {
		// checking if this is the kube-system Namespace, if so its uid is kept
		if r.ApiVersion == "v1" && r.Kind == "Namespace" && r.Name == "kube-system" {
			info.KubeSystemUID = r.SourceUid
		}
		// invoking MadeByExport and checking if the export made this Secret from a workload's values, if so its recorded, its defined in movesecrets.go
		if MadeByExport(r) {
			info.MovedSecrets = append(info.MovedSecrets, r.Namespace+"/"+r.Name)
		}
		// invoking EmptyAWSAuth and checking if the export leaves aws-auth out, its defined in kustomize.go
		if EmptyAWSAuth(r) {
			info.AWSAuthLeftOut = true
		}
		// invoking awsAuthNodeRoleARNs for the ARNs of the node roles the export left out of aws-auth, its defined below
		if arns := awsAuthNodeRoleARNs(r); arns != nil {
			info.AWSAuthNodeRoleARNs = arns
		}
	}
	return info
}

// awsAuthNodeRoleARNs takes a resource and, when its kube-system's aws-auth, gives back the full ARNs of the node roles the export left out of it, sorted, nil otherwise
// a mapping left out without an IAM role's ARN has none, and a snapshot from an earlier version gives none
func awsAuthNodeRoleARNs(r *snapshotv1alpha1.Resource) []string {
	if r.GetApiVersion() != "v1" || r.GetKind() != "ConfigMap" || r.GetNamespace() != "kube-system" || r.GetName() != "aws-auth" {
		return nil
	}
	// going through its findings for the one with the roles left out
	for _, f := range r.GetFindings() {
		// checking if its that finding and has an ARN, if so theyre given back sorted
		if f.GetCode() == awsAuthNodeRolesDropped && len(f.GetArns()) > 0 {
			return slices.Compact(slices.Sorted(slices.Values(f.GetArns())))
		}
	}
	return nil
}

// sourceNetworkPolicy reads the source's system DaemonSets, the VPC CNI's ConfigMap and the engines' settings ConfigMaps from the snapshot, for netpolicy.Detect, netpolicy.Versions and netpolicy.Settings
// its unknown, with no versions or settings, when the snapshot holds no object from kube-system, as with export -n
func sourceNetworkPolicy(s *snapshotv1alpha1.Snapshot) (string, map[string]string, map[string]map[string]string) {
	var objs []*unstructured.Unstructured
	readSystem := false
	// going through the resources for the system DaemonSets and the VPC CNI's ConfigMap
	for _, r := range s.GetResources() {
		// checking if its in kube-system, if so kube-system was read
		if r.Namespace == "kube-system" {
			readSystem = true
		}
		// checking if its outside the system namespaces netpolicy reads, or neither a DaemonSet nor the VPC CNI's ConfigMap, if so its skipped
		if !slices.Contains(netpolicy.Namespaces(), r.Namespace) || (r.Kind != "DaemonSet" && !(r.Kind == "ConfigMap" && (r.Name == netpolicy.VPCCNIConfigMap || netpolicy.IsSettingsConfigMap(r.Name)))) {
			continue
		}
		var m map[string]any
		// checking if the manifest parses, one that doesnt is passed over
		if json.Unmarshal([]byte(r.ManifestJson), &m) != nil {
			continue
		}
		objs = append(objs, &unstructured.Unstructured{Object: m})
	}
	// checking if kube-system wasnt read, if so the engine cant be told
	if !readSystem {
		return netpolicy.Unknown, nil, nil
	}
	// invoking netpolicy.Detect to name the engine and netpolicy.Versions for their versions, theyre defined in pkg/netpolicy/netpolicy.go
	versions, _ := netpolicy.Versions(objs, s.GetCluster().GetKubernetesVersion())
	// checking if no engine has a version to record, if so the field is left out
	if len(versions) == 0 {
		versions = nil
	}
	settings := netpolicy.Settings(objs)
	// checking if no engine has settings to record, if so the field is left out
	if len(settings) == 0 {
		settings = nil
	}
	return netpolicy.Detect(objs), versions, settings
}

// writeExportInfo writes ExportInfoFile into the export's directory, with the name of the snapshot file in the export's snapshots/, empty for none
func writeExportInfo(out *outDir, s *snapshotv1alpha1.Snapshot, snapshotFile string) error {
	// invoking exportInfo to build what goes in the file, its defined above
	info := exportInfo(s)
	info.Snapshot = snapshotFile
	// invoking regionOf and checking if the snapshot shows the aws region, if so its kept, its defined in externalsecrets.go
	if r, ok := regionOf(s); ok {
		info.Region = r
	}
	b, err := yaml.Marshal(info)
	if err != nil {
		return err
	}
	// invoking out.writeObject to write the header and the yaml as they are, its defined in kustomize.go
	// verify and translate read it back, and it holds no object's keys, so a hider would only rewrite an id that matched one, like the kube-system uid the salt is made from
	return out.writeObject(ExportInfoFile, append([]byte(exportInfoHeader), b...))
}

// ReadExportInfo reads ExportInfoFile from a cluster's directory, for setdrift verify
// it gives back nil and no error when theres none, as in an export from an earlier version
func ReadExportInfo(root string) (*ExportInfo, error) {
	// reading the file from the cluster's directory
	b, err := os.ReadFile(filepath.Join(root, ExportInfoFile)) //#nosec G304 -- the export directory the user named
	// checking if the file doesnt exist, if so theres no info rather than an error
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var info ExportInfo
	// decoding the file, a broken one is a terminal error naming the file
	// invoking redact.ParseError so yaml's message never quotes the file, its defined in pkg/redact/parse.go
	if err := yaml.Unmarshal(b, &info); err != nil {
		return nil, fmt.Errorf("%s: %w", ExportInfoFile, redact.ParseError(err))
	}
	return &info, nil
}

// SnapshotsDir is the folder in an export's root where export writes its snapshots by default
const SnapshotsDir = "snapshots"

// ExportSnapshot takes an export's root and its info, and finds the snapshot the export was written from in its snapshots/, giving back its path and the snapshot
// it reads the file the info names, and checks it holds the snapshot id the info records
// for an export from before the name was recorded, it reads each snapshot named for when the export was taken and keeps the one of the export's cluster, so another cluster's snapshot taken in the same second is never taken for it
// it gives back an empty path and nil when theres none, as export --no-snapshot leaves out, or it cant tell which one
func ExportSnapshot(root string, info *ExportInfo) (string, *snapshotv1alpha1.Snapshot) {
	// checking if theres no info, if so the snapshot cant be found
	if info == nil {
		return "", nil
	}
	dir := filepath.Join(root, SnapshotsDir)
	// checking if the info names the file, if so its that one or none
	if info.Snapshot != "" {
		path := filepath.Join(dir, filepath.Base(info.Snapshot))
		// invoking readSnapshotFile to read it, its defined below
		s := readSnapshotFile(path)
		// checking if it holds another snapshot than the one recorded, if so its not this export's
		if s == nil || (info.SnapshotID != "" && s.GetId() != info.SnapshotID) {
			return "", nil
		}
		return path, s
	}
	// checking if the export recorded when it was taken, an earlier export's snapshot is named by it
	at, err := time.Parse(time.RFC3339, info.ExportedAt)
	if err != nil {
		return "", nil
	}
	// the error is dropped, filepath.Glob only fails on a malformed pattern and this one is fixed
	m, _ := filepath.Glob(filepath.Join(dir, at.UTC().Format("2006-01-02T150405Z")+"-*.pb"))
	var path string
	var found *snapshotv1alpha1.Snapshot
	// going through each snapshot taken in that second, keeping the export cluster's
	for _, p := range m {
		s := readSnapshotFile(p)
		// checking if its another cluster's, or another snapshot than the one recorded, if so its skipped
		if s == nil || s.GetCluster().GetName() != info.Cluster || (info.SnapshotID != "" && s.GetId() != info.SnapshotID) {
			continue
		}
		// checking if one was found already, if so two of the same cluster were taken in that second and its unclear which, so neither is taken
		if found != nil {
			return "", nil
		}
		path, found = p, s
	}
	return path, found
}

// readSnapshotFile reads and parses the snapshot at path, nil when its missing, not a regular file, or not a snapshot
func readSnapshotFile(path string) *snapshotv1alpha1.Snapshot {
	// checking if its a regular file, a link could point outside the export
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	raw, err := os.ReadFile(path) //#nosec G304 -- the export's own snapshot, a regular file in its snapshots/
	if err != nil {
		return nil
	}
	// invoking snapshot.Parse to decode it, its defined in pkg/snapshot/snapshot.go
	s, err := snapshot.Parse(raw)
	if err != nil {
		return nil
	}
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
