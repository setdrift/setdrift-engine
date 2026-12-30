// reads what a StorageClass, a Service or an Ingress is by the platforms' settings, a class's storage tier and a load balancer's exposure, which translate and diff both go by

package capability

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// TierOf takes a StorageClass's provisioner and parameters and gives back the storage tier its disks are, with the platform's entry for it, empty when no platform's tier matches
// a class that sets a parameter twice, under names that are the same without regard to case, with different values, like replication-type and Replication-Type, can't be read, so its empty, and whats asked about isn't a guess
func (m *Map) TierOf(prov string, params map[string]string) (string, *StorageTier) {
	// invoking conflicting for a parameter set twice with different values, its defined below
	if conflicting(params) {
		return "", nil
	}
	// going through every platform's tiers, in the map's order
	for i := range m.Platforms {
		for j := range m.Platforms[i].Translate.Storage {
			st := &m.Platforms[i].Translate.Storage[j]
			if !slices.Contains(st.Provisioners, prov) {
				continue
			}
			// invoking Param to read the tier's parameter without regard to case, its defined below
			v, ok := Param(params, st.Parameter)
			switch {
			case st.Parameter == "":
				return st.Tier, st
			case ok && slices.ContainsFunc(st.Values, func(x string) bool { return strings.EqualFold(x, v) }):
				return st.Tier, st
			case !ok && st.Default:
				return st.Tier, st
			}
		}
	}
	return "", nil
}

// paramKey gives back a parameter's name as Param compares it, lowercased, with Azure's storageaccounttype read as skuName, its other name
func paramKey(name string) string {
	k := strings.ToLower(name)
	if k == "storageaccounttype" {
		return "skuname"
	}
	return k
}

// Conflicting tells if a StorageClass's parameters hold names that are the same without regard to case but hold different values, like skuName and skuname, so its kind of storage can't be read
func Conflicting(params map[string]string) bool {
	return conflicting(params)
}

// conflicting tells if parameters set one name twice, the same as Param reads names, with different values
func conflicting(params map[string]string) bool {
	seen := map[string]string{}
	for k, v := range params {
		if w, ok := seen[paramKey(k)]; ok && w != v {
			return true
		}
		seen[paramKey(k)] = v
	}
	return false
}

// Param reads a StorageClass parameter without regard to case, Azure's skuName is also written skuname and storageaccounttype, either way round
// names that are the same this way but hold different values, like skuName and skuname, can't be read, so its not found, and whats asked about isn't a guess
func Param(params map[string]string, name string) (string, bool) {
	var got string
	found := false
	for k, v := range params {
		if paramKey(k) == paramKey(name) {
			// checking if another name read this way holds another value, if so it can't be read
			if found && v != got {
				return "", false
			}
			got, found = v, true
		}
	}
	return got, found
}

// SameParams tells if two StorageClasses' parameters are the same, the names as Param reads them, without regard to case and with storageaccounttype as skuName, and the values exactly
func SameParams(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	// going through each side's names, each must name a value of the other side's, so neither holds a name the other doesn't
	for _, pair := range [][2]map[string]string{{a, b}, {b, a}} {
		for k, v := range pair[0] {
			if w, ok := Param(pair[1], k); !ok || w != v {
				return false
			}
		}
	}
	return true
}

// Components is what a reading knows of the source cluster's components, Known false when it knows nothing, like a manifest directory with no snapshot, else Names are the ones its profile lists
type Components struct {
	Known bool
	Names []string
	// live says the Service is read as it runs, so its type's controller isn't asked about, the components aren't really known
	live bool
}

// ServiceExposure reads a live load balancer Service's exposure, invoking SourceExposure, its defined below, with the components taken as known and none of them a class mutator
// a live Service already carries the class a mutating webhook gave it, so no webhook is left to change it
func (m *Map) ServiceExposure(cls string, ann map[string]string, from platform.Distribution) (exposure, source string) {
	x, by, _ := m.SourceExposure(cls, ann, from, Components{Known: true, live: true})
	return x, by
}

// keyHit is an exposure key a Service carries, with the platform it belongs to, its value and what the value reads
type keyHit struct {
	pl   *Platform
	key  ExposureKey
	v, x string
}

// hits takes a platform's exposure keys and a Service's annotations and gives back the keys it carries, in the platform's order
func hits(pl *Platform, keys []ExposureKey, ann map[string]string) []keyHit {
	var out []keyHit
	for _, k := range keys {
		if v, ok := ann[k.Annotation]; ok {
			out = append(out, keyHit{pl: pl, key: k, v: v, x: k.read(v)})
		}
	}
	return out
}

// went writes what the keys carried say, for what a reading went by
func went(hs []keyHit) string {
	by := make([]string, len(hs))
	for i, h := range hs {
		by[i] = h.key.Annotation + ": " + h.v
	}
	return strings.Join(by, ", ")
}

// keyNames writes the keys carried for a reason, joined by and
func keyNames(hs []keyHit) string {
	ks := make([]string, len(hs))
	for i, h := range hs {
		ks[i] = h.key.Annotation
	}
	return strings.Join(ks, " and ")
}

// agree takes the keys carried and gives back the one reading they share, or why there's none, a value no key knows, one that differs only in case on a key read as written, or keys that disagree
func agree(hs []keyHit) (string, string) {
	for _, h := range hs {
		if h.x != "" {
			continue
		}
		// checking if the value differs from one the key knows only in case, on a key the cloud reads as written, if so the reason says so
		if h.key.Exact {
			for _, known := range append(slices.Clone(h.key.InternalValues), h.key.ExternalValues...) {
				if strings.EqualFold(known, h.v) {
					return "", fmt.Sprintf("Its annotation %s is %q, which differs from %q only in case. %s reads the value only as written, so SetDrift won't guess its exposure", h.key.Annotation, h.v, known, h.pl.Name)
				}
			}
		}
		return "", "Its annotation " + h.key.Annotation + " is " + value(h.v) + ", a value SetDrift doesn't know"
	}
	for _, h := range hs {
		if h.x != hs[0].x {
			return "", "Its annotations " + keyNames(hs) + " disagree, one says internal and another external"
		}
	}
	return hs[0].x, ""
}

// SourceExposure reads a load balancer Service's exposure, internal or external, from its class and annotations on the platform that owns them, else by the rules of platform from, and says what it went by
// the exposure is empty, a decision, when an exposure annotation has a value it doesn't know, two of them disagree, or nothing positively says public: an internal load balancer must never be guessed public
// why is then the reason, a sentence for people, empty when theres an exposure
// comps are the source's components, a Service that would take the public default is a decision when a class mutator, like the AWS Load Balancer Controller's webhook, may give it an internal class on the target
func (m *Map) SourceExposure(cls string, ann map[string]string, from platform.Distribution, comps Components) (exposure, source, why string) {
	src := m.For(from)
	// checking if the Service names a class, if so only that class's controller decides, Kubernetes' service controller leaves a Service naming any class alone, and GKE's gives the class precedence over its annotations
	if cls != "" {
		// invoking classExposure, its defined below
		return m.classExposure(cls, ann, src)
	}
	// invoking noClassExposure for the reading without a class, its defined below
	x, by, why := m.noClassExposure(ann, src)
	if x == "" || src == nil {
		return x, by, why
	}
	// checking if the type hands the Service to a controller the source is known not to run, with no class mutator running to give it a class, if so nothing built its load balancer there and an external reading is a decision
	if lb := &src.Translate.LoadBalancer; x == "external" && comps.Known && !comps.live && !slices.ContainsFunc(lb.Mutators, func(mu ClassMutator) bool { return slices.Contains(comps.Names, mu.Component) }) {
		if t, v, ok := lb.TypeOf(ann); ok && t != nil && t.Controller != "" && !slices.Contains(comps.Names, t.Controller) {
			return "", lb.Types.Annotation + ": " + v + ", which " + t.Controller + " serves, and the source doesn't run it",
				"Its annotation " + lb.Types.Annotation + " is " + value(v) + ", which hands it to " + t.Controller + ". The source doesn't run it, so nothing built its load balancer there"
		}
	}
	// going through the source's class mutators, checking if one may run, the profile lists it or the components aren't known, if so it may give the Service its class, and that class's reading must agree
	// the Load Balancer Controller's class reads the scheme and its legacy key, Auto Mode's the scheme only, so a Service the legacy provider makes public may come out internal
	for _, mu := range src.Translate.LoadBalancer.Mutators {
		if comps.Known && !slices.Contains(comps.Names, mu.Component) {
			continue
		}
		if cx, _, _ := m.classExposure(mu.Class, ann, src); cx == x {
			continue
		}
		if comps.Known {
			return "", "the source runs " + mu.Component + ", which gives a Service naming no class " + mu.Class + ", which reads it otherwise",
				"The source runs " + mu.What + ", which gives a Service with no class the class " + mu.Class + ". That class reads its annotations differently, internal unless a scheme says otherwise"
		}
		return "", "the source may run " + mu.Component + ", which gives a Service naming no class " + mu.Class + ", which reads it otherwise",
			"The export didn't read the whole cluster, so SetDrift can't tell if " + mu.What + " runs there. If it does, it gives a Service with no class the class " + mu.Class + ", which is internal unless a scheme says otherwise"
	}
	return x, by, why
}

// IdleSource is a load balancer a Service may have had on a platform, for its idle timeout
type IdleSource struct {
	Platform *Platform
	IdleController
}

// IdleControllers takes a Service's class and annotations on platform from, and gives back the load balancers it may have had there, by the same class, type and class mutator reading as its exposure
// more than one means the export can't tell which built it, none that SetDrift doesn't know the controller
// with no source platform only a class or type that positively names one counts
func (m *Map) IdleControllers(cls string, ann map[string]string, from platform.Distribution, comps Components) []IdleSource {
	src := m.For(from)
	var out []IdleSource
	for i := range m.Platforms {
		pl := &m.Platforms[i]
		lb := &pl.Translate.LoadBalancer
		if (src != nil && pl.Distribution != src.Distribution) || lb.IdleTimeout == nil {
			continue
		}
		typ := ""
		if lb.Types != nil {
			typ = ann[lb.Types.Annotation]
		}
		// checking if no controller names the type, if so the platform's own provider takes it as it takes none, as EKS's builds a Classic Load Balancer
		if !slices.ContainsFunc(lb.IdleTimeout.Controllers, func(c IdleController) bool { return slices.Contains(c.Types, typ) }) {
			typ = ""
		}
		// classes are the ones a mutator's webhook may have given a Service naming none
		var classes []string
		if src != nil && cls == "" {
			for _, mu := range lb.Mutators {
				if !comps.Known || slices.Contains(comps.Names, mu.Component) {
					classes = append(classes, mu.Class)
				}
			}
		}
		for _, c := range lb.IdleTimeout.Controllers {
			var serves bool
			switch {
			case cls != "":
				serves = slices.Contains(c.Classes, cls)
			case src == nil:
				serves = typ != "" && slices.Contains(c.Types, typ)
			default:
				serves = slices.Contains(c.Types, typ) || slices.ContainsFunc(classes, func(cl string) bool { return slices.Contains(c.Classes, cl) })
			}
			if serves {
				out = append(out, IdleSource{Platform: pl, IdleController: c})
			}
		}
	}
	return out
}

// noClassExposure reads the exposure of a Service naming no class on source src, nil when theres no platform to go by, by the source's own keys and its default, and gives back the exposure, what it went by and, for a decision, why
// on a known source only its own controller's keys count, another cloud's key, internal or external, is one the source ignored, so it built the load balancer without it
// making it private on the target would break the clients that reached it, so the source's behavior is kept, ForeignExposureKeys names the keys left out
// with no platform to go by every cloud's keys count, an internal one from any cloud is the safe reading
// https://github.com/kubernetes/cloud-provider-gcp/blob/v37.3.18/providers/gce/gce_annotations.go#L115-L139
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/azure_loadbalancer.go#L4326-L4332
func (m *Map) noClassExposure(ann map[string]string, src *Platform) (exposure, source, why string) {
	var hs []keyHit
	for i := range m.Platforms {
		pl := &m.Platforms[i]
		// checking if the platform is another cloud's on a known source, if so its keys are skipped, the source's controller never reads them
		if src != nil && pl.Distribution != src.Distribution {
			continue
		}
		// going through the platform's exposure annotations, its current one first, then the older ones it still reads
		hs = append(hs, hits(pl, pl.Translate.LoadBalancer.ExposureKeys(), ann)...)
	}
	// checking if any exposure annotation was found, if so they must all read the same, invoking agree, its defined above
	if len(hs) > 0 {
		x, why := agree(hs)
		if why != "" {
			return "", went(hs), why
		}
		// checking if theres no platform to go by, if so an external reading is a decision, with no source cloud no key is positively its own
		if x == "external" && src == nil {
			return "", went(hs) + ", with no source platform to say its key is the one that counts", unknownSource(keyNames(hs))
		}
		return x, went(hs), ""
	}
	// with no platform to go by, internal is the safe reading: a public load balancer is a choice to make, not to fall into
	if src == nil {
		return "internal", "no platform to go by, so the safe reading", ""
	}
	lb := &src.Translate.LoadBalancer
	def, by := lb.Default, src.Name+"'s default"
	// checking if a Service naming no class picks its provisioner by type, if so its that provisioner's default, and a type the rules don't know is a decision
	if t, v, ok := lb.TypeOf(ann); ok {
		if t == nil {
			return "", lb.Types.Annotation + ": " + v + ", a type SetDrift doesn't know", "Its annotation " + lb.Types.Annotation + " is " + value(v) + ", a load balancer type SetDrift doesn't know"
		}
		def, by = t.Default, "the default of "+src.Name+"'s "+lb.Types.Annotation+": "+v
	}
	if def == "internal" {
		return def, by, ""
	}
	// checking if the Service carries a key of the source's load balancer family the rules don't know, if so its a decision and never a public default
	// a setting known to leave the exposure alone, like a health check or cross-zone balancing, doesn't count, so only a spelling SetDrift has never seen, or one held out on purpose, stops the default
	if k := lb.UnknownKey(ann); k != "" {
		// invoking redact.Label to show a key that looks like a secret as its stand-in, as the diff's field path does, its defined in pkg/redact/label.go
		shown := redact.Label(k)
		// invoking held for what a key left out on purpose does, its defined below
		if what := lb.held(k); what != "" {
			return "", shown + ": " + ann[k] + ", which SetDrift holds out of the settings", "It carries " + shown + ", which " + what + ", so SetDrift won't guess its exposure"
		}
		return "", shown + ": " + ann[k] + ", a load balancer annotation SetDrift doesn't know", "It carries " + shown + ", a load balancer annotation SetDrift doesn't know"
	}
	if def == "" {
		return "internal", "no default on " + src.Name + ", so the safe reading", ""
	}
	return def, by, ""
}

// value writes an annotation's value for a reason, quoted, or empty when its empty
func value(v string) string {
	if v == "" {
		return "empty"
	}
	return fmt.Sprintf("%q", v)
}

// unknownSource says why an external reading of what is a decision when the source's platform isn't known
func unknownSource(what string) string {
	return "The export doesn't say which cloud it came from, so SetDrift can't trust " + what + " to make it public"
}

// classExposure reads the exposure of a Service naming class cls on source src, nil when theres no platform to go by, by that class's controller alone, and gives back the exposure, what it went by and, for a decision, why
// a class with keys in ClassKeys, like EKS's, reads those keys and no others, falling back to the class's default, any other known class takes its default and ignores annotations, and a class SetDrift doesn't know is a decision
// an external reading counts only when the class is the source's own, another cloud's controller never builds the source's load balancer, and with no source no class is positively its own
// an internal reading of another cloud's class counts, nothing on the source built a load balancer for that class, so theres no public one to keep and the safe side stands
func (m *Map) classExposure(cls string, ann map[string]string, src *Platform) (string, string, string) {
	for i := range m.Platforms {
		pl := &m.Platforms[i]
		lb := &pl.Translate.LoadBalancer
		d, ok := lb.ClassDefaults[cls]
		if !ok {
			continue
		}
		x, by, what := d, "the default of "+pl.Name+"'s class "+cls, "the class "+cls
		// checking if the class's controller reads exposure keys, if so the keys it reads that are set decide, they must all read the same, invoking agree, its defined above
		if read := lb.ClassKeys[cls]; len(read) > 0 {
			keys := slices.DeleteFunc(lb.ExposureKeys(), func(k ExposureKey) bool { return !slices.Contains(read, k.Annotation) })
			if hs := hits(pl, keys, ann); len(hs) > 0 {
				r, why := agree(hs)
				if why != "" {
					return "", went(hs), why
				}
				x, by, what = r, went(hs), keyNames(hs)+" on the class "+cls
			}
		}
		switch {
		case x == "external" && src == nil:
			return "", by + ", which only " + pl.Name + "'s controller builds", unknownSource(what)
		case x == "external" && pl.Distribution != src.Distribution:
			return "", by + ", which only " + pl.Name + "'s controller builds", "Its load balancer class " + cls + " is " + pl.Name + "'s, and only " + pl.Name + "'s controller builds it public, not " + src.Name + "'s"
		}
		return x, by, ""
	}
	return "", "load balancer class " + cls + ", which SetDrift doesn't know", "Its load balancer class " + cls + " is one SetDrift doesn't know, so its controller's default can't be read"
}

// ForeignExposureKeys takes a Service's class and annotations on source from, and gives back the exposure keys it carries that the source's controller ignored, another cloud's, sorted, none when the source isn't known
// a key of the cloud whose class the Service names isn't one, that class's controller reads it, its the ignored keys of SourceIgnoredKeys, defined in lbkeys.go, that are exposure keys
func (m *Map) ForeignExposureKeys(cls string, ann map[string]string, from platform.Distribution) []string {
	return slices.DeleteFunc(m.SourceIgnoredKeys(ann, from), func(k string) bool {
		return !slices.ContainsFunc(m.Platforms, func(pl Platform) bool {
			lb := &pl.Translate.LoadBalancer
			_, named := lb.ClassDefaults[cls]
			return lb.IsExposureKey(k) && (cls == "" || !named)
		})
	})
}

// OwnExposure reads the exposure the platform itself builds for a Service naming no class, as GKE's controller does, from the first of its exposure keys the Service carries, the current one before the older
// a value the key reads as internal is internal, any other is external, and with no key set its the platform's default
// verify asks what the platform builds, so another cloud's keys, which its controller never reads, count for nothing
// https://github.com/kubernetes/ingress-gce/blob/17c783d49d20/pkg/l4/annotations/gce_annotations.go#L102-L126
func (lb *LoadBalancer) OwnExposure(ann map[string]string) string {
	for _, k := range lb.ExposureKeys() {
		if v, ok := ann[k.Annotation]; ok {
			if k.read(v) == "internal" {
				return "internal"
			}
			return "external"
		}
	}
	return lb.Default
}

// held takes a family key and gives back what it does when its one left out of the settings on purpose, empty when its not
func (lb *LoadBalancer) held(k string) string {
	for _, h := range lb.Held {
		if h.Key == k || ((strings.HasSuffix(h.Key, "-") || strings.HasSuffix(h.Key, ".")) && strings.HasPrefix(k, h.Key)) {
			return h.What
		}
	}
	return ""
}

// ExposureKeys gives back the annotations the platform reads a load balancer's exposure from, its current one first, then the older ones
func (lb *LoadBalancer) ExposureKeys() []ExposureKey {
	return append([]ExposureKey{{Annotation: lb.Annotation, InternalValues: lb.InternalValues, ExternalValues: lb.ExternalValues, Exact: lb.Exact}}, lb.Older...)
}

// IsExposureKey tells if an annotation is one the platform reads a load balancer's exposure from, its current one or an older one
func (lb *LoadBalancer) IsExposureKey(k string) bool {
	return slices.ContainsFunc(lb.ExposureKeys(), func(e ExposureKey) bool { return e.Annotation == k })
}

// read takes an exposure key's value and gives back internal, external, or empty when it isn't one the key knows
// a key the platform reads exactly matches its values as written, so False on the legacy AWS key is a decision, not external
func (k ExposureKey) read(v string) string {
	same := func(x string) bool { return strings.EqualFold(x, v) }
	if k.Exact {
		same = func(x string) bool { return x == v }
	}
	switch {
	case slices.ContainsFunc(k.InternalValues, same):
		return "internal"
	case slices.ContainsFunc(k.ExternalValues, same):
		return "external"
	}
	return ""
}

// TypeOf takes a Service's annotations and gives back the provisioner its type annotation picks with the value, nil when the value isn't one the platform knows, and whether the annotation is set
func (lb *LoadBalancer) TypeOf(ann map[string]string) (*ProvisionerType, string, bool) {
	if lb.Types == nil {
		return nil, "", false
	}
	v, ok := ann[lb.Types.Annotation]
	if !ok {
		return nil, "", false
	}
	// going through the values, matched as written
	for i := range lb.Types.Values {
		if lb.Types.Values[i].Value == v {
			return &lb.Types.Values[i], v, true
		}
	}
	return nil, v, true
}

// UnknownKey takes a Service's annotations and gives back the first, in order, of the platform's load balancer family that isn't an exposure key, its type or a known setting, empty when there's none
func (lb *LoadBalancer) UnknownKey(ann map[string]string) string {
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		// checking if the key is in the family, if not the platform's load balancer doesn't read it, InFamily is defined below
		if !lb.InFamily(k) {
			continue
		}
		if lb.IsExposureKey(k) || (lb.Types != nil && k == lb.Types.Annotation) || lb.isSetting(k) {
			continue
		}
		return k
	}
	return ""
}

// Unread tells if a family annotation is one SetDrift knows nothing of, not an exposure key, its type, a setting, an access key or held out
// a translation that drops one can't tell it didn't narrow who could connect, so it asks rather than drop it as a setting
func (lb *LoadBalancer) Unread(k string) bool {
	return lb.InFamily(k) && lb.UnknownKey(map[string]string{k: ""}) != "" && lb.held(k) == ""
}

// InFamily tells if an annotation is one of the platform's load balancer annotations
func (lb *LoadBalancer) InFamily(k string) bool {
	return slices.ContainsFunc(lb.Family, func(p string) bool { return strings.HasPrefix(k, p) })
}

// ReadsExposure tells if any platform may read a load balancer's exposure from annotation k, an exposure key, a type key, a family key not known as a setting, or an Ingress's exposure key
func (m *Map) ReadsExposure(k string) bool {
	return slices.ContainsFunc(m.Platforms, func(pl Platform) bool {
		lb := &pl.Translate.LoadBalancer
		return lb.IsExposureKey(k) || (lb.Types != nil && lb.Types.Annotation == k) || (lb.InFamily(k) && !lb.isSetting(k)) || (pl.Translate.Ingress.ExposureAnnotation != "" && pl.Translate.Ingress.ExposureAnnotation == k)
	})
}

// isSetting tells if a family annotation is one known to leave the exposure alone, by its key or a prefix ending in - or .
// an access key leaves internal or external alone too, who it lets in is read on its own, in access.go
func (lb *LoadBalancer) isSetting(k string) bool {
	if IsAccessKey(lb.Access, k) {
		return true
	}
	return listedKey(lb.Settings, k)
}

// IsWritten tells if a Service annotation is one the platform's load balancer controller writes itself, by its key or a prefix ending in - or .
func (lb *LoadBalancer) IsWritten(k string) bool {
	return listedKey(lb.Written, k)
}

// listedKey tells if a key is in a list of keys, each matched whole or as a prefix when it ends in - or .
func listedKey(list []string, k string) bool {
	return slices.ContainsFunc(list, func(s string) bool {
		if strings.HasSuffix(s, "-") || strings.HasSuffix(s, ".") {
			return strings.HasPrefix(k, s)
		}
		return k == s
	})
}

// ServiceController takes a Service naming no class and gives back the feature table's row for the controller its type annotation hands it to on platform d, empty when its none
func (m *Map) ServiceController(ann map[string]string, d platform.Distribution) string {
	p := m.For(d)
	if p == nil {
		return ""
	}
	if t, _, _ := p.Translate.LoadBalancer.TypeOf(ann); t != nil {
		return t.Controller
	}
	return ""
}

// IngressExposure takes an Ingress, its platform, empty when unknown, and the facts of the objects read with it, and reads its exposure on the platform whose controller serves it, and says what it went by
// an exposure that can't be read for certain is empty, invoking IngressServedBy and ReadIngressExposure, theyre defined in ingress.go
func (m *Map) IngressExposure(ing map[string]any, src platform.Distribution, f *IngressFacts) (exposure, source string) {
	s := m.IngressServedBy(ing, src, f)
	// with no platform's controller to go by, internal is the safe reading
	if s == nil {
		return "internal", "no platform to go by, so the safe reading"
	}
	// invoking IngressAddon for the add-on its controller runs as, its defined in ingress.go
	addon := m.IngressAddon(s, src, f)
	if addon == AddonOff {
		return "internal", "served by nothing, the cluster's " + s.Reader.Addon + " add-on is off"
	}
	r := m.ReadIngressExposure(s, ing, f)
	if r.Exposure == "" {
		return "", r.By + ". " + strings.Join(r.Why, ". ")
	}
	// a public reading holds only while the add-on runs its controller, which a side without the cloud inventory doesn't show
	if addon == AddonUnknown && r.Exposure == "external" {
		return "", r.By + ", but only while the cluster's " + s.Reader.Addon + " add-on is on, which a snapshot without the cloud inventory doesn't show"
	}
	return r.Exposure, r.By
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
