// what belongs to a cloud wherever a Kubernetes platform on it runs, its workload identity, image registry, secret manager and object storage, one YAML file per cloud under clouds/
// and the strategies: where clouds or platforms do something by a different mechanism, not only with different values, the YAML names one of these, and translate implements each
// a new platform names its cloud, or none, and picks its strategies, a name SetDrift doesnt know fails when the map loads

package capability

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// the ids of the clouds the map knows, as platforms, identity reports and permissions.yaml name them
const (
	AWS   = "aws"
	Azure = "azure"
	GCP   = "gcp"
)

// embedded is the map read once, for a package that needs one fact from it and has no map passed in
var embedded = sync.OnceValues(Load)

// IdentityAnnotation takes a cloud's id and gives back the ServiceAccount annotation naming its workload identity, like iam.gke.io/gcp-service-account for gcp
// it panics when the embedded map doesnt load or has no such cloud, which the package's tests catch before a release
func IdentityAnnotation(cloud string) string {
	m, err := embedded()
	if err != nil {
		panic(redact.Scrub(err))
	}
	c := m.Cloud(cloud)
	if c == nil {
		panic("capability map: no cloud " + cloud)
	}
	return c.Identity.Annotation
}

// None is the value of a cloud or a strategy a platform has no such thing for, said explicitly so a missing one fails when the map loads
const None = "none"

// the strategies, by what they do, each a mechanism translate implements, StrategyNames lists them for the map's checks and translate's test
const (
	// ProjectedToken federates an identity off its own platform with a projected ServiceAccount token and the environment its SDK reads, CredentialFile with a credential configuration file the user writes
	ProjectedToken = "projected-token"
	CredentialFile = "credential-file"
	// the ways a cloud trusts a new cluster's OIDC issuer for an identity, written as RESTORE.md's steps
	TrustAWSIAMRole               = "aws-iam-role"
	TrustAzureFederatedCredential = "azure-federated-credential"
	TrustGCPWorkloadIdentityPool  = "gcp-workload-identity-pool"
	SecretsAWSObjects             = "aws-objects"
	SecretsAzureObjects           = "azure-objects"
	SecretsGCPSecrets             = "gcp-secrets"
	BucketsACKS3                  = "ack-s3"
	BucketsAzureServiceOperator   = "azure-service-operator"
	BucketsConfigConnector        = "config-connector"
	ImagesCrane                   = "crane"
	ImagesACRImport               = "acr-import"
	CreateAzAKS                   = "az-aks-create"
)

// strategies are the strategy names the map takes for each kind of strategy, None included where a platform can have none
var strategies = map[string][]string{
	"identity.federation":     {ProjectedToken, CredentialFile, None},
	"identity.trust":          {TrustAWSIAMRole, TrustAzureFederatedCredential, TrustGCPWorkloadIdentityPool, None},
	"secretManager.format":    {SecretsAWSObjects, SecretsAzureObjects, SecretsGCPSecrets, None},
	"buckets":                 {BucketsACKS3, BucketsAzureServiceOperator, BucketsConfigConnector, None},
	"translate.images":        {ImagesCrane, ImagesACRImport, None},
	"translate.createCommand": {CreateAzAKS, None},
}

// StrategyNames gives back a deep copy of strategies, a new map with each slice cloned, so callers can't change the map
func StrategyNames() map[string][]string {
	out := maps.Clone(strategies)
	for kind, names := range out {
		out[kind] = slices.Clone(names)
	}
	return out
}

// Cloud is one cloud's entry, read from its YAML file
type Cloud struct {
	// ID is how platforms name it, like aws, Name how its written for people, like AWS
	ID   string `json:"id"`
	Name string `json:"name"`
	// Identity is its workload identity, how a ServiceAccount names one and how it works off its own platform
	Identity CloudIdentity `json:"identity"`
	// Registry is its private image registry
	Registry Registry `json:"registry"`
	// SecretManager is how a Secrets Store CSI class names its secrets for this cloud
	SecretManager SecretManager `json:"secretManager"`
	// Buckets is the strategy that writes this cloud's object storage bucket, for equivalent
	Buckets string `json:"buckets"`
}

// CloudIdentity is a cloud's workload identity
type CloudIdentity struct {
	// Annotation names the identity on a ServiceAccount, TenantAnnotation its tenant where the cloud has one
	Annotation       string `json:"annotation"`
	TenantAnnotation string `json:"tenantAnnotation,omitempty"`
	// OptionalAnnotations tune the identity the annotation names, like IRSA's token expiration, diff pairs them across clouds only when the annotation itself pairs
	OptionalAnnotations []string `json:"optionalAnnotations,omitempty"`
	// PodLabel is the label a Pod needs for the cloud's webhook to give it the identity, where the cloud has one, like Azure's azure.workload.identity/use
	PodLabel string `json:"podLabel,omitempty"`
	// Federation is how a Pod uses the identity off its own platform, a strategy
	Federation string `json:"federation"`
	// Webhook is the platform whose webhook a projected token stands in for, like eks
	Webhook platform.Distribution `json:"webhook,omitempty"`
	// Audience, TokenDir and TokenFile are the projected token's, Env the environment that names the identity and the token
	Audience  string   `json:"audience,omitempty"`
	TokenDir  string   `json:"tokenDir,omitempty"`
	TokenFile string   `json:"tokenFile,omitempty"`
	Env       []EnvVar `json:"env,omitempty"`
	// AudienceAnnotation is the ServiceAccount annotation that sets the token's audience in place of Audience, where the webhook reads one
	AudienceAnnotation string `json:"audienceAnnotation,omitempty"`
	// Expiration is how long the webhook's token lasts and what sets it, nil for a day
	Expiration *TokenExpiration `json:"expiration,omitempty"`
	// SkipContainers is the Pod annotation listing containers the webhook leaves alone, and how it splits the list, nil when it has none
	SkipContainers *SkipContainers `json:"skipContainers,omitempty"`
	// Trust is how RESTORE.md has the cloud trust a new cluster's OIDC issuer, a strategy
	Trust string `json:"trust"`
}

// TokenExpiration is how long a webhook's projected token lasts, in seconds, the Pod's annotation first, then the ServiceAccount's, then Default
// a value under Min or over Max is raised or lowered to it, or with Refuses the webhook refuses the Pod and Default is written with a note
type TokenExpiration struct {
	Annotation string `json:"annotation"`
	Default    int64  `json:"default"`
	Min        int64  `json:"min,omitempty"`
	Max        int64  `json:"max,omitempty"`
	Refuses    bool   `json:"refuses,omitempty"`
}

// SkipContainers is a Pod annotation naming the containers a webhook gives nothing, Separator splits it, a comma read as CSV
type SkipContainers struct {
	Annotation string `json:"annotation"`
	Separator  string `json:"separator"`
}

// EnvVar is an environment variable a federation injects, its Value may hold {id}, {tenant}, {tokenPath} and {region}
// an entry whose value comes out empty is left out, or written as Placeholder with a note to fill it in when it has one
type EnvVar struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	Placeholder string `json:"placeholder,omitempty"`
	// OffWhen is a ServiceAccount annotation that leaves the variable out when it reads as false, as strconv.ParseBool reads it
	OffWhen string `json:"offWhen,omitempty"`
	// Caveat is said once in a note when the variable is written, for a value the export can't confirm
	Caveat string `json:"caveat,omitempty"`
}

// Registry is a cloud's private image registry
type Registry struct {
	// Hosts are patterns of its hosts, a first group in one is the registry's region
	Hosts []string `json:"hosts"`
	// Login is how to sign in to pull from it
	Login RegistryLogin `json:"login"`
	// PublicRepositories are well-known public repositories on its hosts, by prefix, pulled from anywhere without credentials
	PublicRepositories []string `json:"publicRepositories,omitempty"`
	hostPatterns       []*regexp.Regexp
}

// RegistryLogin is a registry's user name and the command that prints a password, Password may hold {region} and {name}, the host's first label
type RegistryLogin struct {
	User     string `json:"user"`
	Password string `json:"password"`
}

// Match tells if a host is this registry's, and gives back the region it names, empty when it names none
func (r *Registry) Match(host string) (region string, ok bool) {
	for _, re := range r.hostPatterns {
		if m := re.FindStringSubmatch(host); m != nil {
			if len(m) > 1 {
				region = m[1]
			}
			return region, true
		}
	}
	return "", false
}

// SecretManager is how a Secrets Store CSI class names its secrets for a cloud
type SecretManager struct {
	// Format is the strategy that writes the class's parameters, Provider the class's provider
	Format   string `json:"format"`
	Provider string `json:"provider,omitempty"`
	// Parameters are the parameters every class names, placeholders for the user to fill in
	Parameters map[string]string `json:"parameters,omitempty"`
	// Identity says where the cloud's provider reads the identity a mount runs as, and how to set it, said in a note on every class written for it, empty when the cloud's own identity handling covers it
	Identity string `json:"identity,omitempty"`
	// JSONKeys tells if the cloud's provider writes one top-level key of a JSON secret to a file of its own, like AWS's jmesPath and Google Cloud's extractJSONKey
	JSONKeys bool `json:"jsonKeys,omitempty"`
	// NameCharacters are the characters a secret name may have, as a regular expression's class, anything else becomes a dash, empty when any name is allowed
	NameCharacters string `json:"nameCharacters,omitempty"`
	notAllowed     *regexp.Regexp
}

// SecretName renames a secret for this secret manager, every character it doesnt allow becomes a dash
func (s *SecretManager) SecretName(n string) string {
	if s.notAllowed == nil {
		return n
	}
	return s.notAllowed.ReplaceAllString(n, "-")
}

// ImageCopy is how RESTORE.md copies images to a platform's registry
type ImageCopy struct {
	// Strategy is how they're copied, Setup the lines before, naming and signing in to the registry
	Strategy string   `json:"strategy"`
	Setup    []string `json:"setup,omitempty"`
	// CreateRepository is the command that creates a repository before copying to it, {repository} is its name, empty when the registry needs none
	CreateRepository string `json:"createRepository,omitempty"`
}

// NetworkPolicy is how a platform enforces NetworkPolicies
type NetworkPolicy struct {
	// HowToEnforce says how to switch enforcement on, for the messages and RESTORE.md
	HowToEnforce string `json:"howToEnforce"`
}

// OwnObject is one of a platform's own objects, which nothing reads on another, so a translation to another leaves it out
type OwnObject struct {
	// Group, Kind, Namespace and Name are the object's, the group empty for the core group
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	// What names it for people, Then says what to do instead on the target
	What string `json:"what"`
	Then string `json:"then,omitempty"`
}

// OwnConfigMap is a kube-system ConfigMap a platform's own components keep, one an export's ConfigMap of the same name replaces when applied there
type OwnConfigMap struct {
	// Name is the ConfigMap's, in kube-system
	Name string `json:"name"`
	// Variant is the variant that keeps it, like standard, empty for every variant
	Variant string `json:"variant,omitempty"`
	// Label is key=value, the label the platform puts on its own, to tell it from one someone wrote, empty when the name alone tells
	Label string `json:"label,omitempty"`
	// What names it for people, Why says what applying one does there, Then what to do instead
	What string `json:"what"`
	Why  string `json:"why"`
	Then string `json:"then"`
}

// ReadConfigMap is a kube-system ConfigMap of yours a platform's components read, which takes effect there once applied, or one a variant ignores
type ReadConfigMap struct {
	// Name is the ConfigMap's, in kube-system
	Name string `json:"name"`
	// Variant is the variant the entry is for, like standard, empty for every variant
	Variant string `json:"variant,omitempty"`
	// Keys are the data keys it's read for, a note is given only when one of them is set, empty for any
	Keys []string `json:"keys,omitempty"`
	// Ignored says the variant doesn't use it, so even one from the same platform gets a note
	Ignored bool `json:"ignored,omitempty"`
	// Effect says what applying it does, like can take effect, takes effect when empty
	Effect string `json:"effect,omitempty"`
	// Why says what it does there, Then what to do
	Why  string `json:"why"`
	Then string `json:"then"`
}

// ReadConfigMap gives back the kube-system ConfigMap of that name the platform's variant reads, nil when it reads none
func (p *Platform) ReadConfigMap(variant, name string) *ReadConfigMap {
	for i := range p.ReadConfigMaps {
		c := &p.ReadConfigMaps[i]
		if c.Name == name && (c.Variant == "" || c.Variant == variant) {
			return c
		}
	}
	return nil
}

// Applies tells if a ConfigMap's data sets one of the keys it's read for, always true for an entry without keys
// a value that's only {}, [], null or empty quotes sets nothing, like the empty kube-dns GKE makes
func (c *ReadConfigMap) Applies(data map[string]string) bool {
	if len(c.Keys) == 0 {
		return true
	}
	for _, k := range c.Keys {
		v := strings.Join(strings.Fields(data[k]), "")
		if !slices.Contains([]string{"", "{}", "[]", "null", "''", `""`}, v) {
			return true
		}
	}
	return false
}

// Owner names the platform for people, with the variant the entry is for by its title, like GKE Autopilot
func (c *ReadConfigMap) Owner(p *Platform) string {
	v := c.Variant
	if pv := p.Variant(v); v != "" && pv != nil && pv.Title != "" {
		v = pv.Title
	}
	return strings.TrimSpace(p.Name + " " + v)
}

// EffectOr gives back what applying it does, takes effect when the entry doesn't say
func (c *ReadConfigMap) EffectOr() string {
	if c.Effect == "" {
		return "takes effect"
	}
	return c.Effect
}

// Marks tells if a ConfigMap's labels mark it as the platform's own, always true for an entry without a label
func (c *OwnConfigMap) Marks(labels map[string]string) bool {
	k, v, _ := strings.Cut(c.Label, "=")
	return c.Label == "" || labels[k] == v
}

// OwnConfigMap gives back the kube-system ConfigMap of that name the platform's variant keeps, nil when it keeps none
func (p *Platform) OwnConfigMap(variant, name string) *OwnConfigMap {
	for i := range p.ConfigMaps {
		c := &p.ConfigMaps[i]
		if c.Name == name && (c.Variant == "" || c.Variant == variant) {
			return c
		}
	}
	return nil
}

// ConfigMapOwner is a platform that keeps a kube-system ConfigMap, and its entry
type ConfigMapOwner struct {
	Platform  *Platform
	ConfigMap *OwnConfigMap
}

// Owner names the platform for people, with the variant that keeps it, like EKS standard
func (o ConfigMapOwner) Owner() string {
	return strings.TrimSpace(o.Platform.Name + " " + o.ConfigMap.Variant)
}

// ConfigMapOwners gives back the platforms that keep a kube-system ConfigMap of that name, in the map's order
func (m *Map) ConfigMapOwners(name string) []ConfigMapOwner {
	var out []ConfigMapOwner
	for i := range m.Platforms {
		for j := range m.Platforms[i].ConfigMaps {
			if m.Platforms[i].ConfigMaps[j].Name == name {
				out = append(out, ConfigMapOwner{&m.Platforms[i], &m.Platforms[i].ConfigMaps[j]})
			}
		}
	}
	return out
}

// CloudOf gives back a platform's cloud, nil when it has none or the map doesnt know the platform
func (m *Map) CloudOf(d platform.Distribution) *Cloud {
	p := m.For(d)
	if p == nil {
		return nil
	}
	return m.Cloud(p.Cloud)
}

// Cloud gives back the cloud with an id, like aws, nil when theres none
func (m *Map) Cloud(id string) *Cloud {
	for i := range m.Clouds {
		if m.Clouds[i].ID == id {
			return &m.Clouds[i]
		}
	}
	return nil
}

// CloudName gives back how a platform's cloud is written for people, like AWS, the platform's own name when it has no cloud
func (m *Map) CloudName(d platform.Distribution) string {
	if c := m.CloudOf(d); c != nil {
		return c.Name
	}
	return m.name(d)
}

// IdentityCloud gives back the cloud a ServiceAccount annotation names an identity of, nil when its none
func (m *Map) IdentityCloud(annotation string) *Cloud {
	for i := range m.Clouds {
		if m.Clouds[i].Identity.Annotation == annotation {
			return &m.Clouds[i]
		}
	}
	return nil
}

// RegistryCloud gives back the cloud whose private registry a host is, and the region the host names, nil when its no cloud's
func (m *Map) RegistryCloud(host string) (*Cloud, string) {
	for i := range m.Clouds {
		if region, ok := m.Clouds[i].Registry.Match(host); ok {
			return &m.Clouds[i], region
		}
	}
	return nil, ""
}

// Distribution reads a platform as --to names it, its distribution or an alias, without regard to case, ok false when no platform has it
func (m *Map) Distribution(s string) (platform.Distribution, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, p := range m.Platforms {
		if string(p.Distribution) == s || slices.Contains(p.Aliases, s) {
			return p.Distribution, true
		}
	}
	return platform.Unknown, false
}

// Names lists the platforms, their distributions, joined for people with the last after conj, like aks, eks or gke
func (m *Map) Names(conj string) string {
	var ds []string
	for _, p := range m.Platforms {
		ds = append(ds, string(p.Distribution))
	}
	return join(ds, conj)
}

// AliasNames lists every platform's aliases, comma-separated, like aws, azure, gcp
func (m *Map) AliasNames() string {
	var as []string
	for _, p := range m.Platforms {
		if len(p.Aliases) > 0 {
			as = append(as, p.Aliases[0])
		}
	}
	return strings.Join(as, ", ")
}

// HowToEnforce says how a platform switches NetworkPolicy enforcement on, by distribution name, a generic answer for a platform the map doesnt know
func (m *Map) HowToEnforce(d string) string {
	if p := m.For(platform.Distribution(d)); p != nil {
		return p.Translate.NetworkPolicy.HowToEnforce
	}
	return "run a network policy engine, like Calico or Cilium"
}

// join writes a list for people, a, b conj c
func join(xs []string, conj string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " " + conj + " " + xs[len(xs)-1]
}

// check checks the map once its read, every platform's and cloud's required settings are there and every strategy is one SetDrift knows
// so a new platform or cloud thats missing one fails here, when the map loads, not with a generic answer in a translation
func (m *Map) check() error {
	ck := &mapCheck{m: m}
	// going over the clouds, invoking cloud to check each, its defined below
	for i := range m.Clouds {
		ck.cloud(&m.Clouds[i])
	}
	// going over the platforms, invoking platform to check each, with seen holding the names and codes taken so far, its defined below
	seen := map[string]string{}
	for i := range m.Platforms {
		ck.platform(&m.Platforms[i], seen)
	}
	// invoking Policies.check for the policy table, its defined in policies.go
	ck.errs = append(ck.errs, m.Policies.check()...)
	// invoking checkFeatures for the feature table, its defined in features.go
	ck.errs = append(ck.errs, checkFeatures(m.Features)...)
	ck.errs = append(ck.errs, checkPermissions(m.Permissions)...)
	if len(ck.errs) > 0 {
		return errors.New("capability map: " + strings.Join(ck.errs, "; "))
	}
	return nil
}

// mapCheck collects what check finds wrong in a map, in the order its found
type mapCheck struct {
	m    *Map
	errs []string
}

// bad notes one thing wrong at where
func (ck *mapCheck) bad(where, format string, args ...any) {
	ck.errs = append(ck.errs, where+": "+fmt.Sprintf(format, args...))
}

// strategy notes a setting of kind thats set to a strategy SetDrift doesnt know
func (ck *mapCheck) strategy(where, kind, v string) {
	if !slices.Contains(strategies[kind], v) {
		ck.bad(where, "%s is %q, which must be one of %s", kind, v, strings.Join(strategies[kind], ", "))
	}
}

// cloud checks one cloud's required settings and strategies, and compiles its registry host and secret name patterns
func (ck *mapCheck) cloud(c *Cloud) {
	w := "clouds/" + c.ID
	if c.ID == "" || c.ID == None || c.Name == "" {
		ck.bad(w, "id and name are required, and the id can't be %s", None)
	}
	id := c.Identity
	ck.strategy(w, "identity.federation", id.Federation)
	ck.strategy(w, "identity.trust", id.Trust)
	if id.Federation != None && id.Annotation == "" {
		ck.bad(w, "identity.annotation is required with a federation")
	}
	if id.Federation == ProjectedToken {
		if ck.m.For(id.Webhook) == nil || id.Audience == "" || id.TokenDir == "" || id.TokenFile == "" || len(id.Env) == 0 {
			ck.bad(w, "a %s federation needs webhook (a platform), audience, tokenDir, tokenFile and env", ProjectedToken)
		}
	}
	c.Registry.hostPatterns = nil
	for _, h := range c.Registry.Hosts {
		re, err := regexp.Compile(h)
		if err != nil {
			ck.bad(w, "registry host %q: %s", h, redact.Scrub(err))
			continue
		}
		c.Registry.hostPatterns = append(c.Registry.hostPatterns, re)
	}
	if len(c.Registry.Hosts) > 0 && (c.Registry.Login.User == "" || c.Registry.Login.Password == "") {
		ck.bad(w, "registry.login needs user and password")
	}
	ck.strategy(w, "secretManager.format", c.SecretManager.Format)
	if c.SecretManager.Format != None && c.SecretManager.Provider == "" {
		ck.bad(w, "secretManager.provider is required with a format")
	}
	if cs := c.SecretManager.NameCharacters; cs != "" {
		re, err := regexp.Compile("[^" + cs + "]")
		if err != nil {
			ck.bad(w, "secretManager.nameCharacters %q: %s", cs, redact.Scrub(err))
		}
		c.SecretManager.notAllowed = re
	}
	ck.strategy(w, "buckets", c.Buckets)
}

// platform checks one platform's required settings and strategies, that its names and code are taken by no platform in seen, and its translation settings
func (ck *mapCheck) platform(p *Platform, seen map[string]string) {
	w := "platforms/" + string(p.Distribution)
	if p.Distribution == "" || p.Name == "" || p.Code == "" || len(p.Variants) == 0 {
		ck.bad(w, "distribution, name, code and variants are required")
	}
	for _, n := range append([]string{string(p.Distribution), "code " + p.Code}, p.Aliases...) {
		if other, dup := seen[n]; dup {
			ck.bad(w, "%s is also %s's", n, other)
		}
		seen[n] = string(p.Distribution)
	}
	if p.Cloud != None && ck.m.Cloud(p.Cloud) == nil {
		ck.bad(w, "cloud is %q, which must be a cloud under clouds/ or %s", p.Cloud, None)
	}
	tr := p.Translate
	if tr.Dir == "" || tr.DiskName == "" || tr.OIDCIssuerCommand == "" || tr.NetworkPolicy.HowToEnforce == "" {
		ck.bad(w, "translate needs dir, diskName, oidcIssuerCommand and networkPolicy.howToEnforce")
	}
	// invoking shapeLabels for the node shape labels, its defined below
	ck.shapeLabels(w, p)
	// going through the node classes, checking each names its kind, a variant the platform has and what to check
	for _, c := range tr.Nodes.NodeClasses {
		if c.Group == "" || c.Kind == "" || c.Check == "" || (c.Variant != "" && p.Variant(c.Variant) == nil) {
			ck.bad(w, "node class %s/%s needs a group, kind, check and a variant the platform has", c.Group, c.Kind)
		}
	}
	// going through the read ConfigMaps, checking each names a variant the platform has
	for _, c := range p.ReadConfigMaps {
		if c.Variant != "" && p.Variant(c.Variant) == nil {
			ck.bad(w, "read ConfigMap %s names variant %q, which the platform doesn't have", c.Name, c.Variant)
		}
	}
	ck.strategy(w, "translate.images", tr.Images.Strategy)
	ck.strategy(w, "translate.createCommand", tr.CreateCommand)
	// invoking storageTiers for the tiers the storage tiers name, its defined below
	ck.storageTiers(w, tr.Storage)
}

// shapeLabels goes through p's shape labels, checking each says what it holds and compiling a family label's pattern
func (ck *mapCheck) shapeLabels(w string, p *Platform) {
	for j := range p.Translate.Nodes.ShapeLabels {
		l := &p.Translate.Nodes.ShapeLabels[j]
		if l.Key == "" || !slices.Contains([]string{ShapeCPU, ShapeMemory, ShapeFamily}, l.Of) || (l.Variant != "" && p.Variant(l.Variant) == nil) {
			ck.bad(w, "shape label %q needs a key, of as %s, %s or %s, and a variant the platform has", l.Key, ShapeCPU, ShapeMemory, ShapeFamily)
			continue
		}
		if (l.Of == ShapeFamily) != (l.FamilyOf != "") {
			ck.bad(w, "shape label %s needs familyOf only when its of is %s", l.Key, ShapeFamily)
			continue
		}
		if l.FamilyOf != "" {
			re, err := regexp.Compile(l.FamilyOf)
			if err != nil || re.NumSubexp() < 1 {
				ck.bad(w, "shape label %s's familyOf %q must compile with a group: %s", l.Key, l.FamilyOf, redact.Scrub(err))
				continue
			}
			l.familyPattern = re
		}
	}
}

// storageTiers checks that every tier a storage tier promotes to or falls back to is one of the platform's
func (ck *mapCheck) storageTiers(w string, storage []StorageTier) {
	tiers := map[string]bool{}
	for _, st := range storage {
		tiers[st.Tier] = true
	}
	for _, st := range storage {
		for _, ref := range []string{st.Promote, st.Fallback} {
			if ref != "" && !tiers[ref] {
				ck.bad(w, "storage tier %s names tier %s, which the platform doesn't have", st.Tier, ref)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
