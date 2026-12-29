// says who a load balancer or Ingress lets in and whether it refuses plain HTTP, read from the keys each platform's YAML lists, so a translation carries them over or asks
// a key that narrows who can connect is never dropped as a setting: a range moves to the target's own range key, anything else is a decision

package capability

import (
	"encoding/json"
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
		if i < 0 || slices.Contains(keys[i].Open, ann[k]) || strings.TrimSpace(ann[k]) == "" {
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
	Key string `json:"key"`
	// Bool is the value that turns HTTPS-only on, read with strconv.ParseBool as the controllers do, a value that doesn't parse leaves plain HTTP on
	Bool string `json:"bool,omitempty"`
	// ListenPorts says its a JSON list of protocol to port, HTTPS-only when every entry is HTTPS, as the AWS Load Balancer Controller's listen-ports
	ListenPorts bool `json:"listenPorts,omitempty"`
	// Present says any value turns it on, like the AWS Load Balancer Controller's ssl-redirect port
	Present bool `json:"present,omitempty"`
	// AloneHTTPS says it gives HTTPS only when the ListenPorts key is unset, like a certificate ARN, whose listener is HTTPS:443 alone
	AloneHTTPS string `json:"aloneHTTPS,omitempty"`
	// Redirect says it redirects plain HTTP to HTTPS rather than refusing it
	Redirect bool `json:"redirect,omitempty"`
}

// HTTPSReading is how an Ingress treats plain HTTP on its source
type HTTPSReading struct {
	// Key is the annotation that decided it, empty when plain HTTP is served
	Key string
	// Redirect says plain HTTP is redirected to HTTPS rather than refused
	Redirect bool
}

// ReadHTTPS takes the HTTPS keys of the controller serving an Ingress and its annotations, and tells if it refuses or redirects plain HTTP
// a value the controller can't parse leaves it serving plain HTTP, as each controller's own default does
func ReadHTTPS(keys []HTTPSKey, ann map[string]string) HTTPSReading {
	for _, k := range keys {
		v, ok := ann[k.Key]
		if !ok {
			continue
		}
		on := false
		switch {
		case k.Bool != "":
			want, _ := strconv.ParseBool(k.Bool)
			got, err := strconv.ParseBool(v)
			on = err == nil && got == want
		case k.ListenPorts:
			on = httpsListenPortsOnly(v)
		case k.AloneHTTPS != "":
			_, set := ann[k.AloneHTTPS]
			on = !set && strings.TrimSpace(v) != ""
		case k.Present:
			on = strings.TrimSpace(v) != ""
		}
		if on {
			return HTTPSReading{Key: k.Key, Redirect: k.Redirect}
		}
	}
	return HTTPSReading{}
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
