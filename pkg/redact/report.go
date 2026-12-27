// hides a credential in what a capture says about itself, its findings and what it read, a kind, group, namespace or name that holds one, judged as a name is
// such an object is kept out (Process in redact.go), but a finding built from it, like SCOPE_UNKNOWN naming its kind, or a listed type from discovery, would still carry it

package redact

import (
	"strings"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the stand-ins shown in place of a value that holds a credential, by what it is
const (
	kindHidden      = "(kind hidden)"
	groupHidden     = "(group hidden)"
	namespaceHidden = "(namespace hidden)"
	nameHidden      = "(name hidden)"
	wordHidden      = "(hidden)"
)

// Findings takes the findings of a capture and replaces, in place, each kind, namespace and name in them that holds a credential, by nameWhy, with its stand-in, in the message too
// then each word of the message that holds one by itself, so a finding whose message names a value its fields dont is covered as well
func Findings(fs []*snapshotv1alpha1.Finding) {
	// going through each finding
	for _, f := range fs {
		msg := f.GetMessage()
		// hide takes a value and its stand-in and gives back the value, or the stand-in when it holds a credential, which the message then shows in its place
		hide := func(v, standIn string) string {
			if v == "" || nameWhy(v) == "" {
				return v
			}
			msg = strings.ReplaceAll(msg, v, standIn)
			return standIn
		}
		for i, k := range f.Kinds {
			f.Kinds[i] = hide(k, kindHidden)
		}
		for i, n := range f.Names {
			f.Names[i] = hide(n, nameHidden)
		}
		f.Namespace = hide(f.Namespace, namespaceHidden)
		// invoking hideWords for the words of the message, its defined below
		f.Message = hideWords(msg)
	}
}

// hideWords takes text and gives it back with each word, split by spaces, that holds a credential by nameWhy replaced with wordHidden
func hideWords(s string) string {
	words := strings.Fields(s)
	changed := false
	// going through the words
	for i, w := range words {
		if nameWhy(w) != "" {
			words[i] = wordHidden
			changed = true
		}
	}
	// checking if any word changed, if not the text is kept as it was, spacing included
	if !changed {
		return s
	}
	return strings.Join(words, " ")
}

// Scope takes what a capture read and replaces, in place, each group and kind of a type listed, left out or not read, and each namespace of one not read, that holds a credential with its stand-in
// a custom resource's kind comes from discovery, so a CRD whose kind holds one would put it in the snapshot
func Scope(sc *snapshotv1alpha1.ReadScope) {
	// checking if theres a scope at all
	if sc == nil {
		return
	}
	// hide takes a value and its stand-in and gives back the value, or the stand-in when it holds a credential
	hide := func(v, standIn string) string {
		if v == "" || v == "*" || nameWhy(v) == "" {
			return v
		}
		return standIn
	}
	for _, t := range sc.Listed {
		t.Group, t.Kind = hide(t.Group, groupHidden), hide(t.Kind, kindHidden)
	}
	for _, t := range sc.Skipped {
		t.Group, t.Kind = hide(t.Group, groupHidden), hide(t.Kind, kindHidden)
	}
	for _, u := range sc.Unread {
		u.Group, u.Kind, u.Namespace = hide(u.Group, groupHidden), hide(u.Kind, kindHidden), hide(u.Namespace, namespaceHidden)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
