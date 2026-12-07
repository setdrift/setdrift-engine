package capability

import (
	"fmt"
	"slices"

	"sigs.k8s.io/yaml"
)

// Permission is one thing an identity may do, with the action each cloud grants exactly that with, a row of permissions.yaml
type Permission struct {
	ID   string `json:"id"`
	What string `json:"what"`
	// AWS, Azure and GCP are each cloud's actions, empty when the cloud has none that grants exactly this
	AWS   []string `json:"aws,omitempty"`
	Azure []string `json:"azure,omitempty"`
	GCP   []string `json:"gcp,omitempty"`
}

// Actions gives back the permission's actions on a cloud, by its id, aws, azure or gcp
func (p Permission) Actions(cloud string) []string {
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

// permissionTable is permissions.yaml
type permissionTable struct {
	Permissions []Permission `json:"permissions"`
}

// readPermissions reads permissions.yaml, the table translate maps identities through
func readPermissions() ([]Permission, error) {
	b, err := files.ReadFile("permissions.yaml")
	if err != nil {
		return nil, err
	}
	var t permissionTable
	// UnmarshalStrict so a misspelled key fails instead of being ignored
	if err := yaml.UnmarshalStrict(b, &t); err != nil {
		return nil, fmt.Errorf("permissions.yaml: %w", err)
	}
	return t.Permissions, nil
}

// checkPermissions checks the table, every row has an id and what it is, is on two clouds at least, and no action is in two rows
func checkPermissions(ps []Permission) []string {
	var errs []string
	ids := map[string]bool{}
	seen := map[string]string{} // cloud and action to the row its in
	for _, p := range ps {
		where := "permissions.yaml: " + p.ID
		clouds := 0
		for _, c := range []string{"aws", "azure", "gcp"} {
			// checking if the row has this cloud
			if len(p.Actions(c)) > 0 {
				clouds++
			}
			for _, a := range p.Actions(c) {
				// checking if another row has the action, a target action must map back to one row
				if other, ok := seen[c+" "+a]; ok {
					errs = append(errs, fmt.Sprintf("%s: %s is in %s too", where, a, other))
				}
				seen[c+" "+a] = p.ID
			}
		}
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

// PermissionsOn gives back the rows with an action on the cloud
func (m *Map) PermissionsOn(cloud string) []Permission {
	var out []Permission
	for _, p := range m.Permissions {
		if len(p.Actions(cloud)) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// PermissionOf gives back the row an action of a cloud is in, nil when the table doesnt have it
func (m *Map) PermissionOf(cloud, action string) *Permission {
	for i, p := range m.Permissions {
		if slices.Contains(p.Actions(cloud), action) {
			return &m.Permissions[i]
		}
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
