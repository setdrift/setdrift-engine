// leaves out the node role mappings in kube-system's aws-auth on EKS, the ones that let a node's IAM role join the cluster as a node
// applied to another cluster they would give the source cluster's node roles node access to it, and a new EKS cluster maps its own node roles
// a mapping is a node's when its username is system:node:{{EC2PrivateDNSName}}, or system:node:{{SessionName}} for Fargate, its groups have system:nodes
// and every group is one EKS gives nodes, as AWS's docs write it, so a node role also granted system:masters or any other group stays
// https://docs.aws.amazon.com/eks/latest/userguide/auth-configmap.html
// aws-iam-authenticator reads mapRoles as YAML turned into JSON with encoding/json, so its keys match case-insensitively and aliases and merge keys are resolved
// https://github.com/kubernetes-sigs/aws-iam-authenticator/blob/ec3398087e543f86e7ef68f8f6bdda9d6dc8f954/pkg/mapper/configmap/configmap.go#L154-L158

package normalize

import (
	"bytes"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// AWSAuthNodeRolesDropped is the code of the finding on aws-auth whose node role mappings were left out, its Names are the roles' names and its Arns their full ARNs, for .setdrift-export
const AWSAuthNodeRolesDropped = "AWS_AUTH_NODE_ROLES_DROPPED"

// AWSAuthRolesUnread is the code of the finding on aws-auth whose mapRoles couldnt be read, its aliases add more than maxAliasNodes items or it doesnt write back without its node role mappings, so its kept as written
const AWSAuthRolesUnread = "AWS_AUTH_ROLES_UNREAD"

// configMapGK is the GroupKind of a ConfigMap, for looking up its rules in normalize.go
var configMapGK = schema.GroupKind{Kind: "ConfigMap"}

// nodeGroups are the groups EKS gives a node's role, Linux, Fargate and Windows, a mapping with any other group isnt only a node's
var nodeGroups = map[string]bool{"system:bootstrappers": true, "system:nodes": true, "system:node-proxier": true, "eks:kube-proxy-windows": true}

// AWSAuthNoRoleARN names a node mapping without a rolearn in the finding, and AWSAuthNotRoleARN one whose rolearn isnt an IAM role's ARN, which could hold an account ID
// theyre SetDrift's own words, the emitter writes them as prose and every other name as code
const (
	AWSAuthNoRoleARN  = "a mapping with no rolearn"
	AWSAuthNotRoleARN = "a mapping whose rolearn isn't a role ARN"
)

// maxAliasNodes caps the nodes resolving mapRoles' aliases may add to the ones written, so a document of nested aliases cant blow up
const maxAliasNodes = 10000

// awsAuthNodeRoles takes a ConfigMap and, when its kube-system's aws-auth and not EKS's own, removes the node role mappings from its mapRoles with a finding naming each role
// the other mappings and comments stay, rewritten with two-space indents, and mapRoles goes when nothing is left
func awsAuthNodeRoles(o *resource.Object) {
	// checking if its aws-auth, and if provenance found it EKS's own, if so its not exported and stays as captured in the snapshot
	if o.GetNamespace() != "kube-system" || o.GetName() != "aws-auth" || o.Provenance.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM {
		return
	}
	data, _ := o.Object["data"].(map[string]any)
	roles, _ := data["mapRoles"].(string)
	var parsed yaml.Node
	// checking if mapRoles reads as one yaml list, if not its left as it is
	if yaml.Unmarshal([]byte(roles), &parsed) != nil || len(parsed.Content) != 1 {
		return
	}
	// invoking count for the nodes as written, so the cap limits only what aliases add, its defined below
	budget := maxAliasNodes + count(&parsed)
	// invoking resolved for a copy with every alias replaced by what it points to and no anchors, so dropping a mapping cant leave an alias without its anchor, its defined below
	doc := resolved(&parsed, &budget)
	// checking if resolving went over the cap, if so mapRoles stays as is, node role mappings and all, with a finding saying to check it by hand
	if doc == nil && budget < 0 {
		// invoking AddFinding, its defined in pkg/resource/resource.go
		o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, AWSAuthRolesUnread,
			"couldn't read mapRoles, its aliases add more than %d items. It was kept as written and may still map the source cluster's node roles, so check it by hand before applying",
			maxAliasNodes)
		return
	}
	if doc == nil || doc.Content[0].Kind != yaml.SequenceNode {
		return
	}
	list := doc.Content[0]
	// invoking header for the comments and --- above the list, theyre written back as they were, its defined below
	head, comments := header(roles)
	// checking if theres a header, if so the parser's copy of its comments, on the document or the first mapping, is cleared so they arent written twice or lost with that mapping
	if head != "" {
		if doc.HeadComment == comments {
			doc.HeadComment = ""
		}
		if len(list.Content) > 0 && list.Content[0].HeadComment == comments {
			list.Content[0].HeadComment = ""
		}
	}
	var kept []*yaml.Node
	var dropped, arns []string
	// the comment above the list, which the parser puts on the first mapping, kept for the first mapping left when that one goes
	top := ""
	// going through each mapping, keeping the ones that arent a node's
	for i, m := range list.Content {
		// invoking nodeMapping to check, its defined below
		if arn, ok := nodeMapping(m); ok {
			// invoking roleName for the role's name without the account, its defined below
			name := AWSAuthNoRoleARN
			if arn != "" {
				name = roleName(arn)
			}
			dropped = append(dropped, name)
			// checking if its an IAM role's ARN, if so its kept whole for the finding's Arns, a mapping without one has none
			if name != AWSAuthNoRoleARN && name != AWSAuthNotRoleARN {
				arns = append(arns, arn)
			}
			if i == 0 {
				top = m.HeadComment
			}
			continue
		}
		// checking if this is the first mapping left after the first went, if so the comment above the list goes on it
		if len(kept) == 0 && top != "" {
			m.HeadComment = strings.TrimSpace(top + "\n" + m.HeadComment)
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
		// invoking encodeRoles to write the list back, its defined below
		out, ok := encodeRoles(doc, head, len(kept))
		// checking if it wrote back as a list of the kept mappings, if not mapRoles stays as written with a finding saying to check it by hand
		if !ok {
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, AWSAuthRolesUnread,
				"couldn't write mapRoles back without its node role mappings. It was kept as written and may still map the source cluster's node roles, so check it by hand before applying")
			return
		}
		data["mapRoles"] = out
	}
	// invoking AddFinding to say what was left out and why, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, AWSAuthNodeRolesDropped,
		"left out the node role mappings for %s, which would let the source cluster's nodes join any cluster this is applied to. "+
			"A new EKS cluster maps its own managed node groups and Fargate profiles, and a self-managed node group's or Karpenter's node role needs mapping by hand",
		strings.Join(dropped, ", "))
	// keeping the roles' names on the finding, sorted, for RESTORE.md's step, and their full ARNs, sorted, for .setdrift-export, where verify reads them
	f := o.Findings[len(o.Findings)-1]
	f.Names = slices.Compact(slices.Sorted(slices.Values(dropped)))
	f.Arns = slices.Compact(slices.Sorted(slices.Values(arns)))
}

// AWSAuthNodeRoles takes an object and, when its kube-system's aws-auth, removes the node role mappings from its mapRoles in place as the export does, giving back the roles' names and full ARNs, each sorted
// both are nil when nothing was removed, and the ARNs are nil when a removed mapping had no IAM role's ARN, so it cant match what an export recorded
// setdrift verify uses it to tell the export's own removal from a real difference, matching the ARNs, as one role name can be in many accounts
func AWSAuthNodeRoles(obj map[string]any) (names, arns []string) {
	o := &resource.Object{Unstructured: &unstructured.Unstructured{Object: obj}}
	// checking if its a ConfigMap, the rule only reads aws-auth's data
	if o.GetAPIVersion() != "v1" || o.GetKind() != "ConfigMap" {
		return nil, nil
	}
	// invoking awsAuthNodeRoles to remove them, its defined above
	awsAuthNodeRoles(o)
	// going through the findings it added for the one naming what it removed
	for _, f := range o.Findings {
		if f.GetCode() == AWSAuthNodeRolesDropped {
			// checking if a removed mapping had no role ARN, if so no ARNs are given back
			if slices.Contains(f.GetNames(), AWSAuthNoRoleARN) || slices.Contains(f.GetNames(), AWSAuthNotRoleARN) {
				return f.GetNames(), nil
			}
			return f.GetNames(), f.GetArns()
		}
	}
	return nil, nil
}

// nodeMapping takes one mapRoles item and tells if its a node's, giving back its role ARN, "" when it has none
// keys match case-insensitively, as aws-iam-authenticator reads them
// a key that repeats in another case is read by the authenticator from the bytewise last spelling, as sigs.k8s.io/yaml sorts the JSON keys, so such a mapping is kept rather than guessed at
func nodeMapping(m *yaml.Node) (string, bool) {
	// checking if its a mapping, if not its no node's
	if m.Kind != yaml.MappingNode {
		return "", false
	}
	// invoking merged for its keys with any merge keys applied, as aws-iam-authenticator reads them, its defined below
	pairs, ok := merged(m)
	// checking if a merge key holds what the authenticator cant read, if so its kept rather than guessed at
	if !ok {
		return "", false
	}
	var arn, user string
	nodes, others := false, false
	seen := map[string]bool{}
	// going through its keys and values
	for i := 0; i+1 < len(pairs); i += 2 {
		k, v := strings.ToLower(pairs[i].Value), pairs[i+1]
		// checking if a key read here repeats, if so its kept as not a node's
		if (k == "rolearn" || k == "username" || k == "groups") && seen[k] {
			return "", false
		}
		seen[k] = true
		switch k {
		case "rolearn":
			arn = v.Value
		case "username":
			user = v.Value
		case "groups":
			// checking if its a list, if not its no groups a node has
			if v.Kind != yaml.SequenceNode {
				others = true
			}
			// going through the groups, looking for system:nodes and for any group a node isnt given
			for _, g := range v.Content {
				nodes = nodes || g.Value == "system:nodes"
				others = others || !nodeGroups[g.Value]
			}
		}
	}
	return arn, nodes && !others && (user == "system:node:{{EC2PrivateDNSName}}" || user == "system:node:{{SessionName}}")
}

// merged takes a mapping and gives back its keys and values, each key then its value, with each merge key << replaced by the keys it merges in
// as in the YAML library aws-iam-authenticator reads with, go.yaml.in/yaml/v2, keys apply in order, so a merged key replaces one above it and a key below replaces a merged one,
// and of a list of merged mappings the earlier ones win
// a key written twice in the mapping itself stays twice, so nodeMapping keeps it rather than guessing
// it gives back false when a merge key holds something other than a mapping or a list of them, which that library refuses
func merged(m *yaml.Node) ([]*yaml.Node, bool) {
	var out []*yaml.Node
	var fromMerge []bool
	// put adds a key and value, first dropping the same key above, any of them when its merged in, only merged ones when its written here
	put := func(k, v *yaml.Node, merge bool) {
		for i := len(fromMerge) - 1; i >= 0; i-- {
			if out[2*i].Value == k.Value && (merge || fromMerge[i]) {
				out = slices.Delete(out, 2*i, 2*i+2)
				fromMerge = slices.Delete(fromMerge, i, i+1)
			}
		}
		out = append(out, k, v)
		fromMerge = append(fromMerge, merge)
	}
	// mergeIn adds the keys of one merged mapping, its own merge keys applied first
	mergeIn := func(n *yaml.Node) bool {
		if n.Kind != yaml.MappingNode {
			return false
		}
		pairs, ok := merged(n)
		for i := 0; ok && i+1 < len(pairs); i += 2 {
			put(pairs[i], pairs[i+1], true)
		}
		return ok
	}
	// going through its keys and values in order
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		// checking if its a key written here, not a merge key
		if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!merge" {
			put(k, v, false)
			continue
		}
		// checking if it merges one mapping or a list of them, the list from its last, so the earlier ones win
		switch v.Kind {
		case yaml.MappingNode:
			if !mergeIn(v) {
				return nil, false
			}
		case yaml.SequenceNode:
			for j := len(v.Content) - 1; j >= 0; j-- {
				if !mergeIn(v.Content[j]) {
					return nil, false
				}
			}
		default:
			return nil, false
		}
	}
	return out, true
}

// count gives back the nodes in n as written, an alias counted as one
func count(n *yaml.Node) int {
	c := 1
	for _, ch := range n.Content {
		c += count(ch)
	}
	return c
}

// resolved takes a parsed node and gives back a copy with each alias replaced by a copy of what it points to and every anchor removed
// it gives back nil when the copy would take more than budget nodes
func resolved(n *yaml.Node, budget *int) *yaml.Node {
	*budget--
	if *budget < 0 {
		return nil
	}
	// checking if its an alias, if so what it points to is copied in its place
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return nil
		}
		return resolved(n.Alias, budget)
	}
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml.Node, len(n.Content))
	// copying each child
	for i, ch := range n.Content {
		if c.Content[i] = resolved(ch, budget); c.Content[i] == nil {
			return nil
		}
	}
	return &c
}

// encodeRoles writes doc back as mapRoles after head, and checks it reads back as a list of n items
func encodeRoles(doc *yaml.Node, head string, n int) (string, bool) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	// checking if the document writes, it always does as it was just read
	if enc.Encode(doc) != nil || enc.Close() != nil {
		return "", false
	}
	out := head + b.String()
	var back yaml.Node
	// checking if it reads back as one list of n items, and into values, as aws-iam-authenticator reads it
	if yaml.Unmarshal([]byte(out), &back) != nil || len(back.Content) != 1 || back.Content[0].Kind != yaml.SequenceNode || len(back.Content[0].Content) != n {
		return "", false
	}
	var items []any
	if yaml.Unmarshal([]byte(out), &items) != nil || len(items) != n {
		return "", false
	}
	return out, true
}

// header gives back the lines of s up to and including a document start marker ---, when only comments and blank lines come before it, and those comments as the parser keeps them
// its "" when s doesnt start its document with ---
func header(s string) (string, string) {
	var head strings.Builder
	var comments []string
	for line := range strings.Lines(s) {
		head.WriteString(line)
		t := strings.TrimSpace(line)
		switch {
		case t == "":
		case strings.HasPrefix(t, "#"):
			comments = append(comments, t)
		case t == "---":
			return head.String(), strings.Join(comments, "\n")
		default:
			return "", ""
		}
	}
	return "", ""
}

// roleName takes a role ARN and gives back the role's name, without its path, like acme-shop-nodes, or AWSAuthNotRoleARN when its no IAM role's ARN, so no account ID is named
func roleName(arn string) string {
	prefix, role, ok := strings.Cut(arn, ":role/")
	name := role[strings.LastIndex(role, "/")+1:]
	// checking if its an IAM role's ARN with a name, in any partition
	if !ok || !strings.HasPrefix(prefix, "arn:") || !strings.Contains(prefix, ":iam::") || name == "" {
		return AWSAuthNotRoleARN
	}
	return name
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
