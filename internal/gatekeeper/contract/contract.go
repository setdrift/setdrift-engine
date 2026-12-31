// Package contract is what the gatekeeper checks every snapshot against before it forwards one: what a snapshot may hold, how large it may be, what must already be gone from it, and the gatekeeper's own credential detector
// its compiled in, no flag or file changes it, so the image digest a customer pins is the contract
// it imports nothing of the collector's, not its detector (pkg/redact), its readers (pkg/collect) or a Kubernetes client, a test keeps it that way
package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"setdrift.io/setdrift-engine/internal/workcount"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ContractVersion names this contract, it changes whenever a rule or a limit does
const ContractVersion = 15

// the limits, fixed
const (
	// MaxCompressed is the largest body the gatekeeper reads
	MaxCompressed = 32 << 20
	// MaxDecompressed is the largest snapshot, the largest measured are about 10 MB
	// the gatekeeper holds a snapshot about four times over while it checks and seals it, so this also sizes its memory limit
	MaxDecompressed = 64 << 20
	// MaxObjects is the most resources in one snapshot
	MaxObjects = 250000
	// MaxManifest is the largest object, etcd's default limit is 1.5 MiB so a real object is never larger
	MaxManifest = 2 << 20
	// MaxString is the longest string outside a manifest, like a finding's text
	MaxString = 8 << 10
	// MaxDepth is how deep a manifest may nest, a CRD's schema is the deepest real one
	MaxDepth = 256
	// MaxSkew is how far the capture time may be from the gatekeeper's clock
	MaxSkew = 24 * time.Hour
)

// the schema and producer a snapshot must name
const (
	schemaVersion = "setdrift.snapshot.v1alpha2"
	producerName  = "setdrift-agent"
)

// Violation is one way a snapshot broke the contract
type Violation struct {
	// Rule is the rule's code, like extra-field, the only part that may leave the cluster
	Rule string
	// Where says which object and field, for the customer, it stays in the cluster and never holds a value
	Where string
}

// OwnText says the error's text is SetDrift's own words, its rule and where, both the contract's own words, so errclass.Replace keeps it
func (v *Violation) OwnText() {}

// Error gives the rule and the place
func (v *Violation) Error() string { return v.Rule + " at " + v.Where }

// Retry tells if the violation is the check reading all it may, RuleSlow, or running past its time, RuleCancelled, which isnt the snapshot breaking the contract, so the gatekeeper asks for it again later and never locks down on it
func (v *Violation) Retry() bool { return v.Rule == RuleSlow || v.Rule == RuleCancelled }

// Refuse tells if the violation is a snapshot whose check would cost more than a check may, RuleCostly, found before it was read, which isnt the snapshot breaking the contract either
// the same snapshot always costs the same, so asking for it again cant help, the gatekeeper refuses it for good and never locks down on it
func (v *Violation) Refuse() bool { return v.Rule == RuleCostly }

// Reason gives back why a RuleCostly snapshot was refused, without the place, so it can leave the cluster in health, empty for any other rule
func (v *Violation) Reason() string {
	if v.Rule != RuleCostly {
		return ""
	}
	_, why, _ := strings.Cut(v.Where, costlyWhy)
	return strings.TrimSuffix(why, ")")
}

// metadataFields are the only keys an object's metadata may hold, the collector's pipeline removes every other one
var metadataFields = set("name", "namespace", "generateName", "labels", "annotations", "finalizers")

// removedAnnotations are annotations the collector's pipeline always removes, one left in means it didnt run
var removedAnnotations = []string{"kubectl.kubernetes.io/last-applied-configuration"}

// builtinFields are the top-level keys an object of a built-in API group may hold, every one some built-in kind has
var builtinFields = set("apiVersion", "kind", "metadata", "spec", "status",
	// ConfigMap, ControllerRevision
	"data", "binaryData", "immutable", "revision",
	// RBAC
	"rules", "aggregationRule", "roleRef", "subjects",
	// admission webhooks
	"webhooks",
	// ServiceAccount
	"secrets", "imagePullSecrets", "automountServiceAccountToken",
	// Endpoints, EndpointSlice
	"subsets", "endpoints", "ports", "addressType",
	// StorageClass, VolumeAttributesClass, CSIStorageCapacity, VolumeSnapshotClass
	"provisioner", "parameters", "reclaimPolicy", "mountOptions", "allowVolumeExpansion", "volumeBindingMode", "allowedTopologies",
	"driverName", "storageClassName", "capacity", "maximumVolumeSize", "nodeTopology", "driver", "deletionPolicy",
	// RuntimeClass
	"handler", "overhead", "scheduling",
	// PriorityClass
	"value", "globalDefault", "description", "preemptionPolicy",
	// PodTemplate
	"template",
	// Event, both API groups
	"involvedObject", "reason", "message", "source", "firstTimestamp", "lastTimestamp", "count", "type", "eventTime", "series", "action",
	"related", "reportingComponent", "reportingInstance", "regarding", "note", "reportingController",
	"deprecatedSource", "deprecatedFirstTimestamp", "deprecatedLastTimestamp", "deprecatedCount",
	// ComponentStatus
	"conditions",
)

// deniedFields are top-level keys no object may hold
var deniedFields = set("stringData")

// redactedPlaceholder is what the collector's redactor puts in place of a secret value, pkg/redact's Placeholder
const redactedPlaceholder = "SETDRIFT_REDACTED"

// plainSecretFields are the fields, by apiVersion's group and kind, an API defines to hold a secret in plain text, which the collector always replaces
// a list's items are marked "[]"; GKE's BackendConfig takes its IAP client secret and Cloud CDN signing keys inline (kubernetes/ingress-gce pkg/apis/backendconfig/v1/types.go, tag v1.44.3)
var plainSecretFields = map[string][][]string{
	"cloud.google.com/BackendConfig": {
		{"spec", "iap", "oauthclientCredentials", "clientSecret"},
		{"spec", "cdn", "signedUrlKeys", "[]", "keyValue"},
	},
}

// unredactedField gives back the path of a field plainSecretFields names that holds anything but the placeholder, empty when none does
func unredactedField(v any, path []string, at string) string {
	if len(path) == 0 {
		// empty or the placeholder holds nothing, and a value that isn't a string can't be the placeholder either
		if s, ok := v.(string); v == nil || (ok && (s == "" || s == redactedPlaceholder)) {
			return ""
		}
		return at
	}
	if path[0] == "[]" {
		items, _ := v.([]any)
		for i, it := range items {
			if p := unredactedField(it, path[1:], fmt.Sprintf("%s[%d]", at, i)); p != "" {
				return p
			}
		}
		return ""
	}
	m, _ := v.(map[string]any)
	child, ok := m[path[0]]
	if !ok {
		return ""
	}
	return unredactedField(child, path[1:], strings.TrimPrefix(at+"."+path[0], "."))
}

// fieldName is the shape of a top-level key in a custom resource, whose names the gatekeeper cant list
var fieldName = workcount.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,62}$`)

// uuid is the shape of a snapshot id and a cluster fingerprint
var uuid = workcount.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// IsUUID tells if s has the shape of a snapshot id or a cluster fingerprint
func IsUUID(s string) bool { return uuid.MatchString(s) }

func set(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// Check takes a zstd snapshot body as the collector posted it and gives back the snapshot when it keeps the contract, or the first violation
// it never changes the snapshot and never reports a value
// it stops once ctx is done, giving back RuleCancelled, which isnt the snapshot breaking the contract
func Check(ctx context.Context, body []byte, now time.Time) (*snapshotv1alpha1.Snapshot, *Violation) {
	// invoking check, its defined below
	s, v, _ := check(ctx, body, now)
	return s, v
}

// check is Check, giving back too how many bytes of text the check read, which a test compares with MaxCheckRead
func check(ctx context.Context, body []byte, now time.Time) (*snapshotv1alpha1.Snapshot, *Violation, int) {
	if len(body) > MaxCompressed {
		return nil, &Violation{"body-too-large", "the compressed body"}, 0
	}
	raw, v := decompress(body)
	if v != nil {
		return nil, v, 0
	}
	s := &snapshotv1alpha1.Snapshot{}
	if err := proto.Unmarshal(raw, s); err != nil || len(raw) == 0 {
		return nil, &Violation{"not-a-snapshot", "the body is not a snapshot"}, 0
	}
	if v := checkEnvelope(s, now); v != nil {
		return nil, v, 0
	}
	// one checker for the snapshot, its strings outside the manifests share one inflate budget, each manifest gets its own, and the manifests share MaxSnapshotInflate, invoking newChecker, its defined in budget.go
	// checking first what the check would cost, a snapshot whose values look past what a check may read is refused before its read, invoking prescan, its defined in prescan.go
	if v := prescan(s); v != nil {
		return nil, v, 0
	}
	c := newChecker()
	c.read, c.ctx = checkRead, ctx
	// going over every field of the message tree: no unknown field, no long string, no credential shape
	if v := c.walkMessage(s.ProtoReflect(), "snapshot"); v != nil {
		return nil, v, checkRead - c.read
	}
	c.total = MaxSnapshotInflate
	for i, r := range s.GetResources() {
		c.fresh()
		if v := c.checkObject(r); v != nil {
			v.Where = fmt.Sprintf("resources[%d] %s: %s", i, ref(r), v.Where)
			return nil, v, checkRead - c.read
		}
	}
	return s, nil, checkRead - c.read
}

// decompress gives back what the zstd body encodes, refusing anything past MaxDecompressed
func decompress(body []byte) ([]byte, *Violation) {
	dec, err := zstd.NewReader(bytes.NewReader(body), zstd.WithDecoderMaxMemory(MaxDecompressed), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, &Violation{"not-a-snapshot", "the body is not zstd"}
	}
	defer dec.Close()
	// reading one byte past the limit, so a body that hits it exactly is told from one over it
	raw, err := ReadLimited(dec, contentSize(body), MaxDecompressed)
	if err != nil {
		return nil, &Violation{"not-a-snapshot", "the body is not zstd"}
	}
	if len(raw) > MaxDecompressed {
		return nil, &Violation{"body-too-large", "the decompressed body"}
	}
	return raw, nil
}

// contentSize gives the size the zstd frame says it decompresses to, 0 when it doesnt say or says more than MaxDecompressed
// its only a hint for sizing a buffer, the frame is still read to its end and held to the limit
func contentSize(body []byte) int {
	var h zstd.Header
	if h.Decode(body) != nil || !h.HasFCS || h.FrameContentSize > MaxDecompressed {
		return 0
	}
	return int(h.FrameContentSize)
}

// ReadLimited reads r to its end like io.ReadAll of an io.LimitReader of limit+1 bytes, one past the limit so a stream over it is told from one at it
// the buffer starts sized for the size hint, like a zstd frame's content size, and never grows past limit+1 and bytes.MinRead, whatever the hint or the stream says
// so a snapshot is read into one buffer, not one doubled over and over, and a stream that outgrows its hint can't double it past the limit
func ReadLimited(r io.Reader, size, limit int) ([]byte, error) {
	ceiling := limit + 1 + bytes.MinRead
	// the bytes.MinRead spare lets the end of a stream of the hinted size be found without growing
	b := make([]byte, 0, min(max(size, 0), limit+1)+bytes.MinRead)
	r = io.LimitReader(r, int64(limit)+1)
	for {
		if len(b) == cap(b) {
			// growing by doubling, as append does, held to the ceiling, the limited reader never gives more than limit+1
			grown := make([]byte, len(b), min(2*cap(b), ceiling))
			copy(grown, b)
			b = grown
		}
		n, err := r.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if errors.Is(err, io.EOF) {
			return b, nil
		}
		if err != nil {
			return b, err
		}
	}
}

// checkEnvelope checks the snapshot's own fields
func checkEnvelope(s *snapshotv1alpha1.Snapshot, now time.Time) *Violation {
	if s.GetSchemaVersion() != schemaVersion {
		return &Violation{"wrong-schema", "schema_version"}
	}
	if s.GetProducer().GetName() != producerName {
		return &Violation{"wrong-schema", "producer.name"}
	}
	if !uuid.MatchString(s.GetId()) {
		return &Violation{"bad-id", "id"}
	}
	if !uuid.MatchString(s.GetClusterFingerprint()) {
		return &Violation{"bad-fingerprint", "cluster_fingerprint"}
	}
	at := s.GetCapturedAt()
	if at == nil || at.AsTime().Before(now.Add(-MaxSkew)) || at.AsTime().After(now.Add(MaxSkew)) {
		return &Violation{"bad-time", "captured_at"}
	}
	if len(s.GetResources()) > MaxObjects {
		return &Violation{"too-many-objects", "resources"}
	}
	return nil
}

// walkMessage goes over one message and every message under it
// an unknown field is one this contract's schema doesnt have, so nobody checked what it holds
func (c *checker) walkMessage(m protoreflect.Message, path string) *Violation {
	if len(m.GetUnknown()) > 0 {
		return &Violation{"extra-field", path + ": a field the snapshot schema doesn't have"}
	}
	// going over the fields in the order the schema lists them, and a map's keys in sorted order, so the same snapshot stops on the same violation every time
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		if !m.Has(fd) {
			continue
		}
		v := m.Get(fd)
		p := path + "." + string(fd.Name())
		var found *Violation
		switch {
		case fd.IsMap():
			mv := v.Map()
			keys := make([]protoreflect.MapKey, 0, mv.Len())
			mv.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
				keys = append(keys, k)
				return true
			})
			slices.SortFunc(keys, func(a, b protoreflect.MapKey) int { return strings.Compare(a.String(), b.String()) })
			for _, k := range keys {
				if found = c.walkString(k.String(), p); found != nil {
					break
				}
				if found = c.walkValue(fd.MapValue(), mv.Get(k), p); found != nil {
					break
				}
			}
		case fd.IsList():
			l := v.List()
			for i := 0; i < l.Len() && found == nil; i++ {
				found = c.walkValue(fd, l.Get(i), fmt.Sprintf("%s[%d]", p, i))
			}
		default:
			found = c.walkValue(fd, v, p)
		}
		if found != nil {
			return found
		}
	}
	return nil
}

// walkValue checks one value, a message is walked and a string is checked, a manifest is left to checkObject
func (c *checker) walkValue(fd protoreflect.FieldDescriptor, v protoreflect.Value, path string) *Violation {
	switch fd.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return c.walkMessage(v.Message(), path)
	case protoreflect.StringKind:
		if fd.Name() == "manifest_json" {
			return nil
		}
		return c.walkString(v.String(), path)
	case protoreflect.BytesKind:
		return &Violation{"extra-field", path + ": a bytes field"}
	}
	return nil
}

// walkString checks one string outside a manifest
func (c *checker) walkString(s, path string) *Violation {
	if len(s) > MaxString {
		return &Violation{"string-too-long", path}
	}
	// invoking found to check it, its defined below
	return c.found(s, path)
}

// found checks one string with what the checker has left, and gives back the violation it is, a credential shape, too much to inflate or a check that read too much
func (c *checker) found(s, path string) *Violation {
	switch rule := c.detect(s); rule {
	case "":
		return nil
	case RuleSlow:
		return &Violation{RuleSlow, "the snapshot's check read more than " + strconv.Itoa(MaxCheckRead>>20) + " MiB"}
	case RuleCancelled:
		return &Violation{RuleCancelled, "the check ran past its time and was stopped"}
	case ruleInflate, ruleDeep:
		return &Violation{rule, path}
	default:
		return &Violation{"credential:" + rule, path}
	}
}

// checkObject checks one resource's manifest, Where comes back as the field's path inside the object
func (c *checker) checkObject(r *snapshotv1alpha1.Resource) *Violation {
	if r.GetKind() == "Secret" && r.GetApiVersion() == "v1" {
		return &Violation{"denied-kind", "the collector never reads a Secret"}
	}
	manifest := r.GetManifestJson()
	if len(manifest) > MaxManifest {
		return &Violation{"object-too-large", "manifest_json"}
	}
	dec := json.NewDecoder(strings.NewReader(manifest))
	dec.UseNumber()
	var top map[string]any
	if err := dec.Decode(&top); err != nil || top == nil || dec.More() {
		return &Violation{"bad-manifest", "manifest_json is not one JSON object"}
	}
	meta, _ := top["metadata"].(map[string]any)
	ns, _ := meta["namespace"].(string)
	if top["apiVersion"] != r.GetApiVersion() || top["kind"] != r.GetKind() || meta["name"] != r.GetName() || ns != r.GetNamespace() {
		return &Violation{"identity-mismatch", "the manifest names another object than the snapshot lists"}
	}
	// going over the keys in sorted order here and below, so the same manifest stops on the same violation, and gives the same lockdown id, every time
	for _, k := range slices.Sorted(maps.Keys(meta)) {
		if k == "managedFields" {
			return &Violation{"not-redacted", "metadata.managedFields"}
		}
		if !metadataFields[k] {
			return &Violation{"extra-field", "metadata." + shownKey(k)}
		}
	}
	if ann, ok := meta["annotations"].(map[string]any); ok {
		for _, k := range removedAnnotations {
			if _, ok := ann[k]; ok {
				return &Violation{"not-redacted", "metadata.annotations." + k}
			}
		}
		// checking each annotation for a copy of a Secret under any name, invoking secretCopy, its defined in budget.go
		for _, k := range slices.Sorted(maps.Keys(ann)) {
			s, ok := ann[k].(string)
			if !ok {
				continue
			}
			if c.secretCopy(s, maxPeel) {
				return &Violation{"not-redacted", "metadata.annotations." + shownKey(k)}
			}
			// checking if the budget ran out or a stream was cut short, if so what wasnt inflated could be a copy
			if rule := c.stopped(); rule != "" {
				return &Violation{rule, "metadata.annotations." + shownKey(k)}
			}
		}
	}
	group, _, _ := strings.Cut(r.GetApiVersion(), "/")
	for _, f := range plainSecretFields[group+"/"+r.GetKind()] {
		if p := unredactedField(top, f, ""); p != "" {
			return &Violation{"not-redacted", p}
		}
	}
	builtin := builtinGroup(r.GetApiVersion())
	for _, k := range slices.Sorted(maps.Keys(top)) {
		if deniedFields[k] || (builtin && !builtinFields[k]) || !fieldName.MatchString(k) {
			return &Violation{"extra-field", shownKey(k)}
		}
	}
	return c.walkJSON(top, "", 0)
}

// walkJSON goes over every key and string of a decoded manifest
func (c *checker) walkJSON(v any, path string, depth int) *Violation {
	if depth > MaxDepth {
		return &Violation{"bad-manifest", path + ": nested too deep"}
	}
	switch n := v.(type) {
	case map[string]any:
		// going over the keys in sorted order, so which of two strings stops the check, like one that runs the inflate budget out and one that reads past MaxCheckRead, is the same every time
		for _, k := range slices.Sorted(maps.Keys(n)) {
			child := n[k]
			p := strings.TrimPrefix(path+"."+clip(k), ".")
			if found := c.found(k, path+": a key"); found != nil {
				return found
			}
			if found := c.walkJSON(child, p, depth+1); found != nil {
				return found
			}
		}
	case []any:
		for i, child := range n {
			if found := c.walkJSON(child, fmt.Sprintf("%s[%d]", path, i), depth+1); found != nil {
				return found
			}
		}
	case string:
		return c.found(n, path)
	}
	return nil
}

// builtinGroup tells if an apiVersion is of a group Kubernetes itself serves: the core group, apps, batch and the like, and every *.k8s.io group
func builtinGroup(apiVersion string) bool {
	group, _, found := strings.Cut(apiVersion, "/")
	if !found {
		return true
	}
	return !strings.Contains(group, ".") || strings.HasSuffix(group, ".k8s.io")
}

// ref names a resource for the customer
func ref(r *snapshotv1alpha1.Resource) string {
	name := clip(r.GetName())
	if ns := r.GetNamespace(); ns != "" {
		name = clip(ns) + "/" + name
	}
	return clip(r.GetKind()) + " " + name
}

// clip cuts a name to what an event can show, a key is a name and not a value, but nothing says how long one is
func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// hiddenKey stands in Where for a key that isnt shown
const hiddenKey = "(a key not shown)"

// shownKey gives back an extra field's key for Where, or hiddenKey when its not a plain field name or holds a credential
// Where reaches the gatekeeper's logs, the lock record and an Event, so a key that could be a value, like a credential written as a key, never does
func shownKey(k string) string {
	// checking if its a plain field name with nothing detect finds in it, fieldName keeps it short
	if !fieldName.MatchString(k) || detect(k) != "" {
		return hiddenKey
	}
	return k
}

// keys gives back a set's keys in order
func keys(m map[string]bool) []string {
	return slices.Sorted(maps.Keys(m))
}

// Describe gives back the contract as data, what --print-contract prints, so two versions can be compared
func Describe() map[string]any {
	rules := make([]string, 0, len(formats)+2)
	for _, f := range formats {
		rules = append(rules, f.rule)
	}
	rules = append(rules, "url-token-user", "url-password")
	return map[string]any{
		"contractVersion": ContractVersion,
		"schemaVersion":   schemaVersion,
		"producer":        producerName,
		"limits": map[string]any{"compressedBytes": MaxCompressed, "decompressedBytes": MaxDecompressed, "objects": MaxObjects,
			"manifestBytes": MaxManifest, "stringBytes": MaxString, "manifestDepth": MaxDepth, "captureSkew": MaxSkew.String(),
			"urlMatchesPassedOver": maxPassedOver, "urlMatchPassedOverBytes": maxPassedLen,
			"inflateBytesPerManifest": MaxInflate, "inflateBytesPerSnapshot": MaxSnapshotInflate, "encodedLayers": maxPeel, "encodedRunLength": minRun, "checkReadBytes": MaxCheckRead, "checkGuessBytes": prescanBudget},
		"deniedKinds":        []string{"v1 Secret"},
		"metadataFields":     keys(metadataFields),
		"removedAnnotations": removedAnnotations,
		"builtinFields":      keys(builtinFields),
		"deniedFields":       keys(deniedFields),
		"plainSecretFields":  plainSecretFields,
		"customFieldShape":   fieldName.String(),
		"credentialRules":    rules,
	}
}

// Shape is one credential shape the detector refuses, its rule and its pattern
type Shape struct {
	Rule, Pattern string
}

// Shapes gives back the credential shapes in the order the detector tries them, the one list a test builds the values at each shape's bounds from
func Shapes() []Shape {
	out := make([]Shape, 0, len(formats))
	for _, f := range formats {
		out = append(out, Shape{f.rule, f.re.String()})
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
