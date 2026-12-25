// cleans the URLs other packages copy out of an object into the snapshot, like a release's chart repository, so no credential in one reaches an export

package redact

// CleanURL takes a URL and gives it back without its userinfo, query and fragment, and false when it should be dropped instead
// it drops a URL that doesnt parse, or still holds an @ or reads as a credential once cleaned, its the rule Kustomize's origin repos get in origin.go
func CleanURL(u string) (string, bool) {
	// invoking cleanRepo to do the cleaning, its defined in origin.go
	return cleanRepo(u)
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
