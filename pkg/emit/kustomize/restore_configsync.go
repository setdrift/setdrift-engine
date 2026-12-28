// writes RESTORE.md's Config Sync note, which RootSyncs and RepoSyncs sync what's in the export from Git, and from which repository
// on GKE the fleet creates its RootSync, which is the platform's and left out of the export, so the note names its repository for the user to set again

package kustomize

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// configSync is a RootSync or RepoSync, as RESTORE.md shows it
type configSync struct {
	// kind is RootSync or RepoSync, and id its namespace/name
	kind, id string
	// where it syncs from, the repository or image, a Helm source's chart, the branch or tag, and the directory, each empty when not known
	repo, chart, revision, dir string
	// objects is how many written objects it syncs
	objects int
	// platform tells if the platform created it, so its not in the export
	platform bool
	// found tells if its in the snapshot
	found bool
}

// configSyncs gives back each RootSync and RepoSync the written objects name or the snapshot holds, by namespace/name, and how many written objects carry Config Sync's markers with no sync named, since theirs is gone
func (d *restoreData) configSyncs() (syncs map[string]*configSync, orphans int) {
	syncs = map[string]*configSync{}
	// going through the snapshot for its RootSyncs and RepoSyncs, the platform's too, theyre in the snapshot but not the export
	for _, r := range d.s.GetResources() {
		// invoking kube.Group for the api group, its defined in internal/kube/kube.go
		if kube.Group(r.ApiVersion) != "configsync.gke.io" || (r.Kind != "RootSync" && r.Kind != "RepoSync") {
			continue
		}
		m := d.manifests.of(r)
		s := &configSync{kind: r.Kind, id: r.Namespace + "/" + r.Name, found: true,
			platform: r.GetProvenance().GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM}
		// checking which kind of source it syncs from, Git unless it says otherwise
		switch str(m, "spec", "sourceType") {
		case "oci":
			s.repo, s.dir = shownSource(str(m, "spec", "oci", "image")), shownValue(str(m, "spec", "oci", "dir"))
		case "helm":
			// the chart is judged like the repository since it can be a URL
			s.repo, s.chart = shownSource(str(m, "spec", "helm", "repo")), shownSource(str(m, "spec", "helm", "chart"))
			s.revision = shownValue(str(m, "spec", "helm", "version"))
		default:
			s.repo, s.dir = shownSource(str(m, "spec", "git", "repo")), shownValue(str(m, "spec", "git", "dir"))
			s.revision = shownValue(cmp.Or(str(m, "spec", "git", "revision"), str(m, "spec", "git", "branch")))
		}
		syncs[s.id] = s
	}
	// going through what was written for what Config Sync syncs
	for _, w := range d.written {
		p := w.resource.GetProvenance()
		if p.GetSource() != snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC {
			continue
		}
		// checking if the sync is named, the classifier drops the name of one thats not in the cluster
		if p.GetManager() == "" {
			orphans++
			continue
		}
		s := syncs[p.GetManager()]
		// checking if the sync isnt in the snapshot, like one from before the classifier checked, if so its listed without where it syncs from
		if s == nil {
			s = &configSync{kind: syncKind(p.GetManager()), id: p.GetManager()}
			syncs[s.id] = s
		}
		s.objects++
		// checking if the repository isnt known yet, if so the object's git-context annotation names it, annotation is defined in manifest.go
		if s.repo == "" {
			var g struct{ Repo, Branch string }
			if json.Unmarshal([]byte(annotation(d.manifests.of(w.resource), "configsync.gke.io/git-context")), &g) == nil {
				s.repo, s.revision = shownSource(g.Repo), cmp.Or(s.revision, shownValue(g.Branch))
			}
		}
	}
	return syncs, orphans
}

// syncKind takes a sync as namespace/name and tells if its a RootSync or a RepoSync, every RootSync is in config-management-system
func syncKind(id string) string {
	// checking if its in Config Sync's own namespace, if so its a RootSync
	if ns, _, _ := strings.Cut(id, "/"); ns == "config-management-system" {
		return "RootSync"
	}
	return "RepoSync"
}

// configSyncNote says that Config Sync restores what it syncs, from which repositories, and what to set again for a RootSync the platform created
func configSyncNote(p *playbook, syncs map[string]*configSync, orphans int) {
	synced := 0
	// counting the objects synced
	for _, s := range syncs {
		synced += s.objects
	}
	// checking if any objects are synced, if so the note says Config Sync restores them
	if synced > 0 {
		p.printf("**Config Sync.** %s are synced from Git by Config Sync. Once Config\n"+
			"Sync runs in the new cluster with the same RootSyncs and RepoSyncs, it\n"+
			"syncs them again; the exported copies match what it applies.\n\n", text.Plural(synced, "object", "objects"))
	} else {
		p.printf("**Config Sync.** The source runs Config Sync. Once it runs in the new\n" +
			"cluster with the same RootSyncs and RepoSyncs, it syncs what they name.\n\n")
	}
	p.printf("| Sync | Syncs from | Revision | Directory | Objects | In this export |\n|---|---|---|---|---|---|\n")
	var fleet []string
	// sortedMapKeys is defined in restore.go, writing a table row per sync, cell is defined in manifest.go
	for _, k := range sortedMapKeys(syncs) {
		s := syncs[k]
		in := "yes"
		// checking if the platform created it or its not in the snapshot, if so its not in the export
		switch {
		case s.platform:
			in = "no, the platform's"
			// the name comes from the snapshot, so its a code span, inlineCode is defined in restore_controllers.go
			fleet = append(fleet, s.kind+" "+inlineCode(s.id))
		case !s.found:
			in = "no, not in the snapshot"
		}
		// the name and source come from the snapshot, so each is a code span, codeCell is defined in restore_secrets.go, sourceCell below
		from := sourceCell(s.repo)
		// checking if a Helm source names its chart, if so its its own span after the repository
		if s.chart != "" {
			from += " chart " + sourceCell(s.chart)
		}
		p.printf("| %s %s | %s | %s | %s | %d | %s |\n", s.kind, codeCell(s.id), from, sourceCell(s.revision), sourceCell(s.dir), s.objects, in)
	}
	p.printf("\n")
	// checking if the platform created some, like the RootSync GKE's fleet creates, if so the user sets the same source again
	if len(fleet) > 0 {
		one := len(fleet) == 1
		p.printf("The platform created %s, so %s not in this export. On GKE the\n"+
			"fleet creates its RootSync when Config Sync is turned on for the cluster.\n"+
			"Turn it on for the new cluster with the same source, revision and\n"+
			"directory as above, and Config Sync syncs the objects again.\n\n",
			strings.Join(fleet, ", "), map[bool]string{true: "it's", false: "they're"}[one])
	}
	// checking if some objects name a sync thats gone, if so the note says nothing syncs them
	if orphans > 0 {
		p.printf("%s Config Sync's markers, but the RootSync or RepoSync named\n"+
			"isn't in the cluster, so nothing syncs %s. Apply %s with the rest.\n\n",
			text.Plural(orphans, "object carries", "objects carry"), map[bool]string{true: "it", false: "them"}[orphans == 1], map[bool]string{true: "it", false: "them"}[orphans == 1])
	}
}

// shownSource takes the repository or image a sync names and gives it back safe for RESTORE.md, without a credential, query or fragment, empty when theres none
// a RootSync's repo can carry a token, as in https://user:token@host/repo, and so can the git-context annotation copied from it
func shownSource(u string) string {
	// checking if theres none, if so its left empty so the table says unknown
	if u == "" {
		return ""
	}
	// checking if it holds an HTML entity, like &#64; or &commat;, if so its hidden, since a markdown viewer shows it as an @
	if htmlEntity.MatchString(u) {
		return hiddenSource
	}
	// invoking redact.ShownSource to drop a credential or the whole source, keeping an image's digest and an SSH repo's git user, its defined in pkg/redact/url.go
	return redact.ShownSource(u)
}

// hiddenSource is what redact.ShownSource gives for a source it doesnt show, shownSource gives it too
const hiddenSource = "a URL that isn't shown since it may hold a credential"

// hiddenValue is what shownValue gives for a value that reads as a credential, so the table still says one was there
const hiddenValue = "not shown, it may hold a credential"

// shownValue takes a sync's revision, branch, directory or chart version and gives it back safe for RESTORE.md, or hiddenValue when it reads as a credential
// a branch like main, a tag like v1.2.3, a commit SHA and a directory like clusters/prod stay as written
func shownValue(v string) string {
	// invoking unescaped to judge it as its escapes read too, so u%3Apw%40host is judged as u:pw@host, its defined below
	d, ok := unescaped(v)
	// checking if escapes are left after the last round, or it holds an HTML entity a markdown viewer shows as an @, if so its hidden
	if !ok || htmlEntity.MatchString(v) {
		return hiddenValue
	}
	// invoking redact.HasCredential to check for a value thats unmistakably a credential, its defined in pkg/redact/embedded.go
	if redact.HasCredential(v) || redact.HasCredential(d) {
		return hiddenValue
	}
	// checking if it reads as a URL, or holds an @ or a query, if so its hidden unless CleanURL keeps it as written, since a short password like u:pw matches no pattern
	if strings.Contains(d, "://") || strings.ContainsAny(d, "@?\uFF20\uFE6B") {
		// invoking redact.CleanURL to drop a userinfo, query or fragment, its defined in pkg/redact/url.go
		if c, ok := redact.CleanURL(d); !ok || c != d {
			return hiddenValue
		}
	}
	return v
}

// escape is a percent escape, %40 for an @, and htmlEntity an HTML entity, like &#64;, &#x40; or &commat;
var (
	escape     = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	htmlEntity = regexp.MustCompile(`(?i)&(#[0-9]+|#x[0-9a-f]+|[a-z][a-z0-9]*);`)
)

// escapeRounds is how many levels of escapes unescaped undoes, more than any real branch or directory holds
const escapeRounds = 4

// unescaped takes a value and gives it back with its percent escapes undone, again while that changes it, so an escaped escape like %2540 reads as @ too
// only valid escapes are undone, so a stray % like 100% doesnt stop it, and false is given back when an escape is still left after the last round
func unescaped(v string) (string, bool) {
	// going through a few rounds, each undoing one level of escapes
	for range escapeRounds {
		u := escape.ReplaceAllStringFunc(v, func(e string) string {
			b, _ := strconv.ParseUint(e[1:], 16, 8)
			return string([]byte{byte(b)})
		})
		if u == v {
			return v, true
		}
		v = u
	}
	return v, !escape.MatchString(v)
}

// sourceCell gives back a sync's source field for its table cell, a code span, or as plain text unknown when its empty and the note when its hidden
func sourceCell(s string) string {
	// checking if its hidden or empty, if so the note is plain text
	if s == hiddenSource || s == hiddenValue || s == "" {
		return cell(orUnknown(s))
	}
	// invoking codeCell for the span, its defined in restore_secrets.go
	return codeCell(s)
}

// orUnknown gives back s, or unknown when its empty
func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
