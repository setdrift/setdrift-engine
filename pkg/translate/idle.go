// derives the idle timeout each listener of a load balancer Service had on its source, and writes the longest on the target

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// idleHit is an idle timeout annotation the source read, with its value, empty when it isn't a whole number, its unit and the platform it belongs to
type idleHit struct {
	key, value, unit string
	from             *capability.Platform
}

// idleValue is one listener's idle timeout on the source, set by an annotation or the load balancer's default
type idleValue struct {
	sec  int
	set  bool
	said string
	from *capability.Platform
}

// listener is one listener of a Service's load balancer, TCP, TLS or UDP, with its port
type listener struct{ proto, port string }

// listeners gives back a Service's listeners on platform pl, in its order, a port naming no protocol is TCP, and TCP is TLS where the platform's load balancer terminates it
func listeners(o *unstructured.Unstructured, ann map[string]string, pl *capability.Platform) []listener {
	list, _, _ := unstructured.NestedSlice(o.Object, "spec", "ports")
	var tlsPorts []string
	tls := false
	if pl != nil && pl.Translate.LoadBalancer.TLS != nil {
		c := pl.Translate.LoadBalancer.TLS
		tls, tlsPorts = strings.TrimSpace(ann[c.Certificate]) != "", capability.SplitRanges(ann[c.Ports])
	}
	var out []listener
	for _, it := range list {
		m, _ := it.(map[string]any)
		proto, _ := m["protocol"].(string)
		if proto == "" {
			proto = "TCP"
		}
		var port string
		switch n := m["port"].(type) {
		case int64:
			port = strconv.FormatInt(n, 10)
		case float64:
			port = strconv.FormatInt(int64(n), 10)
		case int:
			port = strconv.Itoa(n)
		}
		name, _ := m["name"].(string)
		if proto == "TCP" && tls && (len(tlsPorts) == 0 || slices.Contains(tlsPorts, "*") || slices.Contains(tlsPorts, port) || slices.Contains(tlsPorts, name)) {
			proto = "TLS"
		}
		if l := (listener{proto, port}); port != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// idleKeyOwner gives back the platform whose idle timeout key an annotation is, whatever it holds, nil when it's none
func (t *translator) idleKeyOwner(k string) *capability.Platform {
	for i := range t.m.Platforms {
		if _, ok := t.m.Platforms[i].Translate.LoadBalancer.IdleTimeout.KeyOf(k); ok {
			return &t.m.Platforms[i]
		}
	}
	return nil
}

// idleApplied tells if one of the load balancers a Service may have had applied annotation k, holds true when it holds an idle timeout, which only a TCP listener takes
// true when it isn't an idle timeout key, or SetDrift doesn't know the load balancer
func (t *translator) idleApplied(o *unstructured.Unstructured, ann map[string]string, sources []capability.IdleSource, k string, holds bool) bool {
	kp := t.idleKeyOwner(k)
	if kp == nil || len(sources) == 0 {
		return true
	}
	key, _ := kp.Translate.LoadBalancer.IdleTimeout.KeyOf(k)
	return slices.ContainsFunc(sources, func(s capability.IdleSource) bool {
		if s.Annotation != key.Annotation {
			return false
		}
		return !key.Prefix || slices.ContainsFunc(listeners(o, ann, s.Platform), func(l listener) bool {
			return k == key.Annotation+l.proto+"-"+l.port && (!holds || l.proto == "TCP")
		})
	})
}

// idleLonger tells if the longest default of the load balancers a Service may have had on a known source is longer than the default of the load balancer translate writes for the target, so leaving it unset would cut connections the source kept open
// a target whose default SetDrift doesn't know counts as shorter, the source's is written, a target with no idle timeout setting is never longer, nothing can be written there
// the source's values are its listeners' defaults, read as carryIdle reads them, a Service setting no idle timeout key has nothing for idleValues to say
func (t *translator) idleLonger(ref string, o *unstructured.Unstructured, ann map[string]string, sources []capability.IdleSource) bool {
	it := t.tgt.Translate.LoadBalancer.IdleTimeout
	if t.m.For(t.from) == nil || len(sources) == 0 || it == nil || len(it.Keys) == 0 {
		return false
	}
	longest := 0
	for _, s := range sources {
		for _, v := range t.idleValues(ref, o, ann, s) {
			longest = max(longest, v.sec)
		}
	}
	if longest == 0 {
		return false
	}
	// invoking IdleControllers for the load balancer the target builds for the class translate writes, its defined in pkg/capability/readers.go
	tgt := t.m.IdleControllers(t.tgt.Translate.LoadBalancer.Class, nil, t.to, capability.Components{Known: true})
	return len(tgt) == 0 || slices.ContainsFunc(tgt, func(s capability.IdleSource) bool { return s.Seconds < longest })
}

// amount writes a count of a unit, minutes or seconds
func amount(n int, unit string) string {
	if n == 1 {
		unit = strings.TrimSuffix(unit, "s")
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// idleValues gives back the idle timeout each listener had on load balancer s, its own annotation's where it takes the value, else its default, saying each value it refused
func (t *translator) idleValues(ref string, o *unstructured.Unstructured, ann map[string]string, s capability.IdleSource) []idleValue {
	it := s.Platform.Translate.LoadBalancer.IdleTimeout
	def := idleValue{sec: s.Seconds, said: fmt.Sprintf("%s, the default of %s's %s", amount(s.Seconds, "seconds"), s.Platform.Name, s.Name), from: s.Platform}
	read := func(k string) idleValue {
		v, ok := ann[k]
		if !ok || k == "" {
			return def
		}
		value, unit, _, ok := it.Read(k, v)
		if !ok {
			return def
		}
		key, _ := it.KeyOf(k)
		n, err := strconv.Atoi(value)
		why := ""
		switch {
		case err != nil:
			why = fmt.Sprintf("%s, whose value isn't a whole number of %s", k, unit)
		case key.Min > 0 && n < key.Min:
			why = fmt.Sprintf("%s: %s, below the %s it takes", k, amount(n, unit), amount(key.Min, unit))
		// a value above the most the cloud takes is refused, so it never applied, and what the load balancer kept can't be read from the export
		// the most it takes is counted, never shorter than what it really ran, so no connection the source kept open is cut
		case key.Max > 0 && n > key.Max:
			sec := key.Max
			if unit == "minutes" {
				sec *= 60
			}
			note := fmt.Sprintf("%s: %s's %s refuses %s: %s, above the %s it takes, so that value never applied. The export doesn't show what the load balancer kept instead, so SetDrift counted the most it takes, %s, which cuts no connection the source kept open", ref, s.Platform.Name, s.Name, k, amount(n, unit), amount(key.Max, unit), amount(key.Max, unit))
			if !slices.Contains(t.r.Notes, note) {
				t.r.Notes = append(t.r.Notes, note)
			}
			return idleValue{sec: sec, set: true, said: fmt.Sprintf("%s: %s, counted as %s", k, amount(n, unit), amount(key.Max, unit)), from: s.Platform}
		default:
			sec := n
			if unit == "minutes" {
				sec *= 60
			}
			return idleValue{sec: sec, set: true, said: fmt.Sprintf("%s: %s", k, amount(n, unit)), from: s.Platform}
		}
		note := fmt.Sprintf("%s: %s's %s can't have applied %s, so SetDrift counted its default, %s", ref, s.Platform.Name, s.Name, why, amount(s.Seconds, "seconds"))
		if !slices.Contains(t.r.Notes, note) {
			t.r.Notes = append(t.r.Notes, note)
		}
		return def
	}
	i := slices.IndexFunc(it.Keys, func(k capability.IdleTimeoutKey) bool { return k.Annotation == s.Annotation })
	if i < 0 || !it.Keys[i].Prefix {
		return []idleValue{read(s.Annotation)}
	}
	var out []idleValue
	for _, l := range listeners(o, ann, s.Platform) {
		var v idleValue
		switch l.proto {
		case "TCP":
			v = read(s.Annotation + "TCP-" + l.port)
		case "TLS":
			// an NLB's TLS listener keeps 350 seconds, it can't be changed
			v = def
		default:
			continue
		}
		v.said = "port " + l.port + " " + v.said
		out = append(out, v)
	}
	return out
}

// carryIdle takes a Service's patch, ref, object, annotations, the idle timeouts its source read and the load balancers it may have had, and writes the longest on the target in its unit and range
// the longest is kept so no client the source kept connected loses its connection, a value that doesn't convert exactly is rounded up for the same reason
// a listener setting none counts with its load balancer's default, and a value outside the target's range is moved to its nearest end, every change is said, as is a target with no setting for it
// AKS takes whole minutes, https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/azure_loadbalancer.go#L3548-L3561
// an NLB takes seconds on each TCP listener, https://docs.aws.amazon.com/elasticloadbalancing/latest/network/update-idle-timeout.html read 2026-12-30
func (t *translator) carryIdle(p *Patch, ref string, o *unstructured.Unstructured, ann map[string]string, hs []idleHit, sources []capability.IdleSource) {
	it := t.tgt.Translate.LoadBalancer.IdleTimeout
	// checking if SetDrift knows no setting for it on the target, if so each is said as dropped, a declared loss
	if it == nil || len(it.Keys) == 0 {
		for _, h := range hs {
			t.idleTimeoutNote(ref, h.key, h.value, h.unit, h.from)
		}
		return
	}
	var all []idleValue
	var notes, names []string
	for _, s := range sources {
		vs := t.idleValues(ref, o, ann, s)
		all = append(all, vs...)
		names = append(names, s.Name)
		if slices.ContainsFunc(vs, func(v idleValue) bool { return v.sec != vs[0].sec }) {
			said := make([]string, len(vs))
			for i, v := range vs {
				said[i] = v.said
			}
			notes = append(notes, fmt.Sprintf("its listeners had different idle timeouts on %s (%s), so the longest is written", s.Platform.Name, strings.Join(said, "; ")))
		}
	}
	// checking if SetDrift doesn't know the load balancer, or the source cloud, if so every timeout set counts, one that isn't a whole number is said and left, its value is never printed
	if len(sources) == 0 || t.m.For(t.from) == nil {
		var said []string
		for _, h := range hs {
			n, err := strconv.Atoi(h.value)
			if err != nil {
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its load balancer idle timeout (%s, whose value isn't a whole number of %s) was dropped. Set it on %s with %s", ref, h.key, h.unit, t.tgt.Name, it.Set))
				continue
			}
			v := idleValue{sec: n, set: true, said: fmt.Sprintf("%s: %s", h.key, amount(n, h.unit)), from: h.from}
			if h.unit == "minutes" {
				v.sec *= 60
			}
			all, said = append(all, v), append(said, v.said)
		}
		if len(said) > 1 {
			notes = append(notes, fmt.Sprintf("it sets different idle timeouts (%s), so the longest is written", strings.Join(said, ", ")))
		}
		if len(sources) == 0 && len(said) > 0 && t.m.For(t.from) != nil {
			notes = append(notes, fmt.Sprintf("SetDrift doesn't know its load balancer on %s, so it can't tell what that applied or its default", t.sourceName()))
		}
	}
	if len(all) == 0 {
		return
	}
	// the longest, one that's set over a default of the same length
	top := slices.MaxFunc(all, func(a, b idleValue) int {
		if a.sec != b.sec || a.set == b.set {
			return a.sec - b.sec
		}
		if a.set {
			return 1
		}
		return -1
	})
	switch names = slices.Compact(names); {
	case top.set:
	case len(names) > 1:
		notes = append(notes, fmt.Sprintf("the export doesn't show which load balancer %s built for it (%s), so SetDrift took the longest of what they keep, %s", top.from.Name, strings.Join(names, " or "), amount(top.sec, "seconds")))
	case len(notes) == 0:
		notes = append(notes, fmt.Sprintf("its load balancer on %s kept its default, %s", top.from.Name, amount(top.sec, "seconds")))
	}
	var from []string
	for _, v := range all {
		if !slices.Contains(from, v.said) {
			from = append(from, v.said)
		}
	}
	key, longest := it.Keys[0], top.sec
	v, rounded := longest, false
	if key.Unit == "minutes" {
		v, rounded = (longest+59)/60, longest%60 != 0
	}
	shown := func(n int) string { return amount(n, key.Unit) }
	if rounded {
		notes = append(notes, fmt.Sprintf("%s isn't a whole number of minutes, so it was rounded up to %s, a connection may stay idle up to a minute longer", amount(longest, "seconds"), shown(v)))
	}
	switch {
	case key.Min > 0 && v < key.Min:
		notes = append(notes, fmt.Sprintf("%s is below %s's %s, so it was raised to %s, idle connections stay open longer than on %s", shown(v), t.tgt.Name, shown(key.Min), shown(key.Min), top.from.Name))
		v = key.Min
	case key.Max > 0 && v > key.Max:
		notes = append(notes, fmt.Sprintf("%s is above %s's %s, so it was lowered to %s, a client that stays idle longer loses its connection", shown(v), t.tgt.Name, shown(key.Max), shown(key.Max)))
		v = key.Max
	}
	written := map[string]string{}
	// was are the target key's other attributes, kept only with no source cloud known, a known source of another cloud ignored the target's keys
	was := func(k string) string {
		if t.m.For(t.from) != nil {
			return ""
		}
		return ann[k]
	}
	if key.Prefix {
		// a key per listener, like the NLB's .TCP-<port>, written for each TCP port, only a TCP listener has the setting
		for _, l := range listeners(o, ann, nil) {
			if l.proto == "TCP" {
				k := key.Annotation + "TCP-" + l.port
				written[k] = withAttribute(was(k), key.Attribute, strconv.Itoa(v))
			}
		}
		if len(written) == 0 {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its load balancer idle timeout (%s) was dropped, it has no TCP port and %s sets one only on a TCP listener", ref, strings.Join(from, ", "), t.tgt.Name))
			return
		}
	} else {
		written[key.Annotation] = withAttribute(was(key.Annotation), key.Attribute, strconv.Itoa(v))
	}
	for _, k := range slices.Sorted(maps.Keys(written)) {
		if len(ann) == 0 && !hasAddedAnnotations(p) {
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
		}
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: written[k]})
	}
	p.Why = append(p.Why, fmt.Sprintf("load balancer idle timeout %s, from %s, written for %s", shown(v), strings.Join(from, ", "), t.tgt.Name))
	if len(notes) > 0 {
		for i, n := range notes {
			notes[i] = strings.ToUpper(n[:1]) + n[1:]
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its load balancer idle timeout is %s on %s. %s. To set another, use %s", ref, shown(v), t.tgt.Name, strings.Join(notes, ". "), it.Set))
	}
}

// withAttribute takes an annotation's value, an attribute and its value, and gives back the value with the attribute set, the others kept in their order, the value alone when theres no attribute
func withAttribute(was, attr, v string) string {
	if attr == "" {
		return v
	}
	out := []string{attr + "=" + v}
	for _, kv := range strings.Split(was, ",") {
		if a, _, _ := strings.Cut(kv, "="); strings.TrimSpace(kv) != "" && strings.TrimSpace(a) != attr {
			out = append(out, strings.TrimSpace(kv))
		}
	}
	return strings.Join(out, ",")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
