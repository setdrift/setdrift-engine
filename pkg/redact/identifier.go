// the identifier rule: a UUID or a cloud resource's ID names something, it holds no secret, so no judge of a key, a name, a path or a word of an error hides it
// a user and restore need them as written, a claim's volume pvc-<uuid> or data-<uuid>, an object's UID, an Azure subscription and its resource IDs, an AWS instance, ENI, security group or subnet, a disk or a snapshot
// a UUID assigned to a name is a value, an identifier only when the name says its an id, like client_id=<uuid>, and a UUID joined to a secret-like word, like token-<uuid>, is a credential, the judges judge both

package redact

import (
	"regexp"
	"slices"
	"strings"
)

var (
	// uuidIn matches a UUID inside a name, in either case, identifierSpans checks no letter or digit is glued to it
	uuidIn = regexp.MustCompile(`[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`)
	// awsID matches an ID AWS makes for a resource, its prefix then 17 or 8 hex digits, like i-0123456789abcdef0, eni-, sg-, subnet-, vol-, snap- or fs-
	awsID = regexp.MustCompile(`(?:i|eni|sg|subnet|vpc|vol|snap|ami|igw|eigw|nat|rtb|acl|eipalloc|eipassoc|fs|fsap|fsmt|lt|tgw|tgw-attach|pcx|vpce|dopt|cvpn-endpoint|vgw|cgw|r)-(?:[0-9a-f]{17}|[0-9a-f]{8})`)
	// shaName matches a digest written in a name, like sha256-<hex> of a content-addressed file, identifierSpans checks its length
	shaName = regexp.MustCompile(`sha(1|224|256|384|512)-([0-9a-f]+)`)
	// assignedBefore matches a name and = or : at the end of what comes before a UUID, like client_id= or "token": ", its group is the name
	assignedBefore = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.\-]*)["']?[ \t]*[=:][ \t]*["']?$`)
	// joinedBefore matches a word and the - _ . / or spaces that join it to a UUID, like pvc-, token. or password then a space, its group is the word
	joinedBefore = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)(?:[_./-]|[ \t]+)$`)
	// idName matches a name that says its value is an id, ending in id, uid, uuid or guid, like client_id or subscriptionId, or naming a subscription, a tenant or an account
	idName = regexp.MustCompile(`(?i:(?:^|[^a-z])(?:id|uid|uuid|guid|ids|subscriptions?|tenant|account)$)|[a-z0-9](?:Id|ID|Ids|IDs|Uid|UID)$`)
)

// identifierSpans gives back the byte ranges of a name, a key, a path or a word that are identifiers, which every judge keeps (partGroups in label.go)
// thats each UUID, each AWS resource ID, each sha<n>-<hex> of its algorithm's length, and each digest digestSpans proves, with no letter or digit glued to either end
// a UUID assigned to a name that isnt an id's, like token=<uuid> or x=<uuid>, or joined to a secret-like word, like token-<uuid>, isnt one (uuidKept), so a credential that looks like a UUID is still hidden
// an ARM ID is its words and its subscription's UUID, so its kept whole, as are a pvc-, disk- or snapshot-<uuid>, whose words are judged alone
func identifierSpans(s string) [][2]int {
	var out [][2]int
	// checking if it could hold an id at all, every one has a - or a digest's : or =, which keeps the common name fast
	if !strings.ContainsAny(s, "-:=") {
		return nil
	}
	// invoking digestSpans for the digests, its defined in label.go
	out = append(out, digestSpans(s)...)
	if !strings.Contains(s, "-") {
		return out
	}
	for _, m := range uuidIn.FindAllStringIndex(s, -1) {
		// invoking uuidKept to check what comes before it, its defined below
		if !uuidKept(s[:m[0]]) {
			continue
		}
		if unglued(s, m[0], m[1]) {
			out = append(out, [2]int{m[0], m[1]})
		}
	}
	for _, m := range awsID.FindAllStringIndex(s, -1) {
		if unglued(s, m[0], m[1]) {
			out = append(out, [2]int{m[0], m[1]})
		}
	}
	for _, m := range shaName.FindAllStringSubmatchIndex(s, -1) {
		if m[5]-m[4] == digestLength[s[m[2]:m[3]]] && unglued(s, m[0], m[1]) {
			out = append(out, [2]int{m[0], m[1]})
		}
	}
	slices.SortFunc(out, func(a, b [2]int) int { return a[0] - b[0] })
	return out
}

// uuidKept takes what comes before a UUID and tells if the UUID is an identifier, failing closed on a value
// a UUID assigned to a name, after = or :, is a value, kept only when the name says its an id (idName) and isnt secret-like, like client_id= but never client_secret=, secret_id= or x=
// a UUID joined to a word, like pvc-, data- or subscriptions/, names an object, kept unless the word is secret-like, like token- or password.
func uuidKept(before string) bool {
	if g := assignedBefore.FindStringSubmatch(before); g != nil {
		return idName.MatchString(g[1]) && !secretName(g[1])
	}
	if g := joinedBefore.FindStringSubmatch(before); g != nil {
		return !secretName(g[1])
	}
	return true
}

// unglued tells if the range from i to j of s has no letter or digit right before or after it, so an id glued into a longer run, like xvol-<id> or <uuid>ab, is no id
func unglued(s string, i, j int) bool {
	return (i == 0 || !alnum(s[i-1])) && (j == len(s) || !alnum(s[j]))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
