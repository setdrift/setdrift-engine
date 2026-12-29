// keeps a ServiceAccount's cloud identity across a translation, giving its Pods what that cloud's webhook gives, and taking it out again on the way home

package translate

import (
	"encoding/csv"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/identity"
)

// Identity is a ServiceAccount's cloud identity a translation keeps, keep-source, so its Pods call the same cloud's services from the target through federation
type Identity struct {
	// Namespace and ServiceAccount name the ServiceAccount that has the identity
	Namespace, ServiceAccount string
	// Cloud is the id of the identity's cloud, like aws
	Cloud string
	// ID is the AWS role ARN, the Azure client ID, or the Google service account
	ID string
	// TenantID is the Azure tenant, when the ServiceAccount names it
	TenantID string
	// annotations are the ServiceAccount's, which tune the token its cloud's webhook gives, like IRSA's audience
	annotations map[string]string
	// stores are the External Secrets stores the identity is kept for, by kind and name, when its the role of their jwt ServiceAccount and not its Pods'
	stores []string
	// audience is the token's audience the cloud's webhook gives it, the ServiceAccount's annotation where the cloud reads one, else the cloud's, which the trust RESTORE.md writes must name
	audience string
}

// audienceOf takes a cloud's identity settings and a ServiceAccount's annotations and gives back the audience the cloud's webhook puts in its token
func audienceOf(ci capability.CloudIdentity, ann map[string]string) string {
	if v, ok := ann[ci.AudienceAnnotation]; ci.AudienceAnnotation != "" && ok && v != "" {
		return v
	}
	return ci.Audience
}

// federationToken names the projected token's volume a translation injects, federationMarker on a Pod template records what it injected, the env var names
// so a translation back to the identity's own cloud removes exactly those
const (
	federationToken  = "setdrift-federation-token"
	federationMarker = "setdrift.io/federation"
)

// keptIdentity takes the capability map and a ServiceAccount and reads its identity from its annotations, the first cloud whose identity annotation it has, ok false when it has none
func keptIdentity(m *capability.Map, o *unstructured.Unstructured) (Identity, bool) {
	ann := o.GetAnnotations()
	id := Identity{Namespace: o.GetNamespace(), ServiceAccount: o.GetName(), annotations: ann}
	// going through the clouds in the map's order
	for _, c := range m.Clouds {
		// checking if the cloud has an identity annotation and the ServiceAccount sets it
		if v := ann[c.Identity.Annotation]; c.Identity.Annotation != "" && v != "" {
			id.Cloud, id.ID, id.audience = c.ID, v, audienceOf(c.Identity, ann)
			// checking if the cloud names its tenant in another annotation, if so its read too
			if c.Identity.TenantAnnotation != "" {
				id.TenantID = ann[c.Identity.TenantAnnotation]
			}
			return id, true
		}
	}
	return id, false
}

// injectFederation takes a patch, a Pod template's object and its kept identity, and adds what that cloud's webhook would have given it on its own platform
// a projected ServiceAccount token for the cloud's audience, mounted where its SDKs look, and the environment naming the identity and the token, as the cloud's YAML says
// a cloud that federates another way, like Google Cloud's credential file, gets no injection and false back, its steps are in the translation's RESTORE.md
func (t *translator) injectFederation(p *Patch, o *unstructured.Unstructured, id Identity) bool {
	// invoking podSpecPath and m.Cloud for the Pod spec and the identity's cloud, theyre defined in placement.go and pkg/capability/clouds.go
	base, ok := podSpecPath(p.Kind)
	c := t.m.Cloud(id.Cloud)
	// checking if the kind has no Pod spec, the cloud is unknown, or it federates another way, if so theres no injection
	if !ok || c == nil || c.Identity.Federation != capability.ProjectedToken {
		return false
	}
	ci := c.Identity
	spec, _, _ := unstructured.NestedMap(o.Object, base...)
	path := "/" + joinPointer(base)
	tokenPath := ci.TokenDir + "/" + ci.TokenFile
	// the environment, each value with the identity's own filled in, an empty one left out or written as its placeholder
	var env []any
	// going through the cloud's variables
	for _, e := range ci.Env {
		// checking if the ServiceAccount turns the variable off, if so its left out, as the webhook leaves it out
		if b, err := strconv.ParseBool(id.annotations[e.OffWhen]); e.OffWhen != "" && err == nil && !b {
			continue
		}
		// checking if the value is one the export can't confirm, if so its said once
		if e.Caveat != "" && !t.saidEnv[e.Name] {
			t.saidEnv[e.Name] = true
			t.r.Notes = append(t.r.Notes, e.Caveat)
		}
		// filling in the identity's own values
		v := strings.NewReplacer("{id}", id.ID, "{tenant}", id.TenantID, "{tokenPath}", tokenPath, "{region}", t.region).Replace(e.Value)
		// checking if the value came out empty, like a tenant the ServiceAccount doesnt name
		if v == "" {
			// checking if it has no placeholder, if so its left out, otherwise the placeholder is written with a note to fill it in
			if e.Placeholder == "" {
				continue
			}
			v = e.Placeholder
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s/%s: fill in %s in the overlay's kustomization.yaml (the ServiceAccount doesn't name its tenant)", id.Namespace, id.ServiceAccount, e.Name))
		}
		env = append(env, map[string]any{"name": e.Name, "value": v})
	}
	podAnn, _, _ := unstructured.NestedStringMap(o.Object, metaPath(base)...)
	// the projected token for the cloud's audience, or the one the ServiceAccount names, for as long as the webhook would issue it, tokenShape is defined below
	audience, expiration := t.tokenShape(ci, id, podAnn, qualified(o))
	vol := map[string]any{"name": federationToken, "projected": map[string]any{"sources": []any{
		map[string]any{"serviceAccountToken": map[string]any{"audience": audience, "expirationSeconds": expiration, "path": ci.TokenFile}},
	}}}
	// invoking skippedContainers for the containers the Pod asks the webhook to leave alone, its defined below
	skip := skippedContainers(ci, podAnn)
	// checking if the Pod has volumes already, if so the volume is appended, otherwise the list is added with it
	if _, ok := spec["volumes"]; ok {
		p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/volumes/-", Value: vol})
	} else {
		p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/volumes", Value: []any{vol}})
	}
	var added []string
	// each container gets the mount and the environment, init containers too
	for _, field := range []string{"initContainers", "containers"} {
		cs, _ := spec[field].([]any)
		// going through each container of this kind
		for i, c := range cs {
			cm, _ := c.(map[string]any)
			// checking if the Pod asks the webhook to leave this container alone, if so it gets nothing, init containers too
			if name, _ := cm["name"].(string); skip[name] {
				continue
			}
			cpath := fmt.Sprintf("%s/%s/%d", path, field, i)
			mount := map[string]any{"name": federationToken, "mountPath": ci.TokenDir, "readOnly": true}
			// checking if the container has mounts already, if so the mount is appended, otherwise the list is added with it
			if _, ok := cm["volumeMounts"]; ok {
				p.Ops = append(p.Ops, Op{Op: "add", Path: cpath + "/volumeMounts/-", Value: mount})
			} else {
				p.Ops = append(p.Ops, Op{Op: "add", Path: cpath + "/volumeMounts", Value: []any{mount}})
			}
			// checking if the container has env already, if so each variable is appended, otherwise the env list is added with them
			if existing, ok := cm["env"].([]any); ok {
				// going through the variables to append
				for _, e := range env {
					name := e.(map[string]any)["name"]
					// checking if the container sets this variable itself, if so its own value stays
					if slices.ContainsFunc(existing, func(x any) bool { xm, _ := x.(map[string]any); return xm["name"] == name }) {
						continue
					}
					p.Ops = append(p.Ops, Op{Op: "add", Path: cpath + "/env/-", Value: e})
					added = append(added, name.(string))
				}
			} else {
				p.Ops = append(p.Ops, Op{Op: "add", Path: cpath + "/env", Value: env})
				// recording each variable as added
				for _, e := range env {
					added = append(added, e.(map[string]any)["name"].(string))
				}
			}
		}
	}
	// the marker, on the Pod template, records the env vars added, so a translation back to the identity's own cloud removes only those
	// sorting the names, so the marker reads the same every run
	slices.Sort(added)
	meta := metaPath(base)
	// checking if the template has annotations, if so the marker is one more, otherwise the annotations are added with it
	if anns, ok, _ := unstructured.NestedMap(o.Object, meta...); ok && anns != nil {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/" + joinPointer(append(meta, federationMarker)), Value: strings.Join(slices.Compact(added), ",")})
	} else {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/" + joinPointer(meta), Value: map[string]any{federationMarker: strings.Join(slices.Compact(added), ",")}})
	}
	p.Why = append(p.Why, fmt.Sprintf("uses %s/%s, which keeps its %s identity: given the projected token and environment %s's webhook gives on its own platform, so the %s SDK works unchanged", id.Namespace, id.ServiceAccount, c.Name, t.m.For(ci.Webhook).Name, c.Name))
	return true
}

// tokenShape takes a cloud's identity settings, the kept identity, its Pod template's annotations and the object's name, and gives back the token's audience and expiration as the cloud's webhook sets them
// the audience is the ServiceAccount's annotation where the cloud reads one, the expiration the Pod's annotation, then the ServiceAccount's, then the webhook's default, kept in its range
func (t *translator) tokenShape(ci capability.CloudIdentity, id Identity, podAnn map[string]string, ref string) (string, int64) {
	audience := audienceOf(ci, id.annotations)
	ex := ci.Expiration
	// checking if the cloud says nothing of its token's lifetime, if so its a day, the most a projected token is issued for on these clouds
	if ex == nil {
		return audience, 86400
	}
	exp := ex.Default
	switch {
	// checking if the webhook refuses a Pod it can't give a token, if so the Pod's annotation alone is read when set, else the ServiceAccount's, and one that isn't a number refuses the Pod
	// Azure/azure-workload-identity@v1.6.3 pkg/webhook/webhook.go:398-424
	case ex.Refuses:
		v, from := podAnn[ex.Annotation], "the Pod's"
		if v == "" {
			v, from = id.annotations[ex.Annotation], "the ServiceAccount's"
		}
		if n, err := strconv.ParseInt(v, 10, 64); v != "" && err == nil {
			exp = n
		} else if v != "" {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its token expiration, %q by %s %s, isn't a number, so the source's webhook refused its Pods there. It's written as %d", ref, v, from, ex.Annotation, ex.Default))
			return audience, ex.Default
		}
	// the ServiceAccount's value, then the Pod's over it, each only when it reads as a number
	// aws/amazon-eks-pod-identity-webhook@v0.6.20 pkg/cache/cache.go:233-258, pkg/handler/handler.go:294-310
	default:
		for _, v := range []string{id.annotations[ex.Annotation], podAnn[ex.Annotation]} {
			if n, err := strconv.ParseInt(v, 10, 64); v != "" && err == nil {
				exp = n
			}
		}
	}
	switch {
	// checking if its in range, if so its written as it is
	case (ex.Min == 0 || exp >= ex.Min) && (ex.Max == 0 || exp <= ex.Max):
	// checking if the webhook refuses a Pod out of range, if so the default is written and its said
	case ex.Refuses:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its token expiration, %d seconds by %s, is outside the %d to %d the source's webhook takes, so the webhook refused its Pods there. It's written as %d", ref, exp, ex.Annotation, ex.Min, ex.Max, ex.Default))
		exp = ex.Default
	case ex.Min > 0 && exp < ex.Min:
		exp = ex.Min
	default:
		exp = ex.Max
	}
	return audience, exp
}

// skippedContainers takes a cloud's identity settings and a Pod template's annotations, and gives back the containers the Pod asks the webhook to leave alone, by name
// a comma list is read as CSV, the AWS webhook's way, which gives none for a list it can't read, any other separator splits the list with each name trimmed, Azure's way
func skippedContainers(ci capability.CloudIdentity, podAnn map[string]string) map[string]bool {
	out := map[string]bool{}
	sc := ci.SkipContainers
	if sc == nil || podAnn[sc.Annotation] == "" {
		return out
	}
	v := podAnn[sc.Annotation]
	var names []string
	if sc.Separator == "," {
		names, _ = csv.NewReader(strings.NewReader(v)).Read()
	} else {
		for _, n := range strings.Split(v, sc.Separator) {
			names = append(names, strings.TrimSpace(n))
		}
	}
	for _, n := range names {
		out[n] = true
	}
	return out
}

// cloudIdentities takes the identity reports --cloud read and gives back what no manifest shows, the role each EKS Pod Identity association gives, the AWS roles of reports that dont say how,
// and the roles Google Cloud grants ServiceAccounts directly, each by namespace/name
func cloudIdentities(reps []identity.Report) (podIdentity map[string]string, unmarked, direct map[string][]string) {
	podIdentity, unmarked, direct = map[string]string{}, map[string][]string{}, map[string][]string{}
	for _, r := range reps {
		switch {
		case r.Cloud == capability.AWS && r.Via == identity.PodIdentity:
			podIdentity[r.ServiceAccount] = r.Identity
		// a report of an export from before Via was written, which is the association's when the ServiceAccount's annotation names another role, podIdentityOf checks that
		case r.Cloud == capability.AWS:
			unmarked[r.ServiceAccount] = append(unmarked[r.ServiceAccount], r.Identity)
		case r.Cloud == capability.GCP && r.Identity == "direct":
			for _, st := range r.Statements {
				if !slices.Contains(direct[r.ServiceAccount], st.From) {
					direct[r.ServiceAccount] = append(direct[r.ServiceAccount], st.From)
				}
			}
		}
	}
	return podIdentity, unmarked, direct
}

// azureProxyAnn is the Pod annotation asking Azure Workload Identity's webhook for its proxy sidecar, pkg/normalize and pkg/verify keep the same key
const azureProxyAnn = "azure.workload.identity/inject-proxy-sidecar"

// proxyOff tells if an inject-proxy-sidecar value reads as off, false as ParseBool reads it, or no, off, disabled or empty, whatever the case
func proxyOff(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	b, err := strconv.ParseBool(v)
	return (err == nil && !b) || slices.Contains([]string{"no", "off", "disabled", ""}, v)
}

// proxyNotes takes the export's objects and, on an Azure target, says which Pods ask for no proxy sidecar in a way the webhook takes as yes, like "false"
// the webhook checks only that the key is there, shouldInjectProxySidecar in azure-workload-identity's pkg/webhook/webhook.go, so any value turns the proxy on
// it sees only Pods with the use label set to "true", its objectSelector in deploy/azure-wi-webhook.yaml, so the output's label is judged, the source's or the one labelPod adds
// a value that reads as on is what the user asked for and gets no note, and on another cloud no webhook reads the key
// a Pod with hostNetwork true and the key, any value, gets a note that the webhook rejects it, webhook.go's Handle refuses to add the proxy there
func (t *translator) proxyNotes(objs []*unstructured.Unstructured) {
	cl := t.m.Cloud(t.tgt.Cloud)
	// checking if the target runs on Azure, if not nothing reads the key
	if t.tgt.Cloud != "azure" || cl == nil || cl.Identity.PodLabel == "" {
		return
	}
	for _, o := range objs {
		// invoking podSpecPath for where the kind keeps its Pod spec, its defined in placement.go
		base, ok := podSpecPath(o.GetKind())
		// checking if the kind has no Pod spec
		if !ok {
			continue
		}
		v, found, _ := unstructured.NestedString(o.Object, append(metaPath(base), azureProxyAnn)...)
		hostNet, _, _ := unstructured.NestedBool(o.Object, append(slices.Clone(base), "hostNetwork")...)
		// checking if the key is there, and on the node's network or with a value that reads as off
		if !found || (!hostNet && !proxyOff(v)) {
			continue
		}
		// checking if the output's Pod has the use label set to "true", if not the webhook never sees it
		if !t.outputLabel(o, base, cl.Identity.PodLabel) {
			continue
		}
		// checking if the Pod is on the node's network, if so the webhook rejects it, which matters more than an unwanted proxy
		if hostNet {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s %s: the Pod has hostNetwork set to true and the annotation %s, so Azure Workload Identity's webhook refuses to create it. The webhook can't add its proxy sidecar to a Pod on the node's network, and any value of the key asks for one. Delete the key, or set hostNetwork to false.",
				o.GetKind(), qualified(o), azureProxyAnn))
			continue
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s %s: the Pod annotation %s is %q. Azure Workload Identity's webhook checks only that the key is there, so any value turns on the proxy sidecar. Delete the key to keep the proxy off.",
			o.GetKind(), qualified(o), azureProxyAnn, v))
	}
}

// outputLabel takes a Pod template's object, the path of its spec and a label, and tells if the translated object has the label set to "true"
// the source's label unless the patch removes or changes it, or the one the patch adds, like labelPod's, and false when the translation leaves the object out
func (t *translator) outputLabel(o *unstructured.Unstructured, base []string, label string) bool {
	path := append(append([]string{}, base[:len(base)-1]...), "metadata", "labels")
	labels, _, _ := unstructured.NestedStringMap(o.Object, path...)
	on := labels[label] == "true"
	// invoking pointer and escape for the paths an op would name, theyre defined in mapping.go and translate.go
	at := pointer(path)
	key := at + "/" + escape(label)
	// invoking findPatch for the object's patch, its defined in translate.go
	i := t.findPatch(o)
	// checking if the object has no patch, if so its labels are the source's
	if i < 0 {
		return on
	}
	// checking if the translation leaves the object out, if so no Pod of it is created
	if t.r.Patches[i].Delete {
		return false
	}
	// going through the patch's ops in order, each one that touches the label decides it
	for _, op := range t.r.Patches[i].Ops {
		switch {
		case op.Path == key && op.Op == "remove":
			on = false
		case op.Path == key:
			on = op.Value == "true"
		case op.Path == at && op.Op == "remove":
			on = false
		case op.Path == at:
			m, _ := op.Value.(map[string]any)
			on = m[label] == "true"
		}
	}
	return on
}

// metaPath takes the path of a Pod template's spec and gives back the path to its annotations
func metaPath(base []string) []string {
	return append(append([]string{}, base[:len(base)-1]...), "metadata", "annotations")
}

// injected takes an object and gives back the env var names an earlier translation injected into its Pod template, ok false when no marker records an injection
func injected(o *unstructured.Unstructured) (names []string, ok bool) {
	// invoking podSpecPath for where the kind keeps its Pod spec, its defined in placement.go
	base, isPod := podSpecPath(o.GetKind())
	// checking if the kind has no Pod spec, if so it has no injection
	if !isPod {
		return nil, false
	}
	v, found, _ := unstructured.NestedString(o.Object, append(metaPath(base), federationMarker)...)
	// checking if the template has no marker, if so no translation injected into it
	if !found {
		return nil, false
	}
	return strings.Split(v, ","), true
}

// removeFederation takes a patch, a Pod template's object and the env var names its marker records, and takes out what an earlier translation injected
// that is its token volume, the mounts, the env vars and the marker
// for a translation back to the identity's own cloud, whose webhook gives the Pods the same again, and would clash with a second mount at the same path
// a list left with no item is removed, so the template is as it was before the first translation
func (t *translator) removeFederation(p *Patch, o *unstructured.Unstructured, names []string) {
	base, _ := podSpecPath(p.Kind)
	spec, _, _ := unstructured.NestedMap(o.Object, base...)
	path := "/" + joinPointer(base)
	// removeFrom adds the ops that remove the matching items of a list, from the last, or the list itself when only matching items are in it
	removeFrom := func(at string, list []any, match func(map[string]any) bool) {
		var hits []int
		// noting the index of each matching item
		for i, x := range list {
			// checking if the item is a map that matches
			if m, _ := x.(map[string]any); m != nil && match(m) {
				hits = append(hits, i)
			}
		}
		// checking if no item matched, if so the list stays
		if len(hits) == 0 {
			return
		}
		// checking if every item matched, if so the list itself goes
		if len(hits) == len(list) {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: at})
			return
		}
		// removing from the last, so the earlier indexes stay right
		for i := len(hits) - 1; i >= 0; i-- {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: fmt.Sprintf("%s/%d", at, hits[i])})
		}
	}
	// going through each container of each kind, taking out the env vars and the token mount
	for _, field := range []string{"initContainers", "containers"} {
		cs, _ := spec[field].([]any)
		for i, c := range cs {
			cm, _ := c.(map[string]any)
			cpath := fmt.Sprintf("%s/%s/%d", path, field, i)
			env, _ := cm["env"].([]any)
			removeFrom(cpath+"/env", env, func(m map[string]any) bool { n, _ := m["name"].(string); return slices.Contains(names, n) })
			mounts, _ := cm["volumeMounts"].([]any)
			removeFrom(cpath+"/volumeMounts", mounts, func(m map[string]any) bool { return m["name"] == federationToken })
		}
	}
	// taking out the token volume
	vols, _ := spec["volumes"].([]any)
	removeFrom(path+"/volumes", vols, func(m map[string]any) bool { return m["name"] == federationToken })
	meta := metaPath(base)
	anns, _, _ := unstructured.NestedMap(o.Object, meta...)
	// checking if the marker is the template's only annotation, if so the annotations map goes, otherwise only the marker
	if len(anns) == 1 {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/" + joinPointer(meta)})
	} else {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/" + joinPointer(append(meta, federationMarker))})
	}
	p.Why = append(p.Why, fmt.Sprintf("the cloud identity token and settings an earlier translation added are taken out: on %s, its own webhook gives them again", t.tgt.Name))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
