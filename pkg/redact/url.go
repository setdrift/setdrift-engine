// cleans the URLs other packages copy out of an object into the snapshot, like a release's chart repository, so no credential in one reaches an export

package redact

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
