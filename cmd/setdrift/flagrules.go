// declares how flags relate, a flag that belongs under another, a flag that turns on another, and a flag that cant be used with another, and checks them before any command runs
// the relations live on the flags as annotations, so the cli enforces them in one place and the docs test checks the command pages show them

package main

import (
	"encoding/csv"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// the annotations a flag can carry, read by checkFlags below and by docs_test.go
const (
	// parentKey names the flag this one belongs under, its section goes inside the parent's on the command page
	parentKey = "setdrift.io/parent"
	// needsParentKey marks a flag that only works with its parent, so giving it alone is an error
	needsParentKey = "setdrift.io/needs-parent"
	// impliesParentKey marks a flag that turns its parent on, so giving it alone is the same as giving both
	impliesParentKey = "setdrift.io/implies-parent"
	// conflictsKey lists the flags this one cant be used with
	conflictsKey = "setdrift.io/conflicts"
	// reasonKey says why it cant, the start of the error, like "applies to reading a cluster"
	reasonKey = "setdrift.io/conflicts-reason"
)

// belongsUnder takes a flag set, a flag and its parent and records that the flag belongs under the parent
// needed tells if the flag only works with its parent, then giving it alone is an error
func belongsUnder(fs *pflag.FlagSet, flag, parent string, needed bool) {
	// invoking SetAnnotation to record the parent, a missing flag is a mistake in the code so it panics in every test
	if err := fs.SetAnnotation(flag, parentKey, []string{parent}); err != nil {
		panic(err)
	}
	// checking if the flag needs its parent, if so thats recorded too
	if needed {
		if err := fs.SetAnnotation(flag, needsParentKey, []string{"true"}); err != nil {
			panic(err)
		}
	}
}

// turnsOn takes a flag set, a flag and its on or off parent and records that the flag belongs under the parent and turns it on
// its for a setting that only makes sense with the parent on, like --cloud-cluster, so it needs no second flag
func turnsOn(fs *pflag.FlagSet, flag, parent string) {
	// invoking belongsUnder to record the parent, its defined above
	belongsUnder(fs, flag, parent, false)
	// invoking SetAnnotation to record it, a missing flag is a mistake in the code so it panics in every test
	if err := fs.SetAnnotation(flag, impliesParentKey, []string{"true"}); err != nil {
		panic(err)
	}
}

// cannotUseWith takes a flag set, why a flag cant be used with others, the flag and the others, and records it
// reason follows the flag in the error, like applies to reading a cluster in "--aws applies to reading a cluster, so it cannot be used with --from-dir"
func cannotUseWith(fs *pflag.FlagSet, reason, flag string, others ...string) {
	// invoking SetAnnotation to record both, a missing flag is a mistake in the code so it panics in every test
	if err := fs.SetAnnotation(flag, conflictsKey, others); err != nil {
		panic(err)
	}
	if err := fs.SetAnnotation(flag, reasonKey, []string{reason}); err != nil {
		panic(err)
	}
}

// checkFlags takes a command and checks the flags it was given against their relations, before it runs
// a flag given without the parent it needs, or with one it cant be used with, is an error rather than being ignored
func checkFlags(cmd *cobra.Command) error {
	fs := cmd.Flags()
	var err error
	// going through the flags that turn their parent on, setting each given one's parent first
	// the parent is then on for the command, but the checks below skip it, the flag that was typed carries the same conflicts and an error names that one
	implied := map[string]bool{}
	fs.VisitAll(func(f *pflag.Flag) {
		// checking if an error was already found, or this flag wasnt given or doesnt turn its parent on
		if err != nil || !f.Changed || len(f.Annotations[impliesParentKey]) == 0 {
			return
		}
		// checking if the parent wasnt given, if so its turned on
		if parent := f.Annotations[parentKey][0]; !fs.Changed(parent) {
			err = fs.Set(parent, "true")
			implied[parent] = true
		}
	})
	if err != nil {
		return err
	}
	// invoking checkNamespaceValues so an empty -n value is an error, its defined below
	if err := checkNamespaceValues(fs); err != nil {
		return err
	}
	// going through the flags in name order, so the first error is the same every time
	fs.VisitAll(func(f *pflag.Flag) {
		// checking if an error was already found, or this flag wasnt given or was only turned on above
		if err != nil || !f.Changed || implied[f.Name] {
			return
		}
		var given []string
		// going through the flags this one cant be used with, keeping those that were given
		for _, other := range f.Annotations[conflictsKey] {
			// checking if this one was given
			if fs.Changed(other) {
				given = append(given, display(fs.Lookup(other)))
			}
		}
		// checking if any were given, if so the error names this flag, the reason and each of them
		// a conflict is checked first, its the bigger mistake, like a cluster flag given with --from-dir
		if len(given) > 0 {
			// invoking display to name the flags, its defined below
			err = fmt.Errorf("%s %s, so it cannot be used with %s", display(f), f.Annotations[reasonKey][0], strings.Join(given, " or "))
			return
		}
		// checking if the flag needs its parent and the parent wasnt given
		if parent := f.Annotations[parentKey]; len(parent) == 1 && len(f.Annotations[needsParentKey]) > 0 && !fs.Changed(parent[0]) {
			err = fmt.Errorf("%s is for %s, so it cannot be used without it", display(f), display(fs.Lookup(parent[0])))
			return
		}
	})
	return err
}

// namespaceFlag takes a flag set, the field to fill and the usage text and registers --namespace (-n), a string list
// the list is wrapped so each value as typed is kept, pflag drops -n "" given after another -n, so the list alone cant show it
func namespaceFlag(fs *pflag.FlagSet, p *[]string, usage string) {
	fs.StringSliceVarP(p, "namespace", "n", nil, usage)
	f := fs.Lookup("namespace")
	f.Value = &rawSliceValue{Value: f.Value}
	// pflag only hides a [] default for its own list type, so the default is cleared to keep (default []) out of --help
	f.DefValue = ""
}

// rawSliceValue is a flag value that keeps each value as it was typed, so checkNamespaceValues can tell -n "" from -n shop, and a comma list from one name
type rawSliceValue struct {
	pflag.Value
	raw []string
}

// Set takes one given value, keeps it as typed, and passes it on to the wrapped value
func (v *rawSliceValue) Set(s string) error {
	v.raw = append(v.raw, s)
	return v.Value.Set(s)
}

// checkNamespaceValues takes a flag set and gives back an error when --namespace was given an empty value or one that isnt a namespace name
// like -n shop, or -n "" or -n shop,,stage, an empty namespace would otherwise read every namespace, and like -n " shop" or -n Shop, which no cluster can have
func checkNamespaceValues(fs *pflag.FlagSet) error {
	f := fs.Lookup("namespace")
	// checking if the command has no --namespace or it wasnt given, if so theres nothing to check
	if f == nil || !f.Changed {
		return nil
	}
	// every --namespace is registered by namespaceFlag, so its value keeps each value as typed, TestNamespaceFlagsKeepRaw checks it
	rv, ok := f.Value.(*rawSliceValue)
	if !ok {
		return nil
	}
	// going through each value as typed, splitting it at its commas the way pflag does
	for _, r := range rv.raw {
		// checking if the value is empty or only spaces, like -n "", if so theres no comma to blame
		if strings.TrimSpace(r) == "" {
			return fmt.Errorf("%s has an empty value", display(f))
		}
		// checking if the value has a line break, if so its refused, pflag reads only the first line of a comma list and drops the rest
		if strings.ContainsAny(r, "\r\n") {
			return fmt.Errorf("%s %q has a line break", display(f), r)
		}
		// the error is left out, pflag already read the value the same way when it was given and refused it if that failed
		parts, _ := csv.NewReader(strings.NewReader(r)).Read()
		for _, v := range parts {
			// checking if a part is empty, like -n shop, or -n shop,,stage, if so the comma is named
			if strings.TrimSpace(v) == "" {
				if strings.HasSuffix(strings.TrimSpace(r), ",") {
					return fmt.Errorf("%s has an empty value (check for a trailing comma)", display(f))
				}
				return fmt.Errorf("%s has an empty value (check for an extra comma)", display(f))
			}
			// invoking ParseNamespaces to check the part is a namespace name, its defined in pkg/collect
			if _, err := collect.ParseNamespaces([]string{v}); err == nil {
				continue
			}
			// checking if the part has spaces around it, if so thats the likely cause, a space after a comma when it came from a list
			if v != strings.TrimSpace(v) {
				if len(parts) > 1 && strings.HasPrefix(v, " ") {
					return fmt.Errorf("%s %q has a space (check for a space after a comma)", display(f), v)
				}
				return fmt.Errorf("%s %q has a leading or trailing space", display(f), v)
			}
			return fmt.Errorf("%s %q is not a namespace name (use lowercase letters, digits and '-')", display(f), v)
		}
	}
	return nil
}

// display gives back how an error names a flag, --name, with its short form after it when it has one, like --namespace (-n)
func display(f *pflag.Flag) string {
	// checking if the flag has no short form, if so its named by --name alone
	if f.Shorthand == "" {
		return "--" + f.Name
	}
	return "--" + f.Name + " (-" + f.Shorthand + ")"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
