// keeps three settings whose names hold a secret word but whose values are known to hold no secret, each only where it really occurs and in the exact shape it has there
// GKE's kubedns-config-images ConfigMap in kube-system names each kube-dns container's image, its data key kubedns.token-broker-adc-init is the image of the token-broker-adc-init init container
// an OpenTelemetry Collector extension's additional_auth is the ID of another auth extension to chain with, as in the otelConfig of the EKS amazon-cloudwatch-observability add-on
// Config Sync's configmanagement.gke.io/token annotation is the Git commit it synced the object from, which target-profile copies into a profile for a GKE Service, kept only by ProfileValues, which only the profile check uses
// the same names anywhere else, an env var, a field, an annotation or a flag, are judged like any secret-like name

package redact

import (
	"regexp"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strings"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// gkeImageKey is the ConfigMap data key GKE writes the token-broker-adc-init image under
const gkeImageKey = "kubedns.token-broker-adc-init"

var (
	// googleRegistry matches the start of an image reference in a Google registry, gcr.io, gke.gcr.io, or a multi-region or regional *.gcr.io, *-docker.pkg.dev or *-artifactregistry.gcr.io
	// its group is the rest of the reference, the location is a GCP multi-region like us or europe or a region like us-central1, so a random host label isnt one
	googleRegistry = workcount.MustCompile(`^(?:gcr\.io|gke\.gcr\.io|` + gcpLocation + `(?:\.gcr\.io|-docker\.pkg\.dev|-artifactregistry\.gcr\.io))/(.+)$`)
	// refPiece splits an image reference's path components and tag into the words they are made of
	refPiece = workcount.MustCompile(`[._/-]+`)
	// hexPiece matches a word that is hex alone, digits and the letters a to f
	hexPiece = workcount.MustCompile(`^[0-9a-f]+$`)
	// digitPiece matches a word of digits alone, like the date 20250407 in a GKE tag
	digitPiece = workcount.MustCompile(`^[0-9]+$`)
	// letterPiece matches a word of lower-case letters alone
	letterPiece = workcount.MustCompile(`^[a-z]+$`)
	// imageComponent matches one path component of an image reference, two characters or more
	imageComponent = workcount.MustCompile(`^[a-z0-9][a-z0-9._-]*[a-z0-9]$`)
)

// gcpLocation matches a GCP multi-region, like us, eu or europe, or a region, one of those then a direction and a number, like us-central1, europe-west4 or northamerica-northeast2
const gcpLocation = `(?:us|eu|asia|europe|northamerica|southamerica|australia|me|africa)(?:-(?:central|east|west|north|south|northeast|northwest|southeast|southwest)[0-9]{1,2})?`

// holdGKEImage takes an object and, when its a ConfigMap whose kubedns.token-broker-adc-init key holds a pinned GKE image, takes that key out before the walk judges its data
// it gives back a function that puts it back as it was, called once the walk is done
func holdGKEImage(o *resource.Object) func() {
	// checking if its GKE's kube-system kubedns-config-images ConfigMap, the only object GKE writes the key in
	if o.GroupVersionKind().Group != "" || o.GetKind() != "ConfigMap" || o.GetNamespace() != "kube-system" || o.GetName() != "kubedns-config-images" {
		return func() {}
	}
	data, _ := o.Object["data"].(map[string]any)
	image, _ := data[gkeImageKey].(string)
	// invoking pinnedImage to check its a GKE image pinned by digest, its defined below
	if !pinnedImage(image) {
		return func() {}
	}
	delete(data, gkeImageKey)
	return func() { data[gkeImageKey] = image }
}

// gkeImageField takes the path of a live object's field, as diff writes paths, and its value, and tells if its the kubedns.token-broker-adc-init data key holding a pinned GKE image
// FieldValue isnt given the object, so the path and the value are all it can go on
func gkeImageField(path, value string) bool {
	return path == `data["`+gkeImageKey+`"]` && pinnedImage(value)
}

// pinnedImage takes a value and tells if its an image GKE pulls, a strict reference from a Google registry with at least a project and an image, a tag and a sha256 digest
// every word of its path and tag must read as a name or a version, never a hex run, a long run of letters and digits or a password, and its tag must hold a version number
// and at most one run of more than 8 digits, like a date
// a password, a user and password pair or a token is a strict reference too when its lower case or after a colon, but never has all of that
func pinnedImage(value string) bool {
	m := imageRef.FindStringSubmatch(value)
	// checking if its too long, not a strict reference, or without a tag or a digest
	if len(value) > maxImageRef || m == nil || m[1] == "" || m[2] == "" {
		return false
	}
	g := googleRegistry.FindStringSubmatch(value)
	// checking if its in a Google registry
	if g == nil {
		return false
	}
	path := strings.SplitN(strings.SplitN(g[1], "@", 2)[0], ":", 2)[0]
	components := strings.Split(path, "/")
	// checking if it names a project and an image at least, as GKE images do
	if len(components) < 2 {
		return false
	}
	// checking each path component and its words
	for _, c := range components {
		if !imageComponent.MatchString(c) || !plainWords(c) {
			return false
		}
	}
	tag := m[1]
	// checking the tag's words, that it holds a version number, at most one long digit run and isnt a credential pattern, matchValue is defined in patterns.go
	if !lowerTag.MatchString(tag) || !plainWords(tag) || !strings.ContainsAny(tag, "0123456789") || len(longDigits.FindAllString(tag, -1)) > 1 || matchValue(tag) != "" {
		return false
	}
	// invoking judgeImage for the patterns, decode checks and random-looking tag on the whole reference, its defined in image.go
	return judgeImage(value) == ""
}

var (
	// lowerTag matches an image tag in lower case, like gke_node_token_broker_init_20250407.00_p0, so a password with capitals in the tag isnt kept
	lowerTag = workcount.MustCompile(`^[a-z0-9_.-]*$`)
	// longDigits matches a run of more than 8 digits
	longDigits = workcount.MustCompile(`[0-9]{9,}`)
)

// plainWords takes a path component or a tag and tells if each of its words reads as a name or a version
// a word of digits alone, like a date, is up to 14 long, one of letters alone up to 12, one mixing letters and digits, like v1, p0 or k8s, up to 4, and none is a hex run of 16 or more
// at most 3 words mix letters and digits
func plainWords(s string) bool {
	workcount.Add(len(s))
	mixed := 0
	// checking each word
	for _, w := range refPiece.Split(s, -1) {
		switch {
		case w == "":
		case len(w) >= 16 && hexPiece.MatchString(w):
			return false
		case digitPiece.MatchString(w):
			if len(w) > 14 {
				return false
			}
		case letterPiece.MatchString(w):
			if len(w) > 12 {
				return false
			}
		case len(w) > 4:
			return false
		default:
			mixed++
		}
	}
	return mixed <= 3
}

var (
	// authExtensionID matches the ID of an OpenTelemetry Collector auth extension the CloudWatch agent chains, like sigv4auth/cw_k8s_otlp_logs_dest
	// its name is two to eight short words joined by underscores, the first of letters alone
	authExtensionID = workcount.MustCompile(`^(?:sigv4auth|awscloudwatchlogsprovisioner)/[a-z]{1,10}(?:_[a-z0-9]{1,10}){1,7}$`)
	// chainingExtension matches the key of an extension that chains another by additional_auth, headers_setter, the CloudWatch agent's awscloudwatchlogsprovisioner or agenthealth
	chainingExtension = workcount.MustCompile(`^(?:headers_setter|awscloudwatchlogsprovisioner|agenthealth)(?:/[A-Za-z0-9_.-]+)?:$`)
	// manyDigits matches a word mixing letters with 3 digits or more
	manyDigits = workcount.MustCompile(`[0-9].*[0-9].*[0-9]`)
)

// chainedAuth takes multi-line config text, the start of a line in it, and the name and value that line sets, and tells if its an extension's additional_auth naming another auth extension
// the line must sit in the block of an extension that chains another, under extensions:, and the extension it names must be declared as a key in the same text
func chainedAuth(text string, start int, name, value string) bool {
	// checking if its additional_auth with the shape of an extension ID, in text of more than one line
	if name != "additional_auth" || !strings.Contains(text, "\n") || !authExtensionID.MatchString(value) {
		return false
	}
	// checking each word of the ID's name, invoking manyDigits, a word mixing letters with 3 digits or more isnt a name
	for _, w := range strings.Split(value[strings.Index(value, "/")+1:], "_") {
		if letterPiece.MatchString(w) || digitPiece.MatchString(w) {
			continue
		}
		if manyDigits.MatchString(w) {
			return false
		}
	}
	lines := strings.Split(text[:start], "\n")
	// invoking parentLine to find the block the line is in and the block that one is in, its defined below
	ext, at := parentLine(lines, indent(text[start:]))
	if !chainingExtension.MatchString(strings.TrimSpace(ext)) {
		return false
	}
	top, _ := parentLine(lines[:at], indent(ext))
	if strings.TrimSpace(top) != "extensions:" {
		return false
	}
	// checking if the extension it names is declared as a key in the same text
	declared := workcount.MustCompile(`(?m)^[ \t]+` + regexp.QuoteMeta(value) + `:[ \t]*$`)
	return declared.MatchString(text)
}

// the keys target-profile sets Config Sync's annotations under, in an object's set
// the token is the Git commit Config Sync synced the object from, the resource ID, Git context and manager are written beside it on every object Config Sync applies
const (
	syncTokenSetting      = "metadata.annotations.configmanagement.gke.io/token"
	syncResourceIDSetting = "metadata.annotations.configsync.gke.io/resource-id"
	syncGitContextSetting = "metadata.annotations.configsync.gke.io/git-context"
	syncManagerSetting    = "metadata.annotations.configsync.gke.io/manager"
)

var (
	// profileService matches a Service's key in a target profile's objects, Service/<namespace>/<name>, both DNS labels
	profileService = workcount.MustCompile(`^Service/([a-z0-9]([a-z0-9-]*[a-z0-9])?)/([a-z0-9]([a-z0-9-]*[a-z0-9])?)$`)
	// gitCommit matches a Git commit hash as Config Sync writes it, 40 lower-case hex digits
	gitCommit = workcount.MustCompile(`^[0-9a-f]{40}$`)
)

// ProfileValues takes a target profile parsed from YAML and drops its secret values like Values does, giving back v and the paths it replaced
// the one difference is Config Sync's commit, kept by profileSyncTokens, so only a target profile's check keeps it and a live object or field never does
func ProfileValues(v any) (any, []string) {
	// invoking profileSyncTokens to take the commits out before the walk, its defined below
	kept := profileSyncTokens(v)
	v, paths := Values(v)
	// putting each commit back where it was
	for _, k := range kept {
		k.set[syncTokenSetting] = k.token
	}
	return v, paths
}

// syncToken is a Config Sync commit taken out of a target profile, and the set it came from
type syncToken struct {
	set   map[string]any
	token string
}

// profileSyncTokens takes a target profile parsed from YAML and takes out each Config Sync commit in it, giving back the set each came from and the commit
// a commit is only taken from a Service's set right under objects, read by the profile's structure so no key with a dot in it can stand in for a level
// and only when the set also holds Config Sync's resource ID for that Service, and its Git context or manager, as Config Sync writes them beside the token
// a token of 40 lower-case hex digits without those is judged like any other, as a GitHub, Datadog or CircleCI token can have that shape
func profileSyncTokens(v any) []syncToken {
	var kept []syncToken
	root, _ := v.(map[string]any)
	objects, _ := root["objects"].(map[string]any)
	for key, o := range objects {
		// checking if the object is a Service with a namespace and a name
		m := profileService.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		object, _ := o.(map[string]any)
		set, _ := object["set"].(map[string]any)
		token, _ := set[syncTokenSetting].(string)
		// checking if the token is a commit and Config Sync's own annotations for this Service are beside it
		if !gitCommit.MatchString(token) || set[syncResourceIDSetting] != "_service_"+m[1]+"_"+m[3] {
			continue
		}
		if _, ok := set[syncGitContextSetting].(string); !ok {
			if _, ok := set[syncManagerSetting].(string); !ok {
				continue
			}
		}
		delete(set, syncTokenSetting)
		kept = append(kept, syncToken{set, token})
	}
	return kept
}

// parentLine takes the lines before a line and that line's indent, and gives back the nearest line before it indented less, and its index, or empty and 0
func parentLine(lines []string, depth int) (string, int) {
	// going back through the lines, skipping blank ones
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if strings.TrimSpace(l) == "" {
			continue
		}
		if indent(l) < depth {
			return l, i
		}
	}
	return "", 0
}

// indent takes a line and gives back how many spaces and tabs it starts with
func indent(l string) int {
	return len(l) - len(strings.TrimLeft(l, " \t"))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
