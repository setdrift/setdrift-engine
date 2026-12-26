// cleans the URLs other packages copy out of an object into the snapshot, like a release's chart repository, so no credential in one reaches an export

package redact

import "strings"

// CleanURL takes a URL and gives it back without its userinfo, query and fragment, and false when it should be dropped instead
// it drops a URL that doesnt parse, or still holds an @ or reads as a credential once cleaned, its the rule Kustomize's origin repos get in origin.go
func CleanURL(u string) (string, bool) {
	// invoking cleanRepo to do the cleaning, its defined in origin.go
	return cleanRepo(u)
}

// hiddenURL is what ShownURL gives for a URL CleanURL drops, so a message still says a URL was there
const hiddenURL = "a URL that isn't shown since it may hold a credential"

// ShownURL takes a URL from user input, like a Kustomization's remote base, and gives it back safe to print in an error or log
// its the URL CleanURL gives, without its userinfo, query and fragment, or a phrase in its place when CleanURL drops it
func ShownURL(u string) string {
	// invoking CleanURL to clean it, its defined above
	if c, ok := CleanURL(u); ok {
		return c
	}
	return hiddenURL
}

// ShownSource takes a sync's source, a git repository, an OCI image or a Helm repository, and gives it back safe to print like ShownURL does
// a strict image reference is judged by the image rules, so a digest after its @ is kept, and an SSH repository keeps the git user its clone needs
func ShownSource(u string) string {
	s := strings.TrimSpace(u)
	// checking if its a strict image reference, if so judgeImage decides, its defined in image.go
	if s != "" && len(s) <= maxImageRef && imageRef.MatchString(s) {
		if judgeImage(s) == "" {
			return s
		}
		return hiddenURL
	}
	// invoking ShownURL to drop the userinfo, query and fragment, its defined above
	c := ShownURL(s)
	// checking if its hidden, or its userinfo isnt the git user alone, if so it stays as ShownURL gives it
	if c == hiddenURL || !gitUser(s) {
		return c
	}
	// checking if theres a scheme, if so git@ goes back after it
	if i := strings.Index(c, "://"); i >= 0 {
		return c[:i+len("://")] + "git@" + c[i+len("://"):]
	}
	return "git@" + c
}

// gitUser takes a repository and tells if its an SSH one whose whole userinfo is git, as in git@github.com:acme/shop.git or ssh://git@github.com/acme/shop.git
// the git user is the one GitHub, GitLab and Bitbucket clone over, its not a secret, any other user or a password isnt kept
func gitUser(s string) bool {
	host := s
	// checking if its an ssh:// URL, if so the host part starts after the scheme, any other scheme isnt SSH
	if after, ok := strings.CutPrefix(s, "ssh://"); ok {
		host = after
	} else if strings.Contains(s, "://") {
		return false
	}
	// checking if theres a slash, if so the host part ends there
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	return strings.HasPrefix(host, "git@") && strings.Count(host, "@") == 1
}

// cleanURLs takes a list of URLs and gives back each one cleaned, leaving out any CleanURL drops
func cleanURLs(us []string) []string {
	var out []string
	// going through each URL, keeping the ones that clean to something safe
	for _, u := range us {
		// invoking CleanURL to clean it, its defined above
		if c, ok := CleanURL(u); ok && c != "" {
			out = append(out, c)
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
