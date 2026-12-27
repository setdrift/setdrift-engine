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
	identityHidden  = "(identity hidden)"
	wordHidden      = "(hidden)"
)

// serviceAccountPrefix starts the username of a service account, system:serviceaccount:<namespace>:<name>
const serviceAccountPrefix = "system:serviceaccount:"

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
			// a value the message shows in parentheses, like SCOPE_UNKNOWN's kinds, would read ((kind hidden)), so the stand-in's own are enough
			msg = strings.ReplaceAll(msg, "("+standIn+")", standIn)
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

// wordPunctuation is what a word of a message can start or end with that isnt part of it, like the comma and parenthesis of (shop, web)
const wordPunctuation = `"'()[]{},;.`

// hideWords takes text and gives it back with each word, split by spaces, that holds a credential by nameWhy replaced with wordHidden
// the punctuation around a word is kept when the word holds one without it, so (shop, xoxb-...) reads (shop, (hidden))
func hideWords(s string) string {
	words := strings.Fields(s)
	changed := false
	// going through the words
	for i, w := range words {
		if nameWhy(w) == "" {
			continue
		}
		changed = true
		core := strings.TrimLeft(w, wordPunctuation)
		lead := w[:len(w)-len(core)]
		core = strings.TrimRight(core, wordPunctuation)
		trail := w[len(lead)+len(core):]
		// checking if the word holds one without its punctuation, if so the punctuation stays, otherwise the whole word goes
		if core != "" && nameWhy(core) != "" {
			words[i] = lead + wordHidden + trail
			continue
		}
		words[i] = wordHidden
	}
	// checking if any word changed, if not the text is kept as it was, spacing included
	if !changed {
		return s
	}
	return strings.Join(words, " ")
}

// Scope takes what a capture read and replaces, in place, each group and kind of a type listed, left out or not read, each namespace read, not readable or of a type not read, and the identity, that holds a credential with its stand-in
// a custom resource's kind comes from discovery, so a CRD whose kind holds one would put it in the snapshot, and a namespace's name or a service account's comes from the cluster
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
	for i, ns := range sc.Namespaces {
		sc.Namespaces[i] = hide(ns, namespaceHidden)
	}
	for i, ns := range sc.Unreadable {
		sc.Unreadable[i] = hide(ns, namespaceHidden)
	}
	// invoking hideIdentity for the identity, its defined below
	sc.Identity = hideIdentity(sc.Identity)
}

// hideIdentity takes the identity a capture read as and gives it back with what holds a credential replaced
// a service account's namespace and name are hidden each by itself, so system:serviceaccount:(namespace hidden):reader still says what it is, any other identity that holds one is hidden whole
func hideIdentity(id string) string {
	// checking if its a service account, if so its namespace and name are judged each by itself
	if rest, ok := strings.CutPrefix(id, serviceAccountPrefix); ok {
		if ns, name, ok := strings.Cut(rest, ":"); ok {
			if nameWhy(ns) != "" {
				ns = namespaceHidden
			}
			if nameWhy(name) != "" {
				name = nameHidden
			}
			id = serviceAccountPrefix + ns + ":" + name
		}
	}
	// checking if it still holds one, like a user name or one split across the parts, if so its hidden whole
	if id != "" && nameWhy(id) != "" {
		return identityHidden
	}
	return id
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
