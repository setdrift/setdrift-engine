// reads each Service's and Ingress's exposure on the target as written, after every patch, the target profile's included, and asks before any comes out more public than the source
// the target's own readers read the written object, so a public value from the profile's objects or classes, or from SetDrift's own tables, is caught by one path, with no list of cases

package translate

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/capability"
)

// AcceptPublic makes a Service or Ingress public on the target though the source wasn't, chosen only by hand
const AcceptPublic = "accept-public"

// ExposureOverrideFeature is the decision's prefix, followed by Kind/namespace/name
const ExposureOverrideFeature = "exposure-override/"

// the exposures a written object can have, none for no load balancer at all
const exposureNone = "none"

// writtenObj is one Service or Ingress as the overlay writes it, the source object, its patch and the result
type writtenObj struct {
	o   *unstructured.Unstructured
	p   *Patch
	out map[string]any
}

// exposureOverrides reads every Service and Ingress the overlay writes on the target and compares it with the source's exposure
// a value the target can't read as an exposure stops the translation, and one more public than the source is a decision with no default
func (t *translator) exposureOverrides(objs []*unstructured.Unstructured) {
	var ws []writtenObj
	raw := make([]map[string]any, 0, len(objs)+len(t.r.Added))
	for _, o := range objs {
		i := t.patchOf(o)
		if i < 0 || t.r.Patches[i].Delete {
			continue
		}
		p := &t.r.Patches[i]
		// only the objects an exposure is read from are rendered, a Service, an Ingress and what its controller reads
		read := isService(o) || isIngress(o)
		if !read && !ingressFact(o) {
			continue
		}
		// invoking render for the object as the target gets it, its defined below
		out, err := render(o.Object, p.Ops)
		switch {
		// a Service or Ingress whose exposure can't be read is never taken as safe
		case err != nil && read:
			t.stop("%s: its patch can't be applied to read its exposure on %s: %v", refOf(o), t.tgt.Name, err)
			continue
		case err != nil:
			continue
		}
		raw = append(raw, out)
		if isService(o) || isIngress(o) {
			ws = append(ws, writtenObj{o: o, p: p, out: out})
		}
	}
	for _, a := range t.r.Added {
		raw = append(raw, a.Object)
	}
	// the facts an Ingress's controller reads on the target are those of the overlay as written
	facts := capability.NewIngressFacts(raw)
	for _, w := range ws {
		t.overrideOne(w, facts)
	}
}

// overrideOne reads one written object's exposure on the target and the source's, and stops or asks when the target's is more public
func (t *translator) overrideOne(w writtenObj, facts *capability.IngressFacts) {
	ref := refOf(w.o)
	src, srcBy := t.sourceExposure(w.o)
	// checking if the source's exposure is still undecided, if so its own decision stops the translation first, and its answer rewrites the exposure
	if src == "" {
		return
	}
	got, by, bad := t.writtenExposure(w.out, facts)
	if bad != "" {
		t.stop("%s: %s", ref, bad)
		return
	}
	if src == External || (got != External && got != "") {
		return
	}
	if got == "" {
		by = "an exposure " + t.tgt.Name + "'s rules can't read for certain (" + by + "), which may be public"
	}
	was := "internal"
	if src == exposureNone {
		was = "not a load balancer"
	}
	what := fmt.Sprintf("%s is %s on the source (%s), and the translation as written makes it public on %s: %s. The target profile's objects or classes, or a value SetDrift wrote, did this. keep-source writes %s's internal setting for it; accept-public keeps it public, choose it only if it should be reachable from the internet", ref, was, srcBy, t.tgt.Name, by, t.tgt.Name)
	switch t.decide(Decision{Feature: ExposureOverrideFeature + w.o.GetKind() + "/" + qualified(w.o), What: what, Options: []string{KeepSource, AcceptPublic}, Basis: Fingerprint([]any{w.o.Object, w.out})}) {
	case KeepSource:
		t.keepInternal(w, ref, facts)
	case AcceptPublic:
		w.p.Why = append(w.p.Why, "public on "+t.tgt.Name+", as decided, though the source wasn't")
	}
}

// keepInternal writes the target's internal setting on a written object the user chose to keep as exposed as the source, and stops if it still reads public
func (t *translator) keepInternal(w writtenObj, ref string, facts *capability.IngressFacts) {
	if isService(w.o) {
		lb := t.tgt.Translate.LoadBalancer
		ann, _, _ := unstructured.NestedStringMap(w.out, "metadata", "annotations")
		if _, ok, _ := unstructured.NestedMap(w.out, "metadata", "annotations"); !ok {
			w.p.Ops = append(w.p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
		}
		for _, k := range lb.ExposureKeys() {
			if _, carried := ann[k.Annotation]; carried {
				if _, writes := lb.Internal[k.Annotation]; !writes {
					w.p.Ops = append(w.p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k.Annotation)})
				}
			}
		}
		for _, k := range sortedKeys(lb.Internal) {
			w.p.Ops = append(w.p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: lb.Internal[k]})
		}
		// invoking matchClass so a class the written object keeps can't build it public, its defined in translate.go
		cls, _, _ := unstructured.NestedString(w.o.Object, "spec", "loadBalancerClass")
		t.matchClass(w.p, cls, Internal, lb.Internal)
	} else {
		// the target's own internal setting, never the profile's, which may be what made it public
		in := t.m.For(t.to).Translate.Ingress
		switch {
		case in.ClassAnnotation && in.InternalClass != "":
			w.p.Ops = append(w.p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape("kubernetes.io/ingress.class"), Value: in.InternalClass})
		case !in.ClassAnnotation && len(in.Internal) > 0 && !in.InternalUnsupported:
			for _, k := range sortedKeys(in.Internal) {
				w.p.Ops = append(w.p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: in.Internal[k]})
			}
		default:
			// the target offers no internal Ingress of its own, so keeping it off the internet means leaving it out
			w.p.Delete = true
			w.p.Why = append(w.p.Why, "left out, as decided: "+t.tgt.Name+"'s own controller offers no internal Ingress, so it stays off the internet")
			return
		}
	}
	out, err := render(w.o.Object, w.p.Ops)
	if err == nil {
		if got, _, _ := t.writtenExposure(out, facts); got == Internal || got == exposureNone {
			w.p.Why = append(w.p.Why, "kept internal on "+t.tgt.Name+", as decided, with its internal setting written")
			return
		}
	}
	t.stop("%s: keep-source was chosen, but its target profile settings keep it public on %s even with %s's internal setting written. Take the setting that makes it public out of the target profile", ref, t.tgt.Name, t.tgt.Name)
}

// writtenExposure reads a written Service's or Ingress's exposure on the target by the target's own rules, none for a Service with no load balancer
// bad says why a value it carries can't be read as an exposure at all, naming the value and the spellings the target reads
func (t *translator) writtenExposure(out map[string]any, facts *capability.IngressFacts) (exposure, by, bad string) {
	u := &unstructured.Unstructured{Object: out}
	ann := u.GetAnnotations()
	if isService(u) {
		typ, _, _ := unstructured.NestedString(out, "spec", "type")
		cls, _, _ := unstructured.NestedString(out, "spec", "loadBalancerClass")
		if typ != "LoadBalancer" && cls == "" {
			return exposureNone, "", ""
		}
		lb := t.tgt.Translate.LoadBalancer
		// checking if it names a class none of the target's controllers serves, if so the target builds nothing for it, as Kubernetes' service controller leaves a Service naming any class alone
		if _, own := lb.ClassDefaults[cls]; cls != "" && !own {
			return exposureNone, "class " + cls + ", which none of " + t.tgt.Name + "'s controllers serves", ""
		}
		// invoking UnknownValue for an exposure key whose value the target doesn't read, its defined in pkg/capability/readers.go
		if k, v, accepted, ok := lb.UnknownValue(ann); ok {
			return "", "", unreadable(k, v, accepted, t.tgt.Name)
		}
		// another cloud's exposure keys go, the target's controller never reads them, so one saying internal can't make it look internal
		own := map[string]string{}
		for k, v := range ann {
			if lb.IsExposureKey(k) || !slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return pl.Translate.LoadBalancer.IsExposureKey(k) }) {
				own[k] = v
			}
		}
		// invoking ServiceExposure, the reader every exposure goes by, its defined in pkg/capability/readers.go
		x, by := t.m.ServiceExposure(cls, own, t.to)
		return x, by, ""
	}
	in := t.tgt.Translate.Ingress
	// checking if the target reads an exposure annotation with known values, if so a value it doesn't know is refused
	if k := in.ExposureAnnotation; k != "" {
		var accepted []string
		for _, m := range []map[string]string{in.Internal, in.External} {
			if v, ok := m[k]; ok {
				accepted = append(accepted, v)
			}
		}
		if v, has := ann[k]; has && len(accepted) > 0 && !slices.Contains(accepted, v) {
			return "", "", unreadable(k, v, accepted, t.tgt.Name)
		}
	}
	// invoking IngressServedBy and ReadIngressExposure, the readers every Ingress's exposure goes by, theyre defined in pkg/capability/ingress.go
	// a cloud add-on is taken as on, the target's controller is the one the translation writes for
	s := t.m.IngressServedBy(out, t.to, facts)
	// another platform's controller doesn't run on the target, so it builds nothing there
	if s == nil || s.Platform != t.to {
		return Internal, "served by none of " + t.tgt.Name + "'s controllers", ""
	}
	rd := t.m.ReadIngressExposure(s, out, facts)
	if rd.Exposure == "" {
		return "", strings.Join(append([]string{rd.By}, rd.Why...), ". "), ""
	}
	return rd.Exposure, rd.By, ""
}

// unreadable says a value the target can't read as an exposure, quoted and with nothing hidden, and the spellings it reads
func unreadable(key, value string, accepted []string, target string) string {
	quoted := make([]string, len(accepted))
	for i, a := range accepted {
		quoted[i] = strconv.Quote(a)
	}
	return fmt.Sprintf("its annotation %s is %s, which %s doesn't read as an exposure, so it may build a public load balancer. Write one of %s, as written", key, strconv.Quote(shellmd.Comment(value)), target, strings.Join(quoted, ", "))
}

// sourceExposure gives back a Service's or Ingress's exposure on the source with what it went by, the one the translation settled on, read or chosen, else the source's readers' own, empty while its undecided
func (t *translator) sourceExposure(o *unstructured.Unstructured) (string, string) {
	if x, ok := t.meant[o.GetKind()+"/"+qualified(o)]; ok {
		return x, "as SetDrift read it or you chose"
	}
	if isService(o) {
		typ, _, _ := unstructured.NestedString(o.Object, "spec", "type")
		cls, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
		if typ != "LoadBalancer" && cls == "" {
			return exposureNone, "type " + typ
		}
		x, by, _ := t.m.SourceExposure(cls, o.GetAnnotations(), t.from, t.comps)
		return x, by
	}
	return t.m.IngressExposure(o.Object, t.from, t.ingressFacts)
}

// isService and isIngress tell an object's kind, a core Service and a networking Ingress
func isService(o *unstructured.Unstructured) bool {
	return o.GroupVersionKind().Group == "" && o.GetKind() == "Service"
}

func isIngress(o *unstructured.Unstructured) bool {
	g := o.GroupVersionKind().Group
	return (g == "networking.k8s.io" || g == "extensions") && o.GetKind() == "Ingress"
}

// ingressFact tells if an object is one an Ingress's controller reads besides the Ingress, an IngressClass, its params or an NginxIngressController
func ingressFact(o *unstructured.Unstructured) bool {
	k := o.GetKind()
	return k == "IngressClass" || k == "IngressClassParams" || k == "NginxIngressController"
}

// refOf names an object for people, like Service shop/web
func refOf(o *unstructured.Unstructured) string {
	return strings.TrimPrefix(o.GetKind()+" "+qualified(o), " ")
}

// sortedKeys gives back a map's keys in order
func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// render gives back a copy of an object with JSON patch ops applied, add, replace and remove through maps and lists, as kustomize applies the overlay
func render(obj map[string]any, ops []Op) (map[string]any, error) {
	out, _ := jsonValue(obj).(map[string]any)
	if out == nil {
		return nil, fmt.Errorf("not an object")
	}
	for _, op := range ops {
		if err := applyPatchOp(out, op); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// applyPatchOp applies one JSON patch op to doc in place
func applyPatchOp(doc map[string]any, op Op) error {
	steps := strings.Split(strings.TrimPrefix(op.Path, "/"), "/")
	for i, s := range steps {
		steps[i] = strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
	}
	val := jsonValue(op.Value)
	// walk goes down the steps from cur, a map or a list, applies the op at the last, and gives back cur, a list may grow or shrink
	var walk func(cur any, rest []string) (any, error)
	walk = func(cur any, rest []string) (any, error) {
		k := rest[0]
		last := len(rest) == 1
		switch c := cur.(type) {
		case map[string]any:
			if last {
				switch op.Op {
				case "add", "replace":
					c[k] = val
				case "remove":
					if _, ok := c[k]; !ok {
						return nil, fmt.Errorf("%s: nothing to remove", op.Path)
					}
					delete(c, k)
				default:
					return nil, fmt.Errorf("%s: op %s isn't one translate writes", op.Path, op.Op)
				}
				return c, nil
			}
			next, ok := c[k]
			if !ok {
				return nil, fmt.Errorf("%s: no %s", op.Path, k)
			}
			n, err := walk(next, rest[1:])
			if err != nil {
				return nil, err
			}
			c[k] = n
			return c, nil
		case []any:
			i := len(c)
			if k != "-" {
				n, err := strconv.Atoi(k)
				if err != nil || n < 0 || n > len(c) {
					return nil, fmt.Errorf("%s: no index %s", op.Path, k)
				}
				i = n
			}
			if last {
				switch {
				case op.Op == "add":
					return slices.Insert(c, i, val), nil
				case i == len(c):
					return nil, fmt.Errorf("%s: no index %s", op.Path, k)
				case op.Op == "replace":
					c[i] = val
					return c, nil
				case op.Op == "remove":
					return slices.Delete(c, i, i+1), nil
				}
				return nil, fmt.Errorf("%s: op %s isn't one translate writes", op.Path, op.Op)
			}
			if i == len(c) {
				return nil, fmt.Errorf("%s: no index %s", op.Path, k)
			}
			n, err := walk(c[i], rest[1:])
			if err != nil {
				return nil, err
			}
			c[i] = n
			return c, nil
		}
		return nil, fmt.Errorf("%s: %s isn't in a map or list", op.Path, k)
	}
	if len(steps) == 0 || op.Path == "" {
		return fmt.Errorf("an op with no path")
	}
	_, err := walk(doc, steps)
	return err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
