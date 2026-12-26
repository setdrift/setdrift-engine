// leaves out the node role mappings in kube-system's aws-auth on EKS, the ones that let a node's IAM role join the cluster as a node
// applied to another cluster they would give the source cluster's node roles node access to it, and a new EKS cluster maps its own node roles
// a mapping is a node's when its username is system:node:{{EC2PrivateDNSName}}, or system:node:{{SessionName}} for Fargate, and its groups have system:nodes, as AWS's docs write it
// https://docs.aws.amazon.com/eks/latest/userguide/auth-configmap.html

package normalize

import (
	"bytes"
	"strings"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// AWSAuthNodeRolesDropped is the code of the finding on aws-auth whose node role mappings were left out
const AWSAuthNodeRolesDropped = "AWS_AUTH_NODE_ROLES_DROPPED"

// configMapGK is the GroupKind of a ConfigMap, for looking up its rules in normalize.go
var configMapGK = schema.GroupKind{Kind: "ConfigMap"}

// awsAuthNodeRoles takes a ConfigMap and, when its kube-system's aws-auth and not EKS's own, removes the node role mappings from its mapRoles with a finding naming each role
// the user's own mappings stay as written, and mapRoles goes when nothing is left, so applying the export keeps the new cluster's own
func awsAuthNodeRoles(o *resource.Object) {
	// checking if its aws-auth, and if provenance found it EKS's own, if so its not exported and stays as captured in the snapshot
	if o.GetNamespace() != "kube-system" || o.GetName() != "aws-auth" || o.Provenance.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM {
		return
	}
	data, _ := o.Object["data"].(map[string]any)
	roles, _ := data["mapRoles"].(string)
	var doc yaml.Node
	// checking if mapRoles reads as a yaml list, if not its left as it is
	if yaml.Unmarshal([]byte(roles), &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.SequenceNode {
		return
	}
	list := doc.Content[0]
	var kept []*yaml.Node
	var dropped []string
	// going through each mapping, keeping the ones that arent a node's
	for _, m := range list.Content {
		// invoking nodeMapping to check, its defined below
		if arn, ok := nodeMapping(m); ok {
			dropped = append(dropped, roleName(arn))
			continue
		}
		kept = append(kept, m)
	}
	// checking if no mapping was a node's, if so mapRoles stays exactly as written
	if len(dropped) == 0 {
		return
	}
	// checking if nothing is left, if so mapRoles goes
	if len(kept) == 0 {
		delete(data, "mapRoles")
	} else {
		list.Content = kept
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		// checking if the list writes back, it always does as it was just read, if not mapRoles stays as written and no finding is added
		if enc.Encode(list) != nil || enc.Close() != nil {
			return
		}
		data["mapRoles"] = b.String()
	}
	// invoking AddFinding to say what was left out and why, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, AWSAuthNodeRolesDropped,
		"left out the node role mappings for %s, which would let the source cluster's nodes join any cluster this is applied to; "+
			"a new EKS cluster maps its own managed node groups and Fargate profiles, and a self-managed node group's or Karpenter's node role needs mapping by hand",
		strings.Join(dropped, ", "))
}

// nodeMapping takes one mapRoles item and tells if its a node's, giving back its role ARN
func nodeMapping(m *yaml.Node) (string, bool) {
	// checking if its a mapping, if not its no node's
	if m.Kind != yaml.MappingNode {
		return "", false
	}
	var arn, user string
	nodes := false
	// going through its keys and values
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i].Value, m.Content[i+1]
		switch k {
		case "rolearn":
			arn = v.Value
		case "username":
			user = v.Value
		case "groups":
			// going through the groups, looking for system:nodes
			for _, g := range v.Content {
				nodes = nodes || g.Value == "system:nodes"
			}
		}
	}
	return arn, nodes && (user == "system:node:{{EC2PrivateDNSName}}" || user == "system:node:{{SessionName}}")
}

// roleName takes a role ARN and gives back the role's name, without its path, like acme-shop-nodes, or the value itself when its no role ARN
func roleName(arn string) string {
	_, role, ok := strings.Cut(arn, ":role/")
	// checking if its a role ARN
	if !ok {
		return arn
	}
	return role[strings.LastIndex(role, "/")+1:]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
