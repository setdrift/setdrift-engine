// judges a container's image, where a reference like mcr.microsoft.com/containernetworking/v2/azure-cns:v1.8.19-1 runs path words and digits together and reads as random to randomLooking
// the credential patterns and the decode checks still run on the whole reference, only the random-looking check is narrowed to the tag

package redact

import "setdrift.io/setdrift-engine/internal/workcount"

var (
	// imageRef matches an OCI image reference strictly, an optional registry host and port, lower-case path components, an optional tag and an optional sha256 digest
	// its groups are the tag and the digest, the path components are lower-case by the spec, so a mixed-case random token cant pass as one
	imageRef = workcount.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*(?::[0-9]+)?/)?` +
		`[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)*` +
		`(?::([A-Za-z0-9_][A-Za-z0-9_.-]{0,127}))?(?:@(sha256:[0-9a-f]{64}))?$`)
	// containerList matches the path of an item in a pod spec's containers, initContainers or ephemeralContainers, in a Pod or any pod template
	containerList = workcount.MustCompile(`(?:^|\.)(?:containers|initContainers|ephemeralContainers)\[[^\]]*\]$`)
)

// maxImageRef is the longest reference judged as one, the spec caps a name at 255 characters, plus a tag and a digest
const maxImageRef = 255 + 1 + 128 + 1 + 71

// imageField takes the path of a map and a key in it and tells if the key is a container's image
func imageField(path, key string) bool {
	return key == "image" && containerList.MatchString(path)
}

// judgeImage takes a container's image and tells why its a secret, or empty when it isnt one
// a value that isnt a strict image reference is judged like any other string
// for a reference, the patterns, assignments and decoded text are checked on the whole value and the random-looking check on the tag alone
func judgeImage(s string) string {
	m := imageRef.FindStringSubmatch(s)
	// checking if its too long or not a strict reference, if so judge decides as for any string, its defined in assign.go
	if len(s) > maxImageRef || m == nil {
		return judge(s)
	}
	// invoking matchValue to check the credential patterns, its defined in patterns.go
	if why := matchValue(s); why != "" {
		return why
	}
	// invoking judgeDecoded for the assignment and decode checks, its defined in assign.go
	if why := judgeDecoded(s); why != "" {
		return why
	}
	// invoking randomLooking on the tag, a token pasted in as a tag is still caught, its defined in entropy.go
	if randomLooking(m[1]) {
		return "a random-looking image tag"
	}
	return ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
