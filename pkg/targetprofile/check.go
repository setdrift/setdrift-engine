// checks a target profile against the capability map, every value one the target platform can have, so a profile is refused on load and never misread by a translation

package targetprofile

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/validate/content"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// the tier a shared claim uses, its default is apart from the block tiers' one, as in the capability map
const sharedTier = "shared-file"

// the shapes of an account and a cloud identity on each cloud, by the capability map's cloud id
var (
	accounts = map[string]*regexp.Regexp{
		"aws":   regexp.MustCompile(`^\d{12}$`),
		"gcp":   regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`),
		"azure": regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`),
	}
	accountWords = map[string]string{"aws": "a 12-digit AWS account ID", "gcp": "a Google Cloud project ID", "azure": "an Azure subscription ID"}
	identities   = map[string]*regexp.Regexp{
		"aws":   regexp.MustCompile(`^(role/[\w+=,.@/-]+|arn:aws[a-z-]*:iam::\d{12}:role/[\w+=,.@/-]+)$`),
		"gcp":   regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`),
		"azure": accounts["azure"],
	}
	identityWords = map[string]string{"aws": "an IAM role, role/<name> or its ARN", "gcp": "a Google service account's email", "azure": "a managed identity's client ID"}
	region        = regexp.MustCompile(`^[a-z][a-z0-9-]*[a-z0-9]$`)
	// a registry host with an optional port and path, like 123456789012.dkr.ecr.us-east-1.amazonaws.com or us-docker.pkg.dev/acme-prod
	registry = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:\d+)?(/[a-z0-9._-]+)*$`)
	// an object exception's key, Kind/namespace/name or Kind/name
	objectKey = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*/`)
)

// problems collects what a profile gets wrong, so the user fixes it all in one go
type problems []string

// add takes where in the profile and what's wrong, and records it
func (ps *problems) add(where, format string, args ...any) {
	*ps = append(*ps, where+": "+fmt.Sprintf(format, args...))
}

// check takes the profile's bytes and the capability map, and gives back every problem found as one error, nil when there's none
func (p *Profile) check(b []byte, m *capability.Map) error {
	var ps problems
	// checking the header, a profile of another version or kind isnt read as this one
	if p.APIVersion != APIVersion || p.Kind != Kind {
		ps.add("apiVersion and kind", "must be %s and %s, not %q and %q", APIVersion, Kind, p.APIVersion, p.Kind)
	}
	// checking if the profile is named, the name goes into every translation made with it
	if errs := validation.IsDNS1123Subdomain(p.Metadata.Name); len(errs) > 0 {
		ps.add("metadata.name", "must be a Kubernetes name, not %q", p.Metadata.Name)
	}
	// invoking secretValues to refuse a profile holding a secret value, its defined below
	ps = append(ps, secretValues(b)...)
	d, ok := m.Distribution(p.Target.Platform)
	// checking if the target's platform is one the map knows, if not the rest of the target cant be checked
	if !ok {
		ps.add("target.platform", "must be %s (or %s), not %q", m.Names("or"), m.AliasNames(), p.Target.Platform)
		return ps.err()
	}
	pl := m.For(d)
	cloud := m.CloudOf(d)
	// invoking checkTarget and checkMap for the target and map parts, theyre defined below
	ps.checkTarget(&p.Target, pl, cloud)
	// checking if a load balancer class is named that isnt the platform's own, nothing on its clusters would serve it
	if c := p.Target.LoadBalancerClass; c != "" && c != NoLoadBalancerClass && !slices.Contains(m.LoadBalancerClassOwners(c), d) {
		ps.add("target.loadBalancerClass", "must be %s or a load balancer class %s serves, not %q", NoLoadBalancerClass, pl.Name, c)
	}
	// checking if the class is another kind of cluster's than the profile's variant, like Auto Mode's on a standard EKS cluster, if so the Services would stay Pending
	if v := pl.Variant(p.Target.Variant); v != nil && p.Target.Variant != "" {
		own := cmp.Or(v.LoadBalancerClass, pl.Translate.LoadBalancer.Class)
		for _, o := range pl.Variants {
			if c, theirs := p.Target.LoadBalancerClass, cmp.Or(o.LoadBalancerClass, pl.Translate.LoadBalancer.Class); o.Name != v.Name && theirs != "" && c == theirs && c != own {
				ps.add("target.loadBalancerClass", "%s is the %s variant's class, and nothing on a %s cluster serves it. Name %s, or the variant whose class it is", c, o.Name, v.Name, cmp.Or(own, NoLoadBalancerClass))
			}
		}
	}
	ps.checkMap(&p.Map, &p.Target, cloud)
	ps.checkObjects(p.Objects)
	return ps.err()
}

// checkTarget takes the target part, its platform and cloud, and records what the platform cant have
func (ps *problems) checkTarget(t *Target, pl *capability.Platform, cloud *capability.Cloud) {
	// invoking checkNetwork for the ranges, its defined below
	ps.checkNetwork(t.Network, pl)
	// checking if a variant is named that the platform doesnt come in
	if t.Variant != "" && pl.Variant(t.Variant) == nil {
		ps.add("target.variant", "%s comes as %s, not %q", pl.Name, strings.Join(pl.VariantNames(), ", "), t.Variant)
	}
	// checking if the region is named and isnt shaped like one
	if t.Region != "" && !IsRegion(t.Region) {
		ps.add("target.region", "%q isn't a region name, like us-east-1", t.Region)
	}
	// checking if the account is named and isnt shaped like the cloud's
	if re := accounts[cloud.ID]; t.Account != "" && re != nil && !re.MatchString(t.Account) {
		ps.add("target.account", "must be %s, not %q", accountWords[cloud.ID], t.Account)
	}
	var tiers []string
	// a tier can have more than one entry, one per provisioner that reads it its own way, so each is named once
	for _, st := range pl.Translate.Storage {
		if !slices.Contains(tiers, st.Tier) {
			tiers = append(tiers, st.Tier)
		}
	}
	var defaults []string
	// going through the tiers in order, so the problems come out the same every time
	for _, tier := range slices.Sorted(maps.Keys(t.Storage)) {
		st := t.Storage[tier]
		// checking if the platform has the tier
		if !slices.Contains(tiers, tier) {
			ps.add("target.storage."+tier, "%s has no storage tier %q, its tiers are %s", pl.Name, tier, strings.Join(tiers, ", "))
		}
		// checking if the class is a name a StorageClass can have
		if errs := validation.IsDNS1123Subdomain(st.Class); len(errs) > 0 {
			ps.add("target.storage."+tier+".class", "must be a StorageClass name, not %q", st.Class)
		}
		// checking if its a block tier's default, the shared tier has a default of its own
		if st.Default && tier != sharedTier {
			defaults = append(defaults, tier)
		}
	}
	// checking if more than one block tier claims the default, a claim with no class would have two
	if len(defaults) > 1 {
		ps.add("target.storage", "only one tier can be the default, %s all say default: true", strings.Join(defaults, ", "))
	}
	// checking if the target is said to have no default class while a tier says its class is the default
	if t.NoDefaultClass && len(defaults) > 0 {
		ps.add("target.noDefaultClass", "says the target has no default StorageClass, but target.storage.%s says default: true", defaults[0])
	}
	// checking each ingress class named is a name an IngressClass can have
	if in := t.Ingress; in != nil {
		for k, v := range map[string]string{"className": in.ClassName, "internalClass": in.InternalClass, "externalClass": in.ExternalClass} {
			if errs := validation.IsDNS1123Subdomain(v); v != "" && len(errs) > 0 {
				ps.add("target.ingress."+k, "must be an IngressClass name, not %q", v)
			}
		}
	}
	// checking if the registry is named, if so it must be a registry on the target's cloud
	if t.Registry != "" {
		host, _, _ := strings.Cut(t.Registry, "/")
		switch {
		case !registry.MatchString(t.Registry):
			ps.add("target.registry", "%q isn't a registry host, like 123456789012.dkr.ecr.us-east-1.amazonaws.com", t.Registry)
		case cloud != nil && len(cloud.Registry.Hosts) > 0 && !matches(cloud, host):
			ps.add("target.registry", "%s isn't %s's registry, so %s nodes can't pull from it as the profile says", host, cloud.Name, pl.Name)
		}
	}
}

// checkMap takes the map part, the target part and the target's cloud, and records what isnt a value the target can have
func (ps *problems) checkMap(mp *Map, t *Target, cloud *capability.Cloud) {
	for _, from := range slices.Sorted(maps.Keys(mp.StorageClasses)) {
		to := mp.StorageClasses[from]
		w := "map.storageClasses." + from
		// checking if the source name is a StorageClass name
		if errs := validation.IsDNS1123Subdomain(from); len(errs) > 0 {
			ps.add(w, "%q isn't a StorageClass name", from)
		}
		// checking if the target value is keep or a StorageClass name
		if errs := validation.IsDNS1123Subdomain(to); to != Keep && len(errs) > 0 {
			ps.add(w, "must be a StorageClass name or %s, not %q", Keep, to)
		}
	}
	for _, from := range slices.Sorted(maps.Keys(mp.Registries)) {
		to := mp.Registries[from]
		w := "map.registries." + from
		// checking if the source is a registry host
		if !registry.MatchString(from) {
			ps.add(w, "%q isn't a registry host", from)
		}
		// checking if the target value is target, keep or a registry host
		host, _, _ := strings.Cut(to, "/")
		switch {
		case to != TargetValue && to != Keep && !registry.MatchString(to):
			ps.add(w, "must be a registry host, %s or %s, not %q", TargetValue, Keep, to)
		// checking if target has a registry to point at
		case to == TargetValue && t.Registry == "":
			ps.add(w, "says %s, but target.registry names no registry", TargetValue)
		// checking if a registry host is the target cloud's, which its nodes pull from
		case to != TargetValue && to != Keep && cloud != nil && len(cloud.Registry.Hosts) > 0 && !matches(cloud, host):
			ps.add(w, "%s isn't %s's registry, so the target's nodes can't pull from it", host, cloud.Name)
		}
	}
	for _, sa := range slices.Sorted(maps.Keys(mp.Identities)) {
		to := mp.Identities[sa]
		w := "map.identities." + sa
		ns, name, ok := strings.Cut(sa, "/")
		// checking if the key names a ServiceAccount as namespace/name
		if !ok || len(validation.IsDNS1123Label(ns)) > 0 || len(validation.IsDNS1123Subdomain(name)) > 0 {
			ps.add(w, "must name a ServiceAccount as namespace/name")
		}
		// checking if the identity is keep, none, or shaped like the target cloud's
		re := identities[cloudID(cloud)]
		switch {
		case to != Keep && to != None && re != nil && !re.MatchString(to):
			ps.add(w, "must be %s, %s or %s, not %q", identityWords[cloudID(cloud)], Keep, None, to)
		// checking if a short IAM role has the account its ARN needs
		case cloudID(cloud) == "aws" && strings.HasPrefix(to, "role/") && t.Account == "":
			ps.add(w, "%s needs target.account for its ARN, or give the role's whole ARN", to)
		}
	}
	for _, from := range slices.Sorted(maps.Keys(mp.NodePools)) {
		to := mp.NodePools[from]
		w := "map.nodePools." + from
		// checking if both names are label values, a pool label's value is its pool's name
		if errs := content.IsLabelValue(from); from == "" || len(errs) > 0 {
			ps.add(w, "%q isn't a node pool name", from)
		}
		if errs := content.IsLabelValue(to); to == "" || len(errs) > 0 {
			ps.add(w, "must be a node pool name, not %q", to)
		}
	}
}

// checkObjects takes the object exceptions and records a key that doesnt name one object, or an exception with nothing in it
func (ps *problems) checkObjects(objs map[string]Object) {
	for _, k := range slices.Sorted(maps.Keys(objs)) {
		w := "objects." + k
		parts := strings.Split(k, "/")
		// checking if its Kind/name or Kind/namespace/name with a kind that starts upper case
		if !objectKey.MatchString(k) || len(parts) < 2 || len(parts) > 3 || slices.Contains(parts, "") {
			ps.add(w, "must name one object as Kind/namespace/name, or Kind/name when it isn't namespaced")
			continue
		}
		o := objs[k]
		// checking if the exception sets or keeps anything
		if len(o.Set) == 0 && len(o.Keep) == 0 {
			ps.add(w, "has neither set nor keep, give it one")
		}
		// checking each path is a dotted path, and none is both set and kept
		for _, path := range append(slices.Sorted(maps.Keys(o.Set)), o.Keep...) {
			if path == "" || strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") || strings.Contains(path, "..") {
				ps.add(w, "%q isn't a dotted path, like spec.storageClassName", path)
			}
		}
		for _, path := range o.Keep {
			if _, both := o.Set[path]; both {
				ps.add(w, "%s is both set and kept, give it one", path)
			}
		}
	}
}

// secretValues takes the profile's bytes and gives back a problem for each value that looks like a secret, a profile holds names and never values
func secretValues(b []byte) problems {
	var v any
	// checking if it parses as plain YAML, it did as a profile so this only fails on a bug
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil
	}
	// invoking redact.ProfileValues to find secret values the way manifests are checked, keeping only Config Sync's commit, its defined in pkg/redact/settings.go
	_, paths := redact.ProfileValues(v)
	var ps problems
	for _, path := range paths {
		ps.add(path, "looks like a secret value, a target profile holds names, never secret values, so it isn't read")
	}
	return ps
}

// err takes the problems and gives back one error listing them, nil when there are none
func (ps problems) err() error {
	if len(ps) == 0 {
		return nil
	}
	return errors.New(fmt.Sprintf("%d %s:\n  - ", len(ps), map[bool]string{true: "problem", false: "problems"}[len(ps) == 1]) + strings.Join(ps, "\n  - "))
}

// matches tells if a host is one of the cloud's registry hosts
func matches(c *capability.Cloud, host string) bool {
	_, ok := c.Registry.Match(host)
	return ok
}

// cloudID gives back a cloud's id, empty for no cloud
func cloudID(c *capability.Cloud) string {
	if c == nil {
		return ""
	}
	return c.ID
}

// plainError takes an error from the yaml library and rewords it, since the library speaks of JSON as it converts YAML to JSON first
func plainError(err error) string {
	msg := redact.Scrub(err)
	// checking if its a key the profile shouldnt have, if so it names the key
	// only an error that starts with it counts, a key holding the same words in another error is never shown
	if rest, ok := strings.CutPrefix(msg, `error unmarshaling JSON: while decoding JSON: json: unknown field "`); ok {
		key := strings.SplitN(rest, `"`, 2)[0]
		return fmt.Sprintf("it has an unknown key %q, a profile has apiVersion, kind, metadata, target, map and objects (check the spelling)", key)
	}
	// invoking redact.ParseLine to say where, never the library's text, which can quote a value, its defined in pkg/redact/parse.go
	if line := redact.ParseLine(err); line > 0 {
		return fmt.Sprintf("it isn't readable YAML at line %d (content left out of this error, as it may hold secrets)", line)
	}
	return "it isn't readable YAML (content left out of this error, as it may hold secrets)"
}

// checkNetwork takes the target's network part and its platform, and records a choice that isnt one and a range the platform cant have
func (ps *problems) checkNetwork(n *Network, pl *capability.Platform) {
	if n == nil {
		return
	}
	if n.Ranges != "" && n.Ranges != KeepRanges && n.Ranges != AssignRanges {
		ps.add("target.network.ranges", "must be %s or %s, not %q", KeepRanges, AssignRanges, n.Ranges)
	}
	lim := pl.Translate.Network
	// checking if a pod range is named for a platform whose pods take node addresses, if so theres none to set
	if n.Pods != "" && lim.PodsFromNodes {
		ps.add("target.network.pods", "%s pods take addresses from the node network, so there's no pod range to set", pl.Name)
	} else if n.Pods != "" {
		if err := lim.Pods.Check(n.Pods); err != nil {
			ps.add("target.network.pods", "%s, on %s", redact.Scrub(err), pl.Name)
		}
	}
	if n.Services != "" {
		if err := lim.Services.Check(n.Services); err != nil {
			ps.add("target.network.services", "%s, on %s", redact.Scrub(err), pl.Name)
		}
	}
}

// IsRegion reports if s is shaped like a cloud region, like us-east-1 or eastus2, as the profile's target.region must be
func IsRegion(s string) bool {
	return region.MatchString(s)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
