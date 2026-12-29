// writes RESTORE.md's notes on kube-system's aws-auth in the apply step
// an exported aws-auth replaces the new cluster's own when applied, and the node role mappings normalize left out need mapping again on the new cluster

package kustomize

import (
	"encoding/json"
	"path"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
)

// awsAuth writes the apply step's warning for a written aws-auth with mappings, a note when normalize couldnt read its mapRoles, and a note naming the node roles normalize left out
// the node roles are named whether or not aws-auth was written, EmptyAWSAuth leaves it out when nothing else was in it
func (d *restoreData) awsAuth(p *playbook) {
	// going through the written files for kube-system's aws-auth with mappings in it
	for _, w := range d.written {
		r := w.resource
		if w.referenceOnly || r.GetApiVersion() != "v1" || r.GetKind() != "ConfigMap" || r.GetNamespace() != "kube-system" || r.GetName() != "aws-auth" {
			continue
		}
		var m struct {
			Data map[string]string `json:"data"`
		}
		_ = json.Unmarshal([]byte(r.GetManifestJson()), &m)
		var keys []string
		// collecting the mapping keys it has, in the order EKS's docs list them
		for _, k := range []string{"mapRoles", "mapUsers", "mapAccounts"} {
			if _, ok := m.Data[k]; ok {
				keys = append(keys, "`"+k+"`")
			}
		}
		if len(keys) == 0 {
			continue
		}
		bucket := path.Dir(path.Dir(w.path))
		p.printf("**ConfigMap kube-system/aws-auth replaces the new cluster's own mappings.** "+
			"On a new EKS cluster that has an aws-auth, `apply --server-side` stops on a conflict over its %s with the manager that wrote %s, "+
			"and with `--force-conflicts` the export's entries replace the new cluster's, its node group mappings included. "+
			"Take `%s` out of `%s/kustomization.yaml` before applying, then merge its entries into the new cluster's aws-auth, or make an access entry for each. "+
			"A cluster whose authentication mode is API alone doesn't read aws-auth, only access entries.\n\n",
			andList(keys), text.Choose(len(keys) == 1, "it", "them"), strings.TrimPrefix(w.path, bucket+"/"), bucket)
	}
	// going through the resources for an aws-auth whose mapRoles normalize couldnt read, but EKS's own, which the export doesnt carry
	for _, r := range d.s.GetResources() {
		if !Platform(r) && hasFinding(r, awsAuthRolesUnread) {
			p.printf("**Node roles not checked.** The export couldn't read `mapRoles` in aws-auth, so it may still map the source cluster's node roles. " +
				"Check each `mapRoles` item by hand and take out any whose username is `system:node:{{EC2PrivateDNSName}}`, or `system:node:{{SessionName}}` for Fargate, before applying.\n\n")
			break
		}
	}
	var roles []string
	// collecting the node roles normalize left out, from aws-auth written or not, but EKS's own, which the export doesnt carry
	for _, r := range d.s.GetResources() {
		if Platform(r) {
			continue
		}
		for _, f := range r.GetFindings() {
			if f.GetCode() == awsAuthNodeRolesDropped {
				roles = append(roles, f.GetNames()...)
			}
		}
	}
	if len(roles) == 0 {
		return
	}
	// invoking nodeRoleWords for the names as markdown, its defined below
	named := nodeRoleWords(roles)
	p.printf("**Node roles left out.** The export left out the source cluster's node role mappings in aws-auth, for %s, so the source's nodes can't join the new cluster. "+
		"A new EKS cluster maps its own managed node groups and Fargate profiles. "+
		"For a self-managed node group or Karpenter's nodes, give the new cluster's node role an access entry of type `EC2_LINUX` or `EC2_WINDOWS`, "+
		"or a `mapRoles` item with username `system:node:{{EC2PrivateDNSName}}` and groups `system:bootstrappers` and `system:nodes`, "+
		"and `eks:kube-proxy-windows` for Windows nodes.\n\n", andList(named))
}

// nodeRoleWords takes the node roles normalize left out of aws-auth and gives back each for markdown prose, a role's name as inline code and normalize's words for a mapping without one as they are
// a role's name comes from the cluster, so inlineCode keeps anything in it from reading as markdown or HTML
func nodeRoleWords(roles []string) []string {
	named := make([]string, len(roles))
	// going through the roles
	for i, n := range roles {
		named[i] = n
		// checking if its a role's name, not normalize's words for a mapping without one, if so its code
		if n != awsAuthNoRoleARN && n != awsAuthNotRoleARN {
			named[i] = inlineCode(n)
		}
	}
	return named
}

// andList joins items for a sentence, "a, b and c"
func andList(items []string) string {
	if len(items) == 1 {
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
