// Package targetprofile reads a target profile, the file that says what a translation's target cluster is, what each source value becomes on it, and the exceptions for single objects
// its a file in the user's repository, never read from a cluster, and Kubernetes-shaped so it can become a custom resource later with no format change
// a profile is checked strictly on load, an unknown key, a value the target platform cant have or a secret value refuses it, so a translation never runs on a profile it misread
package targetprofile

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/safefile"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// the profile's apiVersion and kind, the only ones this version reads
const (
	APIVersion = "setdrift.io/v1alpha1"
	Kind       = "TargetProfile"
)

// the map values with a meaning of their own
const (
	// Keep copies the source value to the target unchanged
	Keep = "keep"
	// TargetValue is the target's own value, like the registry target.registry names
	TargetValue = "target"
	// None says the ServiceAccount uses no cloud identity on the target
	None = "none"
)

// FileName is the name the profile is copied under into every translation, beside translation.yaml, which records its hash
const FileName = "target-profile.yaml"

// Profile is a target profile as read from its file
type Profile struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	// Target is what the target cluster is, the same whichever cluster the translation comes from
	Target Target `json:"target"`
	// Map is what each source value becomes on the target, written for one source
	Map Map `json:"map,omitempty"`
	// Objects are the exceptions for single objects, keyed by Kind/namespace/name, or Kind/name for a cluster-scoped one
	Objects map[string]Object `json:"objects,omitempty"`
	// Raw is the file as read and Hash its sha256, so a translation records exactly which profile it was made with
	Raw  []byte `json:"-"`
	Hash string `json:"-"`
	// Path is where it was read from, for the messages
	Path string `json:"-"`
}

// Metadata names the profile
type Metadata struct {
	Name string `json:"name"`
}

// Target is the target cluster, its keys are the capability map's own so nothing is named twice
type Target struct {
	// Platform is the target's platform, like eks, or an alias the capability map gives it, like aws
	Platform string `json:"platform"`
	// Variant is the kind of cluster, like auto-mode, empty for the platform's first
	Variant string `json:"variant,omitempty"`
	// Region and Account are where the target cluster runs, the account is an AWS account, a GCP project or an Azure subscription
	Region  string `json:"region,omitempty"`
	Account string `json:"account,omitempty"`
	// Storage is the class for each of the capability map's storage tiers, like general-ssd
	Storage map[string]StorageTier `json:"storage,omitempty"`
	// NoDefaultClass says the target cluster has no default StorageClass, so a translation may write one for claims that name no class
	NoDefaultClass bool `json:"noDefaultClass,omitempty"`
	// LoadBalancerClass is the class the target's load balancer Services get, NoLoadBalancerClass for none, empty for its variant's
	LoadBalancerClass string `json:"loadBalancerClass,omitempty"`
	// Ingress names the target's ingress classes
	Ingress *Ingress `json:"ingress,omitempty"`
	// Registry is the host, and path if any, of the target's image registry
	Registry string `json:"registry,omitempty"`
	// Network says what the target's pod and Service ranges are, nil to decide in translate-decisions.yaml
	Network *Network `json:"network,omitempty"`
	// Zones are the availability zones the target's nodes run in, like 1, 2 and 3 on AKS, empty when they aren't in zones or that isn't known
	// a disk type that attaches only to VMs in a zone, like Azure's Premium SSD v2, is written only when it names some
	Zones []string `json:"zones,omitempty"`
}

// NoLoadBalancerClass is the target's load balancer class when its Services get none, served by the controller that takes a Service without one
const NoLoadBalancerClass = "none"

// the choices for the target's ranges
const (
	// KeepRanges creates the target with the source's pod and Service ranges, so the addresses written out in config stay right
	KeepRanges = "keep"
	// AssignRanges lets the target choose its own, its defaults
	AssignRanges = "assign"
)

// Network is the target's pod and Service ranges, keep or assign, or a range of its own for either
type Network struct {
	// Ranges is keep or assign
	Ranges string `json:"ranges,omitempty"`
	// Pods and Services are ranges of their own, which come before Ranges
	Pods     string `json:"pods,omitempty"`
	Services string `json:"services,omitempty"`
}

// StorageTier is the class the target uses for one storage tier
type StorageTier struct {
	// Class is the StorageClass's name on the target
	Class string `json:"class"`
	// Default makes it the class for a claim that names none
	Default bool `json:"default,omitempty"`
	// Required stops the translation when a map or object entry disagrees, instead of letting the more specific one win
	Required bool `json:"required,omitempty"`
}

// Ingress is the target's ingress classes, the capability map's ingress keys
type Ingress struct {
	// ClassName is the class for an Ingress with no exposure of its own, InternalClass and ExternalClass the classes by exposure
	ClassName     string `json:"className,omitempty"`
	InternalClass string `json:"internalClass,omitempty"`
	ExternalClass string `json:"externalClass,omitempty"`
	// Required stops the translation when a map or object entry disagrees
	Required bool `json:"required,omitempty"`
}

// Map is source values on the left and their target values on the right
type Map struct {
	// StorageClasses maps a source StorageClass name to the target's, or keep
	StorageClasses map[string]string `json:"storageClasses,omitempty"`
	// Registries maps a source registry host, and path if any, to the target's, target for target.registry, or keep
	Registries map[string]string `json:"registries,omitempty"`
	// Identities maps a ServiceAccount, namespace/name, to the cloud identity it uses on the target, keep or none
	Identities map[string]string `json:"identities,omitempty"`
	// NodePools maps a source node pool's name, as a Pod template's pool label names it, to the target's pool
	NodePools map[string]string `json:"nodePools,omitempty"`
}

// Object is the exception for one object
type Object struct {
	// Set are fields to set on it, by dotted path, like spec.storageClassName
	Set map[string]any `json:"set,omitempty"`
	// Keep are fields to copy from the source unchanged, by dotted path
	Keep []string `json:"keep,omitempty"`
}

// Distribution gives back the target's platform as the capability map names it, after Load checked it
func (p *Profile) Distribution(m *capability.Map) platform.Distribution {
	d, _ := m.Distribution(p.Target.Platform)
	return d
}

// Load takes a profile's path and the capability map, reads the file and checks it, and gives back the profile or every problem found in one error
func Load(path string, m *capability.Map) (*Profile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("target profile %s: %w", path, err)
	}
	// invoking Parse to read and check it, its defined below
	p, err := Parse(b, m)
	if err != nil {
		return nil, fmt.Errorf("target profile %s: %w", path, err)
	}
	p.Path = path
	return p, nil
}

// Parse takes a profile's bytes and the capability map, and gives back the profile after the same checks as Load
func Parse(b []byte, m *capability.Map) (*Profile, error) {
	var p Profile
	// invoking yaml.UnmarshalStrict so a misspelled key fails instead of being ignored
	if err := yaml.UnmarshalStrict(b, &p); err != nil {
		return nil, fmt.Errorf("%s", plainError(err))
	}
	// invoking check for everything the target platform must have, its defined in check.go
	if err := p.check(b, m); err != nil {
		return nil, err
	}
	p.Raw = b
	sum := sha256.Sum256(b)
	p.Hash = hex.EncodeToString(sum[:])
	return &p, nil
}

// Marshal gives back the profile as YAML, without the parts that are empty, the way a person would write it
func (p *Profile) Marshal() ([]byte, error) {
	b, err := yaml.Marshal(p)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	// the error is dropped: it was marshalled from the same struct just above
	_ = yaml.Unmarshal(b, &doc)
	// checking each optional part, an empty one is left out
	for _, k := range []string{"map", "objects"} {
		if v, ok := doc[k].(map[string]any); ok && len(v) == 0 {
			delete(doc, k)
		}
	}
	return yaml.Marshal(doc)
}

// Copy takes a translation's directory and writes the profile into it as FileName, exactly as it was read, so the translation carries the profile its hash names
// invoking safefile.WriteFile, so a link planted there in a shared export isnt written through, its defined in internal/safefile
func (p *Profile) Copy(dir string) error {
	return safefile.WriteFile(filepath.Join(dir, FileName), p.Raw, 0o600)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
