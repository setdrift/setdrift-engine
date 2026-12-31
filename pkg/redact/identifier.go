// the identifier rule: a UUID or a cloud resource's ID names something, it holds no secret, so no judge of a key, a name, a path or a word of an error hides it
// a user and restore need them as written, a claim's volume pvc-<uuid> or data-<uuid>, an object's UID, an Azure subscription and its resource IDs, an AWS instance, ENI, security group or subnet, a disk or a snapshot
// a UUID assigned to a name is a value, an identifier only when the name says its an id, like client_id=<uuid>, and a UUID joined to a secret-like word, like token-<uuid>, is a credential, the judges judge both

package redact

import (
	"setdrift.io/setdrift-engine/internal/workcount"
	"slices"
	"strings"
)

var (
	// uuidIn matches a UUID inside a name, in either case, identifierSpans checks no letter or digit is glued to it
	uuidIn = workcount.MustCompile(`[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`)
	// awsID matches an ID AWS makes for a resource, its prefix then 17 or 8 hex digits, like i-0123456789abcdef0, eni-, sg-, subnet-, vol-, snap- or fs-
	awsID = workcount.MustCompile(`(?:i|eni|sg|subnet|vpc|vol|snap|ami|igw|eigw|nat|rtb|acl|eipalloc|eipassoc|fs|fsap|fsmt|lt|tgw|tgw-attach|pcx|vpce|dopt|cvpn-endpoint|vgw|cgw|r)-(?:[0-9a-f]{17}|[0-9a-f]{8})`)
	// shaName matches a digest written in a name, like sha256-<hex> of a content-addressed file, identifierSpans checks its length
	shaName = workcount.MustCompile(`sha(1|224|256|384|512)-([0-9a-f]+)`)
	// assignedBefore matches a name and = or : at the end of what comes before a UUID, like client_id= or "token": ", its group is the name
	assignedBefore = workcount.MustCompile(`([A-Za-z_][A-Za-z0-9_.\-]*)["']?[ \t]*[=:][ \t]*["']?$`)
	// idName matches a name that says its value is an id, ending in id, uid, uuid or guid, like client_id or subscriptionId, or naming a subscription, a tenant or an account
	idName = workcount.MustCompile(`(?i:(?:^|[^a-z])(?:id|uid|uuid|guid|ids|subscriptions?|tenant|account)$)|[a-z0-9](?:Id|ID|Ids|IDs|Uid|UID)$`)
)

// identifierSpans gives back the byte ranges of a name, a key, a path or a word that are identifiers, which every judge keeps (partGroups in label.go)
// thats each UUID, each AWS resource ID, each sha<n>-<hex> of its algorithm's length, and each digest digestSpans proves, with no letter or digit glued to either end
// a UUID assigned to a name that isnt an id's, like token=<uuid> or x=<uuid>, or joined to a secret-like word, like token-<uuid>, isnt one (uuidKept), so a credential that looks like a UUID is still hidden
// an ARM ID is its words and its subscription's UUID, so its kept whole, as are a pvc-, disk- or snapshot-<uuid>, whose words are judged alone
func identifierSpans(s string) [][2]int {
	workcount.Add(len(s))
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
	workcount.Add(len(before))
	if g := assignedBefore.FindStringSubmatch(before); g != nil {
		return idName.MatchString(g[1]) && !secretName(g[1])
	}
	// checking each word before it, a secret-like one anywhere, like token (<uuid>), token--<uuid> or secrets/prod/<uuid>, means its a credential
	for _, w := range strings.FieldsFunc(before, func(r rune) bool { return !(r == '_' || r < 0x80 && alnum(byte(r))) }) {
		if secretName(w) {
			return false
		}
	}
	return true
}

// errorUUIDs takes error text and gives it back with each UUID that isnt in a place that names a resource as Placeholder, failing closed
// the places are an ARM ID's path, /subscriptions/<uuid> and every segment after it, an AWS ARN, an Azure subscription or tenant after those words, a volume or snapshot content Kubernetes names pvc-<uuid> or snapcontent-<uuid>, and a field whose name says its value is a request's,
// a correlation's, a client's, a tenant's, a subscription's or an object's id, like requestId: <uuid> or Correlation ID: <uuid>
// a UUID anywhere else is hidden, after the token is, in parentheses, in secrets/prod/<uuid>, and so is one outside an ARM ID or an ARN after a secret-like word on its line or the line before
func errorUUIDs(s string) string {
	if !strings.Contains(s, "-") {
		return s
	}
	locs := uuidIn.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range locs {
		// invoking errorUUIDKept, its defined below
		if errorUUIDKept(s, m[0], m[1]) {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(Placeholder)
		last = m[1]
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// idFieldName matches the name before a UUID in error text, one or two words then : or =, quoted or not, like requestId: or "Correlation ID": , its group is the name
var idFieldName = workcount.MustCompile(`([A-Za-z][A-Za-z0-9_.\-]*(?:[ \t]+[A-Za-z][A-Za-z0-9_.\-]*)?)["']?[ \t]*[=:][ \t]*["']?$`)

// idFields are the names, in lower case with only letters, whose value is a resource's or a request's id, a UUID after one is kept
var idFields = []string{"requestid", "correlationid", "clientid", "tenantid", "subscriptionid", "objectid", "principalid", "appid", "applicationid", "activityid", "operationid", "trackingid", "traceid"}

// errorUUIDKept tells if the UUID from i to j of error text s is in a place that names a resource, and no secret-like word comes before it on its line or the line before
func errorUUIDKept(s string, i, j int) bool {
	if !unglued(s, i, j) {
		return false
	}
	// the word the UUID is in, from the space before it
	ws := strings.LastIndexAny(s[:i], " \t\n\r\"'(") + 1
	word := strings.ToLower(s[ws:i])
	if strings.HasPrefix(word, "/subscriptions/") || strings.HasPrefix(word, "subscriptions/") || strings.HasPrefix(word, "arn:aws") {
		return true
	}
	// the line before and this line, up to the UUID, a secret-like word in them means what follows could be a secret, like secretId, a requestId after token:, secrets/pvc-<uuid> or the token in subscription <uuid>
	start := strings.LastIndexAny(s[:i], "\n\r")
	if start >= 0 {
		start = strings.LastIndexAny(s[:start], "\n\r") + 1
	} else {
		start = 0
	}
	// invoking secretName on each word, its defined in names.go
	for _, w := range strings.FieldsFunc(s[start:i], func(r rune) bool { return !(r == '_' || r == '-' || r < 0x80 && alnum(byte(r))) }) {
		if secretName(w) || secretName(strings.TrimSuffix(w, "s")) {
			return false
		}
	}
	// checking if SetDrift's own words name it, a subscription <uuid> or a tenant <uuid>, the Azure subscription or Entra tenant ID
	if before := strings.ToLower(strings.TrimRight(s[:i], " ")); ws == i && (strings.HasSuffix(before, " subscription") || strings.HasSuffix(before, " tenant")) && len(s[:i])-len(strings.TrimRight(s[:i], " ")) == 1 {
		return true
	}
	// checking if its a name Kubernetes makes from an object's UID, a claim's volume pvc-<uuid> or a snapshot's content snapcontent-<uuid>, alone or under a domain or a namespace
	for _, p := range []string{"pvc-", "snapcontent-"} {
		if rest, ok := strings.CutSuffix(word, p); ok && (rest == "" || strings.HasSuffix(rest, "/")) {
			return true
		}
	}
	// checking if a field that names an id comes right before it
	lineStart := strings.LastIndexAny(s[:i], "\n\r") + 1
	if g := idFieldName.FindStringSubmatch(s[lineStart:i]); g != nil {
		name := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' {
				return r
			}
			return -1
		}, strings.ToLower(g[1]))
		for _, f := range idFields {
			if strings.HasSuffix(name, f) {
				return true
			}
		}
	}
	return false
}

// unglued tells if the range from i to j of s has no letter or digit right before or after it, so an id glued into a longer run, like xvol-<id> or <uuid>ab, is no id
func unglued(s string, i, j int) bool {
	return (i == 0 || !alnum(s[i-1])) && (j == len(s) || !alnum(s[j]))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
