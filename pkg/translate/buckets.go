// writes the equivalents translate knows for cloud-resource operator objects, chosen with equivalent in translate-decisions.yaml
// object storage buckets for now, an ACK Bucket, a Config Connector StorageBucket or an Azure Service Operator blob container, each written as the target's
// only the settings that mean the same on every cloud carry over, the bucket's name, versioning and public access blocked, the rest are listed for the user to set
// the equivalent is a new, empty bucket, the data stays in the source's and is copied separately

package translate

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// bucket is an object storage bucket's settings, as every cloud reads them
type bucket struct {
	// Name is the bucket's name on its cloud
	Name string
	// Versioning says if the bucket keeps versions, known when VersioningKnown is set
	Versioning, VersioningKnown bool
	// PublicBlocked says if public access is blocked, known when PublicKnown is set
	PublicBlocked, PublicKnown bool
	// Unmapped are the source's spec settings with no counterpart carried over, for the user to set by hand
	Unmapped []string
}

// readBucket takes an object and reads a bucket from an ACK Bucket, a Config Connector StorageBucket or an Azure Service Operator blob container, ok false for anything else
func readBucket(o *unstructured.Unstructured) (bucket, bool) {
	spec, _, _ := unstructured.NestedMap(o.Object, "spec")
	b := bucket{Name: o.GetName()}
	var mapped []string
	// checking which operator's bucket it is, each keeps the settings under its own names
	switch o.GroupVersionKind().Group + "/" + o.GetKind() {
	case "s3.services.k8s.aws/Bucket":
		// checking if the spec names the bucket, if so that name wins over the object's
		if n, _ := spec["name"].(string); n != "" {
			b.Name = n
		}
		// checking if versioning is set, if so its known
		if v, ok, _ := unstructured.NestedString(spec, "versioning", "status"); ok {
			b.Versioning, b.VersioningKnown = v == "Enabled", true
		}
		// checking if public access blocking is set, its blocked only when all four settings are on
		if pab, ok, _ := unstructured.NestedMap(spec, "publicAccessBlock"); ok {
			b.PublicKnown, b.PublicBlocked = true, true
			// going through the four settings
			for _, k := range []string{"blockPublicACLs", "blockPublicPolicy", "ignorePublicACLs", "restrictPublicBuckets"} {
				// checking if this one is off, if so public access isnt blocked
				if on, _ := pab[k].(bool); !on {
					b.PublicBlocked = false
				}
			}
		}
		mapped = []string{"name", "versioning", "publicAccessBlock", "createBucketConfiguration"}
	case "storage.cnrm.cloud.google.com/StorageBucket":
		// checking if the spec names the bucket, if so that name wins over the object's
		if n, _ := spec["resourceID"].(string); n != "" {
			b.Name = n
		}
		// checking if versioning is set, if so its known
		if v, ok, _ := unstructured.NestedBool(spec, "versioning", "enabled"); ok {
			b.Versioning, b.VersioningKnown = v, true
		}
		// checking if public access prevention is set, enforced means blocked
		if v, ok := spec["publicAccessPrevention"].(string); ok {
			b.PublicBlocked, b.PublicKnown = v == "enforced", true
		}
		mapped = []string{"resourceID", "versioning", "publicAccessPrevention", "location", "uniformBucketLevelAccess"}
	case "storage.azure.com/StorageAccountsBlobServicesContainer":
		// checking if the spec names the container, if so that name wins over the object's
		if n, _ := spec["azureName"].(string); n != "" {
			b.Name = n
		}
		// Azure blocks public access when publicAccess is unset or None
		v, _ := spec["publicAccess"].(string)
		b.PublicBlocked, b.PublicKnown = v == "" || v == "None", true
		mapped = []string{"azureName", "publicAccess", "owner"}
	// anything else isnt a bucket SetDrift knows
	default:
		return bucket{}, false
	}
	// listing the spec settings that werent read, for the user to set by hand
	for k := range spec {
		// checking if this setting wasnt read
		if !slices.Contains(mapped, k) {
			b.Unmapped = append(b.Unmapped, k)
		}
	}
	slices.Sort(b.Unmapped)
	return b, true
}

// placeholders the user fills in, the apply fails until they do
const (
	locationPlaceholder      = "<location>"
	resourceGroupPlaceholder = "<resource group>"
)

// bucketEquivalent takes the map, a bucket object o and the target platform, and writes the target's bucket for o by the target cloud's bucket strategy
// it gives back the objects with what to fill in and set by hand, nil when o isnt a bucket or the target has none SetDrift knows
func bucketEquivalent(m *capability.Map, o *unstructured.Unstructured, to platform.Distribution) ([]*unstructured.Unstructured, []string) {
	// invoking readBucket to read the source bucket's settings, its defined above
	b, ok := readBucket(o)
	c := m.CloudOf(to)
	// checking if o isnt a bucket or the target cloud has no bucket writer, if so theres no equivalent
	if !ok || c == nil || bucketWriters[c.Buckets] == nil {
		return nil, nil
	}
	ns := o.GetNamespace()
	// meta gives the metadata for a new object, in the source object's namespace
	meta := func(name string) map[string]any {
		m := map[string]any{"name": name}
		// checking if the source object is namespaced, if so the new one goes in the same namespace
		if ns != "" {
			m["namespace"] = ns
		}
		return m
	}
	// obj builds a new object of the target's with that metadata
	obj := func(apiVersion, kind, name string, spec map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta(name), "spec": spec}}
	}
	// invoking the cloud's bucket writer, theyre listed in strategies.go and defined below
	out, notes := bucketWriters[c.Buckets](o, b, obj)
	// checking if any source setting wasnt carried over, if so the user is told to set it by hand
	if len(b.Unmapped) > 0 {
		notes = append(notes, "set by hand what didn't carry over: "+strings.Join(b.Unmapped, ", "))
	}
	return out, notes
}

// newObject makes an object of the target's for a bucket equivalent, in the source object's namespace, bucketEquivalent passes it to each writer
type newObject func(apiVersion, kind, name string, spec map[string]any) *unstructured.Unstructured

// ackS3Bucket takes the source object, its bucket settings and the object maker, and writes an ACK Bucket, an S3 bucket on AWS
func ackS3Bucket(o *unstructured.Unstructured, b bucket, obj newObject) (out []*unstructured.Unstructured, notes []string) {
	spec := map[string]any{"name": b.Name, "createBucketConfiguration": map[string]any{"locationConstraint": locationPlaceholder}}
	// checking if the source said whether it keeps versions, if so the same is written
	if b.VersioningKnown {
		spec["versioning"] = map[string]any{"status": map[bool]string{true: "Enabled", false: "Suspended"}[b.Versioning]}
	}
	// checking if public access was blocked, if so all four blocks are set
	if b.PublicKnown && b.PublicBlocked {
		spec["publicAccessBlock"] = map[string]any{"blockPublicACLs": true, "blockPublicPolicy": true, "ignorePublicACLs": true, "restrictPublicBuckets": true}
	}
	out = append(out, obj("s3.services.k8s.aws/v1alpha1", "Bucket", o.GetName(), spec))
	notes = append(notes, "set createBucketConfiguration.locationConstraint to the AWS region")
	return out, notes
}

// configConnectorBucket takes the source object, its bucket settings and the object maker, and writes a Config Connector StorageBucket, a Cloud Storage bucket on Google Cloud
func configConnectorBucket(o *unstructured.Unstructured, b bucket, obj newObject) (out []*unstructured.Unstructured, notes []string) {
	spec := map[string]any{"resourceID": b.Name, "location": locationPlaceholder, "uniformBucketLevelAccess": true}
	// checking if the source said whether it keeps versions, if so the same is written
	if b.VersioningKnown {
		spec["versioning"] = map[string]any{"enabled": b.Versioning}
	}
	// checking if the source said whether public access is blocked, if so its written as enforced or inherited
	if b.PublicKnown {
		spec["publicAccessPrevention"] = map[bool]string{true: "enforced", false: "inherited"}[b.PublicBlocked]
	}
	out = append(out, obj("storage.cnrm.cloud.google.com/v1beta1", "StorageBucket", o.GetName(), spec))
	notes = append(notes, "set location to the Google Cloud location")
	return out, notes
}

// azureBlobContainer takes the source object, its bucket settings and the object maker, and writes Azure Service Operator's storage account, blob service and container
func azureBlobContainer(o *unstructured.Unstructured, b bucket, obj newObject) (out []*unstructured.Unstructured, notes []string) {
	// Azure keeps blobs in a container of a storage account, so the account and its blob service come with it
	acct := storageAccountName(b.Name)
	account := map[string]any{"location": locationPlaceholder, "kind": "StorageV2", "sku": map[string]any{"name": "Standard_LRS"},
		"owner": map[string]any{"name": resourceGroupPlaceholder}}
	// checking if the source said whether public access is blocked, if so the account allows it or not to match
	if b.PublicKnown {
		account["allowBlobPublicAccess"] = !b.PublicBlocked
	}
	svc := map[string]any{"owner": map[string]any{"name": acct}}
	// checking if the source said whether it keeps versions, if so the blob service does the same
	if b.VersioningKnown {
		svc["isVersioningEnabled"] = b.Versioning
	}
	container := map[string]any{"azureName": containerName(b.Name), "owner": map[string]any{"name": acct + "-blob"}}
	// checking if public access was blocked, if so the container sets none
	if b.PublicKnown && b.PublicBlocked {
		container["publicAccess"] = "None"
	}
	out = append(out,
		obj("storage.azure.com/v1api20230101", "StorageAccount", acct, account),
		obj("storage.azure.com/v1api20230101", "StorageAccountsBlobService", acct+"-blob", svc),
		obj("storage.azure.com/v1api20230101", "StorageAccountsBlobServicesContainer", o.GetName(), container))
	notes = append(notes, fmt.Sprintf("set the storage account %s's location to the Azure region and owner.name to its Azure Service Operator ResourceGroup (or owner.armId to an existing one)", acct))
	return out, notes
}

// nonAlnum matches what an Azure storage account name cant hold
var nonAlnum = regexp.MustCompile(`[^a-z0-9]`)

// storageAccountName takes a bucket name and makes it an Azure storage account name, 3 to 24 lowercase letters and digits, which must be unique across Azure
func storageAccountName(name string) string {
	n := nonAlnum.ReplaceAllString(strings.ToLower(name), "")
	// checking if its too long, if so its cut to 24
	if len(n) > 24 {
		n = n[:24]
	}
	// padding a name under 3 characters with zeros
	for len(n) < 3 {
		n += "0"
	}
	return n
}

// containerName takes a bucket name and makes it an Azure blob container name, 3 to 63 lowercase letters, digits and single hyphens
func containerName(name string) string {
	n := regexp.MustCompile(`[^a-z0-9-]`).ReplaceAllString(strings.ToLower(name), "-")
	n = strings.Trim(regexp.MustCompile(`-+`).ReplaceAllString(n, "-"), "-")
	// checking if its too long, if so its cut to 63 without a trailing hyphen
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	// padding a name under 3 characters with zeros
	for len(n) < 3 {
		n += "0"
	}
	return n
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
