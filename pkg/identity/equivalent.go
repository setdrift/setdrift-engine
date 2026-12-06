// the target's equivalent of an identity's permissions, through the capability map's permission table, for translate
// what the table has becomes the target's action, the rest is listed with why, so an equivalent never grants more than its source

package identity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// Grant is one row of the permission table the source's identity has, with the target's actions for it and the source's resources it has it on
type Grant struct {
	Permission, What string
	Actions          []string
	Resources        []string
}

// Unmapped is a source action that doesnt come over, and why
type Unmapped struct {
	Action, Why string
}

// Equivalent is the target's equivalent of a report, what comes over and what doesnt
type Equivalent struct {
	Source   Report
	To       string
	Grants   []Grant
	Unmapped []Unmapped
}

// Map works out the target cloud's equivalent of a report through m's permission table
func Map(r Report, to string, m *capability.Map) Equivalent {
	e := Equivalent{Source: r, To: to}
	var denied []string
	// the denials first, a row any of them names doesnt come over, whatever resource it denies it on
	for _, st := range r.Statements {
		if st.Effect == "Deny" {
			denied = append(denied, st.Actions...)
		}
	}
	grants := map[string]*Grant{}
	missing := map[string]string{} // source action to why
	for _, st := range r.Statements {
		// checking if its a grant
		if st.Effect != "Allow" {
			continue
		}
		// checking if the grant is narrower than it reads, a condition or every resource but some, if so none of it is mapped
		if st.Condition != "" || len(st.NotResources) > 0 {
			why := "applies only under a condition, grant it by hand with the same condition"
			if st.Condition == "" {
				why = "applies to every resource but some, grant it by hand"
			}
			for _, a := range st.Actions {
				missing[a] = why
			}
			continue
		}
		// going through the table's rows on the source's cloud, each the statement grants comes over
		for _, p := range m.PermissionsOn(r.Cloud) {
			src := p.Actions(r.Cloud)
			// invoking grants to tell if the statement grants the row, its defined below
			if !grantsAny(st, src, denied) {
				continue
			}
			tgt := p.Actions(to)
			// checking if the target has the row, if not its listed
			if len(tgt) == 0 {
				missing[src[0]] = fmt.Sprintf("%s has no permission that grants only this (%s)", cloudName(to), p.What)
				continue
			}
			g, ok := grants[p.ID]
			if !ok {
				g = &Grant{Permission: p.ID, What: p.What, Actions: tgt}
				grants[p.ID] = g
			}
			g.Resources = append(g.Resources, st.Resources...)
		}
		// going through the statement's own actions, those the table doesnt have are listed
		for _, a := range st.Actions {
			switch {
			case strings.ContainsAny(a, "*?"):
				missing[a] = "a wildcard, only the permissions SetDrift maps came over"
			case !inTable(m, r.Cloud, a):
				missing[a] = "no equivalent SetDrift knows, grant it by hand"
			}
		}
		// checking if its a grant of everything but some actions
		if len(st.Actions) == 0 && len(st.NotActions) > 0 {
			missing["everything except "+strings.Join(st.NotActions, ", ")] = "too broad, only the permissions SetDrift maps came over"
		}
	}
	for _, g := range grants {
		g.Resources = dedupe(g.Resources)
		e.Grants = append(e.Grants, *g)
	}
	sort.Slice(e.Grants, func(i, j int) bool { return e.Grants[i].Permission < e.Grants[j].Permission })
	for a, why := range missing {
		e.Unmapped = append(e.Unmapped, Unmapped{a, why})
	}
	sort.Slice(e.Unmapped, func(i, j int) bool { return e.Unmapped[i].Action < e.Unmapped[j].Action })
	return e
}

// grantsAny tells if an allow statement grants one of the actions, by its actions or as every action but its not-actions, and no denial takes it back
func grantsAny(st Statement, actions, denied []string) bool {
	for _, a := range actions {
		allowed := matches(st.Actions, a) || len(st.Actions) == 0 && len(st.NotActions) > 0
		if allowed && !matches(st.NotActions, a) && !matches(denied, a) {
			return true
		}
	}
	return false
}

// inTable tells if an action is any row's on the cloud, ignoring case, AWS and Azure actions are case-insensitive
func inTable(m *capability.Map, cloud, action string) bool {
	for _, p := range m.PermissionsOn(cloud) {
		for _, a := range p.Actions(cloud) {
			if strings.EqualFold(a, action) {
				return true
			}
		}
	}
	return false
}

// matches tells if any pattern matches the action, * matching anything and ? one character, ignoring case
func matches(patterns []string, action string) bool {
	for _, p := range patterns {
		re := "(?i)^" + strings.ReplaceAll(strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, ".*"), `\?`, ".") + "$"
		if regexp.MustCompile(re).MatchString(action) {
			return true
		}
	}
	return false
}

// cloudName names a cloud for people
func cloudName(c string) string {
	switch c {
	case AWS:
		return "AWS"
	case Azure:
		return "Azure"
	case GCP:
		return "Google Cloud"
	}
	return c
}

// Placeholder gives back what to fill in for a source resource on the target, like <the target's resource for acme-orders>
func Placeholder(cloud, resource string) string {
	s := strings.TrimSuffix(short(cloud, resource), "/*")
	// checking if the source granted it on every resource, or a whole project, subscription or group
	if s == "*" || strings.HasPrefix(s, "projects/") || strings.HasPrefix(s, "subscriptions/") || strings.HasPrefix(s, "resourceGroups/") {
		return "<every resource, as on the source: " + s + ", narrow it>"
	}
	return "<the target's resource for " + s + ">"
}

// Template gives back the equivalent as the target cloud's own template, an IAM policy, an Azure custom role or a Google custom role, with placeholders for the resources
func (e Equivalent) Template() ([]byte, error) {
	label := fmt.Sprintf("SetDrift: equivalent to what %s may do through %s on %s, only the permissions SetDrift maps", e.Source.ServiceAccount, e.Source.Identity, cloudName(e.Source.Cloud))
	var actions, scopes []string
	for _, g := range e.Grants {
		actions = append(actions, g.Actions...)
		for _, r := range g.Resources {
			scopes = append(scopes, Placeholder(e.Source.Cloud, r))
		}
	}
	scopes = dedupe(scopes)
	var v any
	switch e.To {
	case AWS:
		var sts []map[string]any
		for _, g := range e.Grants {
			var res []string
			for _, r := range g.Resources {
				res = append(res, Placeholder(e.Source.Cloud, r))
			}
			sts = append(sts, map[string]any{"Sid": strings.ReplaceAll(g.Permission, "-", ""), "Effect": "Allow", "Action": g.Actions, "Resource": dedupe(res)})
		}
		v = map[string]any{"Version": "2012-10-17", "Statement": sts}
	case Azure:
		// every Azure action in the table is a data action, on what the resource holds
		v = map[string]any{"Name": "setdrift " + strings.TrimSuffix(e.Source.File(), ".json"), "IsCustom": true, "Description": label,
			"Actions": []string{}, "NotActions": []string{}, "DataActions": actions, "NotDataActions": []string{}, "AssignableScopes": scopes}
	case GCP:
		v = map[string]any{"title": "setdrift " + strings.TrimSuffix(e.Source.File(), ".json"), "stage": "GA", "includedPermissions": actions,
			"description": label + ". Grant it on " + strings.Join(scopes, ", ")}
	default:
		return nil, fmt.Errorf("no template for %s", e.To)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// the placeholders are <...>, which JSON would escape for HTML
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)
	return b.Bytes(), err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
