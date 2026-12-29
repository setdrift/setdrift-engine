// writes the cloud resources step of RESTORE.md, for objects of operators that create real cloud resources, like an ACK Bucket
// export holds them back in cloud-resources/, which no kustomization lists, since applied to a second cluster its controller would manage the same resource as the source's
// two clusters fighting over one bucket, and deleting the object from either could delete the bucket itself, so the step moves each one on purpose, one controller at a time

package kustomize

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// cloudResourcesDir is where export holds back cloud-resource operator objects, no kustomization lists it
const cloudResourcesDir = "cloud-resources"

// cloudResourcesReadme is cloud-resources/README.md
const cloudResourcesReadme = `# Cloud resources

These objects belong to operators that create and manage real cloud
resources, like an S3 bucket for an ACK Bucket. They aren't in any
kustomization.yaml, so applying the export doesn't apply them.

Applied as they are to a second cluster, its operator would manage the same
resource as the source cluster's: two clusters fighting over one resource,
and deleting the object from either could delete the resource itself.

RESTORE.md's "Cloud resources" step moves each one to the new cluster on
purpose, one controller at a time. For a cluster on another cloud,
setdrift translate asks what to do with each of them.

ACK's AdoptedResource objects aren't moved. RESTORE.md says why.
`

// heldResource is one cloud-resource operator object export held back, with its operator
type heldResource struct {
	// the file export wrote the object to, with the resource
	file writtenFile
	// the operator that manages the object's cloud resource, with its retain and adopt settings
	op *capability.CloudResourceOperator
}

// cloudResources writes the step that moves each held-back object, and no step when there are none
func (d *restoreData) cloudResources(p *playbook) {
	// checking if anything was held back, if not theres no step
	if len(d.held) == 0 {
		return
	}
	p.section("Cloud resources")
	p.printf("%s/ holds %s of operators that create and manage real cloud resources. "+
		"They aren't applied with the rest: applied as is here, the new cluster's operator would manage the same resource as the source's, "+
		"and deleting the object from either cluster could delete the resource itself.\n\n",
		cloudResourcesDir, text.Plural(len(d.held), "object", "objects"))
	p.printf("| Object | Operator | File |\n|---|---|---|\n")
	// writing a table row per held-back object
	for _, h := range d.held {
		r := h.file.resource
		// the name comes from the snapshot, so its a code span cell leaves no backtick in, and comment no control character, comment is defined in internal/shellmd
		p.printf("| %s `%s` | %s | `%s` |\n", textCell(r.Kind), cell(comment(qualifiedRef(r))), cell(h.op.Name), cell(h.file.path))
	}
	p.printf("\n**To leave a resource with the source cluster**, leave it as it is: the source's operator keeps managing it. " +
		"**For a cluster on another cloud**, `setdrift translate` asks what to do with each one.")
	// checking if any is a kind thats never moved, like ACK's AdoptedResource, if so a sentence says so, its step below says why
	var stays []string
	n := 0
	for _, h := range d.held {
		r := h.file.resource
		if group, _, _ := strings.Cut(r.ApiVersion, "/"); h.op.Stays(group, r.Kind) {
			n++
			// the kind comes from the snapshot, textCell is defined in internal/shellmd
			if k := textCell(r.Kind); !slices.Contains(stays, k) {
				stays = append(stays, k)
			}
		}
	}
	switch {
	case n == 1:
		p.printf(" The %s isn't moved. Its step below says why.", stays[0])
	case n > 1:
		p.printf(" %s objects aren't moved. Their steps below say why.", strings.Join(stays, " and "))
	}
	p.printf("\n\n")
	p.printf("**To move one to this cluster, on the same cloud**, install its operator here first, then hand the resource over one controller at a time.\n\n")
	// writing the steps and commands that move each object
	for _, h := range d.held {
		r := h.file.resource
		res := kubectlRef(r)
		ns := ""
		// checking if its namespaced, if so the commands name the namespace
		if r.Namespace != "" {
			ns = " -n " + argWord(r.Namespace)
		}
		// checking if its a kind thats never moved, like ACK's AdoptedResource, if so the step says not to apply it and why
		if group, _, _ := strings.Cut(r.ApiVersion, "/"); h.op.Stays(group, r.Kind) {
			// the name comes from the snapshot, so its a code span, inlineCode is defined in internal/shellmd
			p.printf("Don't apply %s %s (%s) here. %s.%s\n\n", textCell(r.Kind), inlineCode(qualifiedRef(r)), h.op.Name, h.op.StayNote, madeObject(r))
			continue
		}
		p.printf("%s %s, with %s:\n\n", textCell(r.Kind), inlineCode(qualifiedRef(r)), h.op.Name)
		p.printf("1. On the source cluster, set %s, so deleting its object leaves the resource in place.\n", h.op.Retain)
		p.printf("2. Delete its object from the source cluster. The resource stays, and no cluster manages it until you apply it here.\n")
		// checking if the operator needs a setting to adopt the resource, if so the step names it
		if h.op.Adopt != nil {
			p.printf("3. Apply it here with %s: %s.\n\n", h.op.Adopt, h.op.AdoptNote)
		} else {
			p.printf("3. Apply it here: %s.\n\n", h.op.AdoptNote)
		}
		lines := []string{retainCommand(h.op.Retain, ns, res),
			fmt.Sprintf(`kubectl --context "$SRC"%s delete %s`, ns, res)}
		// checking if adopting takes an annotation, if so its added as the object is applied
		if h.op.Adopt != nil && h.op.Adopt.Annotation != "" {
			lines = append(lines, fmt.Sprintf(`kubectl annotate --local -f %s %s -o yaml | kubectl --context "$DST" apply --server-side -f -`,
				shellWord(h.file.path), shellWord(h.op.Adopt.Annotation+"="+h.op.Adopt.Value)))
		} else {
			lines = append(lines, fmt.Sprintf(`kubectl --context "$DST" apply --server-side -f %s`, shellWord(h.file.path)))
		}
		// the lines are one command for block, so a refused value never leaves the delete without the retain before it
		p.code(strings.Join(lines, "\n"))
	}
}

// madeObject names the object an AdoptedResource made, from its spec.kubernetes kind and metadata, as a sentence starting with a space, empty when the spec doesnt name one
func madeObject(r *snapshotv1alpha1.Resource) string {
	var m struct {
		Spec struct {
			Kubernetes struct {
				Kind     string `json:"kind"`
				Metadata struct {
					Namespace string `json:"namespace"`
					Name      string `json:"name"`
				} `json:"metadata"`
			} `json:"kubernetes"`
		} `json:"spec"`
	}
	// checking if the manifest reads and names a kind and name, if not theres nothing to say
	if json.Unmarshal([]byte(r.ManifestJson), &m) != nil || m.Spec.Kubernetes.Kind == "" || m.Spec.Kubernetes.Metadata.Name == "" {
		return ""
	}
	k := m.Spec.Kubernetes
	// the object is made in the AdoptedResource's namespace when its metadata names none
	ns := k.Metadata.Namespace
	if ns == "" {
		ns = r.Namespace
	}
	ref := k.Metadata.Name
	if ns != "" {
		ref = ns + "/" + ref
	}
	kind := k.Kind
	// checking if the kind isnt a plain name, the manifest can hold anything, if so its a code span too
	if !plainKind.MatchString(kind) {
		kind = inlineCode(kind)
	}
	return fmt.Sprintf(" This one made %s %s.", kind, inlineCode(ref))
}

// plainKind is a kind as Kubernetes names them, letters and digits starting with a letter
var plainKind = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)

// retainCommand is the command that sets an operator's retain setting on the source's object
func retainCommand(s capability.Setting, ns, res string) string {
	// checking if the setting is an annotation, if not its a field in the spec
	if s.Annotation != "" {
		return fmt.Sprintf(`kubectl --context "$SRC"%s annotate %s %s --overwrite`, ns, res, shellWord(s.Annotation+"="+s.Value))
	}
	// a spec field, as a merge patch built from its dotted path
	parts := strings.Split(s.Field, ".")
	patch := fmt.Sprintf("%q", s.Value)
	// wrapping the value in one object per step of the path, from the last step out
	for i := len(parts) - 1; i >= 0; i-- {
		patch = fmt.Sprintf("{%q:%s}", parts[i], patch)
	}
	return fmt.Sprintf(`kubectl --context "$SRC"%s patch %s --type merge -p %s`, ns, res, shellWord(patch))
}

// kubectlRef names an object for kubectl by its kind and group, like bucket.s3.services.k8s.aws/acme-orders
func kubectlRef(r *snapshotv1alpha1.Resource) string {
	group, _, _ := strings.Cut(r.ApiVersion, "/")
	// checking if the apiVersion has a group, the core group has none
	if !strings.Contains(r.ApiVersion, "/") {
		group = ""
	}
	kind := strings.ToLower(r.Kind)
	// checking if theres a group, if so its added to the kind, like bucket.s3.services.k8s.aws
	if group != "" {
		kind += "." + group
	}
	// invoking argWord, a kind kubectl could read as an option leaves the commands out, its defined in internal/shellmd
	return argWord(kind + "/" + r.Name)
}

// qualifiedRef is namespace/name, or the name alone for a cluster-scoped object
func qualifiedRef(r *snapshotv1alpha1.Resource) string {
	// checking if its cluster-scoped, if so the name stands alone
	if r.Namespace == "" {
		return r.Name
	}
	return r.Namespace + "/" + r.Name
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
