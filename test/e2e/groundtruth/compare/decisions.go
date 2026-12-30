// answers a translation's decisions the way a user does, by writing choose in translate-decisions.yaml and translating again

package compare

import (
	"fmt"
	"slices"

	"sigs.k8s.io/yaml"
)

// decision is one entry of translate-decisions.yaml, only the fields the runner reads, the rest are kept as they are
type decision map[string]any

// Pending takes translate-decisions.yaml and gives back the features that wait for a choice, no choose and no default
func Pending(file []byte) ([]string, error) {
	ds, err := readDecisions(file)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range ds {
		if str(d["choose"]) == "" && str(d["default"]) == "" {
			out = append(out, str(d["feature"]))
		}
	}
	return out, nil
}

// Choose takes translate-decisions.yaml, a feature and an option, and gives back the file with that entry's choose set
// it fails when the file has no entry for the feature or the entry doesnt offer the option, since then the case's decision isnt the one translate asked
func Choose(file []byte, feature, option string) ([]byte, error) {
	ds, err := readDecisions(file)
	if err != nil {
		return nil, err
	}
	found := false
	for _, d := range ds {
		if str(d["feature"]) != feature {
			continue
		}
		found = true
		var opts []string
		if l, ok := d["options"].([]any); ok {
			for _, o := range l {
				opts = append(opts, str(o))
			}
		}
		// checking if translate offers the case's option, if not the case and translate disagree on what can be chosen
		if !slices.Contains(opts, option) {
			return nil, Faultf("decision %s offers %s, not %s", NameOf(feature), NamesOf(opts), NameOf(option))
		}
		d["choose"] = option
	}
	if !found {
		var have []string
		for _, d := range ds {
			have = append(have, str(d["feature"]))
		}
		return nil, Faultf("translate didnt ask decision %s, it asked %s", NameOf(feature), NamesOf(have))
	}
	out, err := yaml.Marshal(ds)
	return out, Within(err, "encoding translate-decisions.yaml")
}

// readDecisions takes translate-decisions.yaml and gives back its entries
func readDecisions(file []byte) ([]decision, error) {
	var ds []decision
	if err := yaml.Unmarshal(file, &ds); err != nil {
		return nil, Within(err, "decoding translate-decisions.yaml")
	}
	return ds, nil
}

// str gives back a YAML scalar as a string, empty for none
func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
