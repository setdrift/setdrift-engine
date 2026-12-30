// says who a load balancer or Ingress lets in and whether it refuses plain HTTP, read from the keys each platform's YAML lists, so a translation carries them over or asks
// a key that narrows who can connect is never dropped as a setting: a range moves to the target's own range key, anything else is a decision

package capability

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// AccessKey is a key that narrows who can reach a load balancer, like a source range, a security group, a WAF or a login
type AccessKey struct {
	// Key is the annotation, a prefix when Prefix is set
	Key    string `json:"key,omitempty"`
	Prefix bool   `json:"prefix,omitempty"`
	// Params is the IngressClassParams spec field holding it instead, which wins over the annotation, like the AWS Load Balancer Controller's inboundCIDRs
	Params string `json:"params,omitempty"`
	// BackendConfig is the field of the BackendConfig a backend Service names that holds it, dotted, like GKE's securityPolicy
	BackendConfig string `json:"backendConfig,omitempty"`
	// Ranges says its value is a list of CIDRs, comma-separated in an annotation, which the target's own range key can hold
	Ranges bool `json:"ranges,omitempty"`
	// Open are the values that restrict nothing, like auth-type none, matched as written
	Open []string `json:"open,omitempty"`
	// What says what it does, for the decision
	What string `json:"what"`
	// Service says a rule forwarding to one Service reads it off that Service too, the Service's winning, like the AWS Load Balancer Controller's auth keys
	Service bool `json:"service,omitempty"`
	// Widens says it only lets more clients in, like extra security groups beside the managed one, so a known source's is dropped as a setting, leaving it out narrows, and from an export that doesn't say its cloud it's one of the target's keys asked about
	Widens bool `json:"widens,omitempty"`
	// Rule says it applies to the Ingress's own rules alone, never to the rest of its IngressGroup, like a sign-in or a condition
	Rule bool `json:"rule,omitempty"`
}

// matches tells if the key is this annotation
func (a AccessKey) matches(k string) bool {
	if a.Key == "" {
		return false
	}
	if a.Prefix {
		return strings.HasPrefix(k, a.Key)
	}
	return k == a.Key
}

// AccessHit is one access control a load balancer or Ingress carries, the key that set it and the ranges it holds, for a ranges key
type AccessHit struct {
	// Key is where it was read, an annotation, params.<field> or a BackendConfig's field, What what it does
	Key, What string
	// Ranges are the CIDRs it lets in, for a ranges key
	Ranges []string
	// IsRanges says its a ranges key, even one with no valid range
	IsRanges bool
}

// ReadAccess takes access keys and annotations and gives back each access control the annotations set, sorted by key
func ReadAccess(keys []AccessKey, ann map[string]string) []AccessHit {
	var out []AccessHit
	for _, k := range sortedKeys(ann) {
		i := slices.IndexFunc(keys, func(a AccessKey) bool { return a.matches(k) })
		if i < 0 || keys[i].Widens || slices.Contains(keys[i].Open, ann[k]) || strings.TrimSpace(ann[k]) == "" {
			continue
		}
		h := AccessHit{Key: k, What: keys[i].What, IsRanges: keys[i].Ranges}
		if keys[i].Ranges {
			h.Ranges = SplitRanges(ann[k])
		}
		out = append(out, h)
	}
	return out
}

// IsAccessKey tells if an annotation is one of the access keys
func IsAccessKey(keys []AccessKey, k string) bool {
	return slices.ContainsFunc(keys, func(a AccessKey) bool { return a.matches(k) })
}

// SplitRanges takes a comma-separated list of CIDRs and gives back each, trimmed, the way the cloud providers split it
// https://github.com/kubernetes/cloud-provider/blob/v0.36.8/service/helpers/helper.go#L73-L82
func SplitRanges(v string) []string {
	var out []string
	for _, r := range strings.Split(v, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// ValidRanges tells if every range parses as a CIDR, a cloud provider refuses the whole list otherwise
func ValidRanges(rs []string) bool {
	for _, r := range rs {
		if _, err := netip.ParsePrefix(r); err != nil {
			return false
		}
	}
	return len(rs) > 0
}

// HTTPSKey is a key that makes an Ingress refuse plain HTTP or redirect it to HTTPS
type HTTPSKey struct {
	// Key is the annotation
	Key string `json:"key,omitempty"`
	// Params is the IngressClassParams spec field holding it instead, any value set turns it on
	Params string `json:"params,omitempty"`
	// Bool is the value that turns HTTPS-only on, read with strconv.ParseBool as the controllers do, a value that doesn't parse leaves plain HTTP on
	// a key with neither Bool nor ListenPorts is on for any value, like the AWS Load Balancer Controller's ssl-redirect port
	Bool string `json:"bool,omitempty"`
	// ListenPorts says its a JSON list of protocol to port, HTTPS-only when every entry is HTTPS, as the AWS Load Balancer Controller's listen-ports
	ListenPorts bool `json:"listenPorts,omitempty"`
	// AloneHTTPS says it gives HTTPS only when the ListenPorts key is unset, like a certificate ARN, whose listener is HTTPS:443 alone
	AloneHTTPS string `json:"aloneHTTPS,omitempty"`
	// Redirect says it redirects plain HTTP to HTTPS rather than refusing it
	Redirect bool `json:"redirect,omitempty"`
	// Group says any member of an IngressGroup turns it on for every member, like the AWS Load Balancer Controller's ssl-redirect
	Group bool `json:"group,omitempty"`
}

// where gives back where the key is read, its annotation or params.<field>
func (h HTTPSKey) where() string {
	if h.Params != "" {
		return "params." + h.Params
	}
	return h.Key
}

// HTTPSReading is how an Ingress treats plain HTTP on its source
type HTTPSReading struct {
	// Key is the annotation or field that decided it, empty when plain HTTP is served
	Key string
	// Redirect says plain HTTP is redirected to HTTPS rather than refused
	Redirect bool
	// Unknown says something SetDrift can't read may refuse or redirect it, like a FrontendConfig the export doesn't hold, Key saying what
	Unknown bool
}

// ReadHTTPS takes the HTTPS keys of the controller serving an Ingress, its annotations and the spec of the IngressClassParams its class loads, nil for none, and tells if it refuses or redirects plain HTTP
// the listeners are worked out as the controller does, from the annotations and params together, a value the controller can't parse leaves it serving plain HTTP, as each controller's own default does
func ReadHTTPS(keys []HTTPSKey, ann map[string]string, params map[string]any) HTTPSReading {
	for _, k := range keys {
		var v string
		if k.Params != "" {
			// a params field counts when its set at all, a list or a string, the controller takes the params' over the annotation
			if !setField(params, k.Params) {
				continue
			}
			v = "set"
		} else {
			var ok bool
			if v, ok = ann[k.Key]; !ok {
				continue
			}
		}
		on := strings.TrimSpace(v) != ""
		switch {
		case k.Bool != "":
			want, _ := strconv.ParseBool(k.Bool)
			got, err := strconv.ParseBool(v)
			on = err == nil && got == want
		case k.ListenPorts:
			on = httpsListenPortsOnly(v)
		}
		// a key that gives HTTPS alone does so only with no listeners named
		if k.AloneHTTPS != "" {
			_, set := ann[k.AloneHTTPS]
			on = on && !set
		}
		if on {
			return HTTPSReading{Key: k.where(), Redirect: k.Redirect}
		}
	}
	return HTTPSReading{}
}

// setField tells if a spec's field is set, a non-empty string, list or object, or any other value
func setField(spec map[string]any, field string) bool {
	switch v := spec[field].(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

// ParamsReading is what an Ingress's IngressClassParams say about it, field by field
type ParamsReading struct {
	// Access are its access controls, Settings the fields that only configure the load balancer, both by field
	Access   []AccessHit
	Settings []string
}

// ReadParams takes the controller reading an IngressClassParams, its name and spec, and sorts each field set: an access control, an HTTPS key, one read for exposure, a setting, or else one SetDrift doesn't model, which counts as an access control
// no field is passed over, so nothing the params set is lost without a decision or a note
func ReadParams(r *IngressReader, name string, spec map[string]any) ParamsReading {
	var out ParamsReading
	for _, f := range slices.Sorted(maps.Keys(spec)) {
		if !setField(spec, f) {
			continue
		}
		where := "params." + f
		i := slices.IndexFunc(r.Access, func(a AccessKey) bool { return a.Params == f })
		switch {
		case i >= 0:
			a := r.Access[i]
			h := AccessHit{Key: where, What: fmt.Sprintf("(IngressClassParams %s) %s", name, a.What), IsRanges: a.Ranges}
			if s, ok := spec[f].(string); ok && slices.Contains(a.Open, s) {
				continue
			}
			if a.Ranges {
				for _, v := range asList(spec[f]) {
					h.Ranges = append(h.Ranges, strings.TrimSpace(v))
				}
			}
			out.Access = append(out.Access, h)
		case slices.ContainsFunc(r.HTTPS, func(h HTTPSKey) bool { return h.Params == f }), slices.Contains(r.ParamsRead, f):
		case slices.Contains(r.ParamsSettings, f):
			out.Settings = append(out.Settings, where)
		default:
			out.Access = append(out.Access, AccessHit{Key: where, What: fmt.Sprintf("(IngressClassParams %s) is a field SetDrift doesn't model, so it may narrow who can connect", name)})
		}
	}
	return out
}

// ReadParamsSet tells if a params spec sets a field to anything but one of the open values
func ReadParamsSet(spec map[string]any, field string, open []string) bool {
	if !setField(spec, field) {
		return false
	}
	v, ok := spec[field].(string)
	return !ok || !slices.Contains(open, v)
}

// asList gives back a list field's strings, or a string field alone
func asList(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, it := range v {
			out = append(out, fmt.Sprint(it))
		}
		return out
	}
	return nil
}

// SplitValid takes ranges and gives back those that parse as CIDRs and those that don't
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/configuration.go#L58-L91
func SplitValid(rs []string) (valid, invalid []string) {
	for _, r := range rs {
		if _, err := netip.ParsePrefix(r); err != nil {
			invalid = append(invalid, r)
			continue
		}
		valid = append(valid, r)
	}
	return valid, invalid
}

// httpsListenPortsOnly takes a listen-ports value and tells if every listener it opens is HTTPS
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_listener.go#L231-L266
func httpsListenPortsOnly(v string) bool {
	var entries []map[string]int32
	if err := json.Unmarshal([]byte(v), &entries); err != nil || len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		for proto := range e {
			if proto != "HTTPS" {
				return false
			}
		}
	}
	return true
}

// BackendProtocol says where a controller reads the protocol it speaks to its backends
type BackendProtocol struct {
	// Annotation is the Ingress annotation, its value http or https in any case
	Annotation string `json:"annotation,omitempty"`
	// ServicePorts are the backend Service annotations holding a JSON map of port name to protocol, the first set wins
	ServicePorts []string `json:"servicePorts,omitempty"`
}

// sortedKeys gives back a map's keys, sorted
func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
