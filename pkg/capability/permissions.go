// reads the permission table, permissions.yaml, which maps what an identity may do to each cloud's action, so an identity's permissions can be carried to another cloud

package capability

import (
	"fmt"
	"slices"

	"sigs.k8s.io/yaml"
)

// Permission is one thing an identity may do, with the action each cloud grants exactly that with, a row of permissions.yaml
type Permission struct {
	// ID names the row, like object-read
	ID string `json:"id"`
	// What says what the permission lets an identity do, for people
	What string `json:"what"`
	// AWS are AWS's actions for it, empty when AWS has none that grants exactly this
	AWS []string `json:"aws,omitempty"`
	// Azure are Azure's actions for it, empty when Azure has none that grants exactly this
	Azure []string `json:"azure,omitempty"`
	// GCP are Google Cloud's permissions for it, empty when it has none that grants exactly this
	GCP []string `json:"gcp,omitempty"`
}

// Actions takes a cloud's id, aws, azure or gcp, and gives back the permission's actions on that cloud, nil for any other id
func (p Permission) Actions(cloud string) []string {
	// checking which cloud it is
	switch cloud {
	case "aws":
		return p.AWS
	case "azure":
		return p.Azure
	case "gcp":
		return p.GCP
	}
	return nil
}

// permissionTable is permissions.yaml as its parsed
type permissionTable struct {
	// the table's rows
	Permissions []Permission `json:"permissions"`
}

// readPermissions reads the embedded permissions.yaml and gives back its rows, the table translate maps identities through
func readPermissions() ([]Permission, error) {
	b, err := files.ReadFile("permissions.yaml")
	if err != nil {
		return nil, err
	}
	var t permissionTable
	// parsing strictly so a misspelled key fails instead of being ignored
	if err := yaml.UnmarshalStrict(b, &t); err != nil {
		return nil, fmt.Errorf("permissions.yaml: %w", err)
	}
	return t.Permissions, nil
}

// checkPermissions takes the table's rows and gives back its problems, every row needs an id and what it is, two clouds at least, and no action may be in two rows
func checkPermissions(ps []Permission) []string {
	var errs []string
	ids := map[string]bool{}
	seen := map[string]string{} // cloud and action to the row its in
	// checking each row
	for _, p := range ps {
		where := "permissions.yaml: " + p.ID
		clouds := 0
		// going through each cloud's actions in the row
		for _, c := range []string{"aws", "azure", "gcp"} {
			// checking if the row has this cloud, if so it counts
			if len(p.Actions(c)) > 0 {
				clouds++
			}
			for _, a := range p.Actions(c) {
				// checking if another row has the action, if so its a problem since a target action must map back to one row
				if other, ok := seen[c+" "+a]; ok {
					errs = append(errs, fmt.Sprintf("%s: %s is in %s too", where, a, other))
				}
				seen[c+" "+a] = p.ID
			}
		}
		// checking if the row lacks an id or what it is, is listed twice, or is on fewer than two clouds
		switch {
		case p.ID == "" || p.What == "":
			errs = append(errs, where+": needs an id and what it is")
		case ids[p.ID]:
			errs = append(errs, where+": listed twice")
		case clouds < 2:
			errs = append(errs, where+": needs two clouds at least, or nothing maps through it")
		}
		ids[p.ID] = true
	}
	return errs
}

// PermissionsOn takes a cloud's id and gives back the rows with an action on that cloud, for mapping an identity's permissions from it
func (m *Map) PermissionsOn(cloud string) []Permission {
	var out []Permission
	// going through the rows
	for _, p := range m.Permissions {
		// checking if the row has an action on the cloud, if so its kept
		if len(p.Actions(cloud)) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// PermissionOf takes a cloud's id and one of its actions and gives back the row the action is in, nil when the table doesnt have it
func (m *Map) PermissionOf(cloud, action string) *Permission {
	// going through the rows
	for i, p := range m.Permissions {
		// checking if the row has the action on the cloud, if so the row goes back
		if slices.Contains(p.Actions(cloud), action) {
			return &m.Permissions[i]
		}
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
