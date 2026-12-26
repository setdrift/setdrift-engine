// notes each RoleBinding and ClusterRoleBinding subject only the source cloud resolves, so a binding that grants access to no one on the target never passes silently

package translate

import (
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
)

// subjectShape is one kind of cloud identity a binding's subject names, recognized by its name's shape
type subjectShape struct {
	// Cloud is the id of the cloud that resolves it, like aws
	Cloud string
	// Kind is the subject kind it applies to, User or Group, empty for both
	Kind string
	// Name matches the subject's name
	Name *regexp.Regexp
	// What is the identity type, for the note
	What string
}

// email matches a name@domain address, the shape of a Google account, a Google Group and an Entra ID user principal name
var email = `^[^@\s:]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`

// subjectShapes are the cloud identity shapes, checked in order, the first match names the type, so a Google service account comes before a Google account
// SetDrift never maps them, which identity matches each on the target is the user's call
var subjectShapes = []subjectShape{
	{Cloud: "aws", Name: regexp.MustCompile(`^arn:aws[a-z-]*:iam::\d{12}:role/`), What: "IAM role (EKS)"},
	{Cloud: "aws", Name: regexp.MustCompile(`^arn:aws[a-z-]*:iam::\d{12}:user/`), What: "IAM user (EKS)"},
	{Cloud: "aws", Name: regexp.MustCompile(`^arn:aws[a-z-]*:sts::\d{12}:assumed-role/`), What: "IAM role session (EKS)"},
	{Cloud: "azure", Name: regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`), What: "Entra ID object (AKS)"},
	{Cloud: "azure", Kind: "User", Name: regexp.MustCompile(email), What: "Entra ID user (AKS)"},
	{Cloud: "gcp", Name: regexp.MustCompile(`^[^@\s]+@[^@\s]+\.iam\.gserviceaccount\.com$`), What: "Google service account"},
	{Cloud: "gcp", Kind: "User", Name: regexp.MustCompile(email), What: "Google account (GKE)"},
	{Cloud: "gcp", Kind: "Group", Name: regexp.MustCompile(email), What: "Google Group"},
}

// subjectIdentity takes a cloud id and a subject's kind and name, and gives back the identity type it names on that cloud, empty when it isnt one
func subjectIdentity(cloud, kind, name string) string {
	// checking if its a ServiceAccount or a Kubernetes name like system:masters, if so the cluster resolves it, any cloud
	if (kind != "User" && kind != "Group") || strings.HasPrefix(name, "system:") {
		return ""
	}
	// going through the shapes in order
	for _, s := range subjectShapes {
		// checking if the shape is the cloud's, fits the kind and matches the name
		if s.Cloud == cloud && (s.Kind == "" || s.Kind == kind) && s.Name.MatchString(name) {
			return s.What
		}
	}
	return ""
}

// cloudSubjects takes the export's objects and notes each binding whose subjects name a source cloud identity, when the target is another cloud
// the binding is copied as it is, the note says the target grants it to no one until the user binds the target's identity they choose
func (t *translator) cloudSubjects(objs []*unstructured.Unstructured) {
	src := t.m.For(t.from)
	// checking if the source is on no known cloud or the target is the same cloud, if so the subjects still resolve
	if src == nil || src.Cloud == "" || src.Cloud == t.tgt.Cloud {
		return
	}
	// going through the bindings
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		// checking if its a RoleBinding or ClusterRoleBinding
		if gvk.Group != "rbac.authorization.k8s.io" || (gvk.Kind != "RoleBinding" && gvk.Kind != "ClusterRoleBinding") {
			continue
		}
		subjects, _, _ := unstructured.NestedSlice(o.Object, "subjects")
		var found []string
		// going through its subjects, noting each that names a source cloud identity
		for _, s := range subjects {
			m, _ := s.(map[string]any)
			kind, _ := m["kind"].(string)
			name, _ := m["name"].(string)
			// invoking subjectIdentity for the identity type, its defined above
			if what := subjectIdentity(src.Cloud, kind, name); what != "" {
				found = append(found, fmt.Sprintf("%s %s as %s", kind, name, text.A(what)))
			}
		}
		if len(found) == 0 {
			continue
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s %s binds %s, which only %s resolves: it's copied as it is and grants access to no one on %s. Bind the %s identity each should be yourself, which one matches is your call",
			gvk.Kind, qualified(o), strings.Join(found, ", "), src.Name, t.tgt.Name, t.tgt.Name))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
