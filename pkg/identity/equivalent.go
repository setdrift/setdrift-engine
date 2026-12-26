// works out the target's equivalent of an identity's permissions, through the capability map's permission table, for translate
// what the table has becomes the target's action, the rest is listed with why, so an equivalent never grants more than its source

package identity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// Grant is one row of the permission table the source's identity has, with the target's actions for it and the source's resources it has it on
type Grant struct {
	// the table row's id, and what it lets the identity do in words
	Permission, What string
	// the target's actions for the row
	Actions []string
	// the source's resources the row was granted on
	Resources []string
}

// Unmapped is a source action that doesnt come over, and why
type Unmapped struct {
	// the source action, and why it doesnt come over
	Action, Why string
}

// Equivalent is the target's equivalent of a report, what comes over and what doesnt
type Equivalent struct {
	// the report the equivalent was worked out from
	Source Report
	// the target cloud
	To string
	// the table rows that come over, sorted by permission
	Grants []Grant
	// the source actions that dont come over, sorted by action
	Unmapped []Unmapped
}

// Map takes a report, a target cloud and the capability map and works out the target cloud's equivalent through m's permission table
// a grant it cant map exactly is listed in Unmapped instead of widened, so the equivalent never grants more than the source
func Map(r Report, to string, m *capability.Map) Equivalent {
	e := Equivalent{Source: r, To: to}
	// invoking denials and mapGrants for what comes over and what doesnt, with the denials taken first, theyre defined below
	grants, missing := mapGrants(r, to, m, denials(r.Statements))
	// going over the grants, invoking dedupe to drop repeated resources, its defined in report.go
	for _, g := range grants {
		g.Resources = dedupe(g.Resources)
		e.Grants = append(e.Grants, *g)
	}
	// sorting the grants and the unmapped actions, so the output is the same every run
	sort.Slice(e.Grants, func(i, j int) bool { return e.Grants[i].Permission < e.Grants[j].Permission })
	// collecting the unmapped actions with their reasons
	for a, why := range missing {
		e.Unmapped = append(e.Unmapped, Unmapped{a, why})
	}
	sort.Slice(e.Unmapped, func(i, j int) bool { return e.Unmapped[i].Action < e.Unmapped[j].Action })
	return e
}

// denials takes a report's statements and gives back every action they deny, a row any of them names doesnt come over, whatever resource it denies it on
func denials(sts []Statement) []string {
	var denied []string
	for _, st := range sts {
		// checking if its a denial, if so its actions are collected
		if st.Effect == "Deny" {
			denied = append(denied, st.Actions...)
		}
	}
	return denied
}

// mapGrants takes a report, the target cloud, the capability map and the denied actions, and gives back the rows that come over by their id, and the source actions that dont, each with why
func mapGrants(r Report, to string, m *capability.Map, denied []string) (map[string]*Grant, map[string]string) {
	grants := map[string]*Grant{}
	missing := map[string]string{}
	// going over the statements to map each grant
	for _, st := range r.Statements {
		// checking if its a grant
		if st.Effect != "Allow" {
			continue
		}
		// checking if the grant is narrower than it reads, a condition or every resource but some, if so none of it is mapped
		if st.Condition != "" || len(st.NotResources) > 0 {
			why := "applies only under a condition, grant it by hand with the same condition"
			// checking if theres no condition, if so its narrowed by its not-resources instead
			if st.Condition == "" {
				why = "applies to every resource but some, grant it by hand"
			}
			// listing each of the statement's actions with that reason
			for _, a := range st.Actions {
				missing[a] = why
			}
			continue
		}
		// going through the table's rows on the source's cloud, each the statement grants comes over
		for _, p := range m.PermissionsOn(r.Cloud) {
			// invoking p.Actions for the row's actions on the source cloud, its defined in pkg/capability/permissions.go
			src := p.Actions(r.Cloud)
			// invoking grantsAny to tell if the statement grants the row and no denial takes it back, its defined below
			if !grantsAny(st, src, denied) {
				continue
			}
			// the row's actions on the target cloud
			tgt := p.Actions(to)
			// checking if the target has no action for the row, if so the row's first source action is listed
			if len(tgt) == 0 {
				missing[src[0]] = fmt.Sprintf("%s has no permission that grants only this (%s)", cloudName(to), p.What)
				continue
			}
			// checking if the row has no grant yet, if so one is started
			g, ok := grants[p.ID]
			if !ok {
				g = &Grant{Permission: p.ID, What: p.What, Actions: tgt}
				grants[p.ID] = g
			}
			// adding the statement's resources to the row's grant
			g.Resources = append(g.Resources, st.Resources...)
		}
		// invoking unmapped to list the statement's own actions the table doesnt cover, its defined below
		unmapped(st, r.Cloud, m, missing)
	}
	return grants, missing
}

// unmapped takes an allow statement, the source cloud and the capability map, and adds to missing each of its actions that doesnt come over, with why
// a wildcard, an action the table doesnt have, and a grant of everything but some actions
func unmapped(st Statement, cloud string, m *capability.Map, missing map[string]string) {
	// going through the statement's own actions, those the table doesnt have are listed
	for _, a := range st.Actions {
		// checking if the action is a wildcard, or a single action the table doesnt have, invoking inTable, its defined below
		switch {
		case strings.ContainsAny(a, "*?"):
			missing[a] = "a wildcard, only the permissions SetDrift maps came over"
		case !inTable(m, cloud, a):
			missing[a] = "no equivalent SetDrift knows, grant it by hand"
		}
	}
	// checking if its a grant of everything but some actions, if so its listed as too broad
	if len(st.Actions) == 0 && len(st.NotActions) > 0 {
		missing["everything except "+strings.Join(st.NotActions, ", ")] = "too broad, only the permissions SetDrift maps came over"
	}
}

// grantsAny takes an allow statement, a row's actions and the denied actions, and tells if the statement grants one of them and no denial takes it back
// a statement grants an action by naming it, or as every action but its not-actions
func grantsAny(st Statement, actions, denied []string) bool {
	// going over the row's actions, the first one granted is enough
	for _, a := range actions {
		// invoking matches to tell if the statement names the action, its defined below, a statement with only not-actions allows every other action
		allowed := matches(st.Actions, a) || len(st.Actions) == 0 && len(st.NotActions) > 0
		// checking if its allowed and neither a not-action nor a denial takes it back
		if allowed && !matches(st.NotActions, a) && !matches(denied, a) {
			return true
		}
	}
	return false
}

// inTable takes the capability map, a cloud and an action and tells if the action is in any row on that cloud
// it ignores case, AWS and Azure actions are case-insensitive
func inTable(m *capability.Map, cloud, action string) bool {
	// going over every row's actions on the cloud
	for _, p := range m.PermissionsOn(cloud) {
		for _, a := range p.Actions(cloud) {
			// checking if its the action, ignoring case
			if strings.EqualFold(a, action) {
				return true
			}
		}
	}
	return false
}

// patternCache holds the compiled regexp for each pattern, so it is built once
var patternCache sync.Map

// compiledPattern takes a pattern and gives back its anchored case-insensitive regexp, * matching anything and ? one character
func compiledPattern(p string) *regexp.Regexp {
	// checking the cache for the pattern
	if re, ok := patternCache.Load(p); ok {
		return re.(*regexp.Regexp)
	}
	// turning the pattern into an anchored case-insensitive regexp, * to .* and ? to .
	re := "(?i)^" + strings.ReplaceAll(strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, ".*"), `\?`, ".") + "$"
	compiled := regexp.MustCompile(re)
	// caching the compiled regexp
	patternCache.Store(p, compiled)
	return compiled
}

// matches takes patterns and an action and tells if any pattern matches it, * matching anything and ? one character, ignoring case
func matches(patterns []string, action string) bool {
	// going over each pattern
	for _, p := range patterns {
		// checking if the pattern matches the action
		if compiledPattern(p).MatchString(action) {
			return true
		}
	}
	return false
}

// cloudName takes a cloud's id and gives back its name for people, an unknown id as it is
func cloudName(c string) string {
	// checking which cloud it is
	switch c {
	case capability.AWS:
		return "AWS"
	case capability.Azure:
		return "Azure"
	case capability.GCP:
		return "Google Cloud"
	}
	return c
}

// Placeholder takes the source cloud and a source resource and gives back what to fill in for it on the target, like <the target's resource for acme-orders>
func Placeholder(cloud, resource string) string {
	// invoking short for the readable part of the resource, without a trailing /*, its defined in words.go
	s := strings.TrimSuffix(short(cloud, resource), "/*")
	// checking if the source granted it on every resource, or on an entire project, subscription or resource group, if so the placeholder says to narrow it
	if s == "*" || strings.HasPrefix(s, "projects/") || strings.HasPrefix(s, "subscriptions/") || strings.HasPrefix(s, "resourceGroups/") {
		return "<every resource, as on the source: " + s + ", narrow it>"
	}
	return "<the target's resource for " + s + ">"
}

// Template gives back the equivalent as the target cloud's own template, an IAM policy, an Azure custom role or a Google custom role, with placeholders for the resources
// the user fills in the placeholders with the target's resources before applying it
func (e Equivalent) Template() ([]byte, error) {
	// the label that says where the template came from and that only mapped permissions are in it
	label := fmt.Sprintf("SetDrift: equivalent to what %s may do through %s on %s, only the permissions SetDrift maps", e.Source.ServiceAccount, e.Source.Identity, cloudName(e.Source.Cloud))
	// collecting every grant's target actions, and a placeholder for each of its resources, invoking Placeholder, its defined above
	var actions, scopes []string
	for _, g := range e.Grants {
		actions = append(actions, g.Actions...)
		for _, r := range g.Resources {
			scopes = append(scopes, Placeholder(e.Source.Cloud, r))
		}
	}
	scopes = dedupe(scopes)
	var v any
	// checking which cloud the template is for, each has its own format
	switch e.To {
	case capability.AWS:
		// an IAM policy with an Allow statement per grant, on that grant's placeholders
		var sts []map[string]any
		for _, g := range e.Grants {
			var res []string
			// collecting a placeholder for each of the grant's resources
			for _, r := range g.Resources {
				res = append(res, Placeholder(e.Source.Cloud, r))
			}
			sts = append(sts, map[string]any{"Sid": strings.ReplaceAll(g.Permission, "-", ""), "Effect": "Allow", "Action": g.Actions, "Resource": dedupe(res)})
		}
		v = map[string]any{"Version": "2012-10-17", "Statement": sts}
	case capability.Azure:
		// every Azure action in the table is a data action, on what the resource holds
		v = map[string]any{"Name": "setdrift " + strings.TrimSuffix(e.Source.File(), ".json"), "IsCustom": true, "Description": label,
			"Actions": []string{}, "NotActions": []string{}, "DataActions": actions, "NotDataActions": []string{}, "AssignableScopes": scopes}
	case capability.GCP:
		// a Google custom role, it holds no resources so the placeholders go in its description
		v = map[string]any{"title": "setdrift " + strings.TrimSuffix(e.Source.File(), ".json"), "stage": "GA", "includedPermissions": actions,
			"description": label + ". Grant it on " + strings.Join(scopes, ", ")}
	default:
		return nil, fmt.Errorf("no template for %s", e.To)
	}
	// encoding the template as indented JSON
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// turning off HTML escaping, the placeholders are <...>, which JSON would escape
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)
	return b.Bytes(), err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
