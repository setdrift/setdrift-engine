// tells what kind of SetDrift folder a path is, an export, a translation of one or an export's own platform set, so each command can say when it was given the wrong one
// an export's cluster directory has .setdrift-export, a translation is translations/<code> in it with its translation.yaml stamp, a platform set is platform/<cloud>/<dist> in it

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/translate"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// the kinds of folder folderKind tells apart
const (
	folderOther       = iota // none of these, like a folder of manifests
	folderExport             // an export, or a cluster's directory in one
	folderTranslation        // a translation, translations/<code> in a cluster's directory
	folderPlatformSet        // an export's own platform set, platform/<cloud>/<dist> in a cluster's directory
)

// folder is what folderKind found
type folder struct {
	kind int
	// root is the cluster's directory the folder belongs to, for a translation or a platform set
	root string
	// rel is the folder's path in the cluster's directory, like translations/te2g
	rel string
	// stamp is a translation's
	stamp *translate.Stamp
}

// folderKind tells what dir is, by the files SetDrift writes, not by its name alone
func folderKind(dir string) folder {
	abs, err := filepath.Abs(dir)
	// checking if the path can be made absolute, if not its no kind of SetDrift folder
	if err != nil {
		return folder{}
	}
	// checking if its a translation, its stamp says so
	if b, err := os.ReadFile(filepath.Join(abs, translate.StampFile)); err == nil { //#nosec G304 -- inside the directory the user named
		var st translate.Stamp
		// checking the stamp reads and names a target, a broken one doesnt make it a translation
		if yaml.Unmarshal(b, &st) == nil && st.To != "" {
			root := filepath.Dir(filepath.Dir(abs))
			return folder{kind: folderTranslation, root: root, rel: filepath.ToSlash(must(filepath.Rel(root, abs))), stamp: &st}
		}
	}
	// checking if its a cluster's directory or an export holding them
	if _, err := os.Stat(filepath.Join(abs, kustomize.ExportInfoFile)); err == nil {
		return folder{kind: folderExport, root: abs}
	}
	// the error is dropped, filepath.Glob only fails on a malformed pattern and this one is fixed
	if m, _ := filepath.Glob(filepath.Join(abs, "clusters", "*", kustomize.ExportInfoFile)); len(m) > 0 {
		return folder{kind: folderExport, root: abs}
	}
	// checking if its platform/<cloud>/<dist> in a cluster's directory, three levels up has .setdrift-export
	root := filepath.Dir(filepath.Dir(filepath.Dir(abs)))
	if filepath.Base(filepath.Dir(filepath.Dir(abs))) == "platform" {
		// checking for .setdrift-export there, if so its the export's own platform set
		if _, err := os.Stat(filepath.Join(root, kustomize.ExportInfoFile)); err == nil {
			return folder{kind: folderPlatformSet, root: root, rel: filepath.ToSlash(must(filepath.Rel(root, abs)))}
		}
	}
	return folder{}
}

// describe says what a translation is, like the EKS to GKE translation (te2g)
func (f folder) describe() string {
	// checking if the stamp is missing, if so theres nothing to name it by
	if f.stamp == nil {
		return "a translation"
	}
	name := func(d string) string {
		// checking if the platform has a name, an unknown one gets a description instead
		if n := platform.Distribution(d).Name(); n != "" {
			return n
		}
		return "a cluster on no known cloud"
	}
	code := f.stamp.Code
	// checking if the stamp has no code, an older translation is named by its directory instead
	if code == "" {
		code = filepath.Base(f.rel)
	}
	return "the " + name(f.stamp.From) + " to " + name(f.stamp.To) + " translation (" + code + ")"
}

// checkExportFolders refuses what export can't write to or read from, whatever --force says, with what to give instead
// -o takes an export's root, the directory holding clusters/, never a translation, a platform set, a cluster's directory or a place inside one
// --from-dir takes manifests, an export or a folder of them, never a translation or a platform set, which are changes to an export, not manifests of their own
func checkExportFolders(output, fromDir string) error {
	// checking if -o was given, if so it must be an export's root
	if output != "" {
		switch f := folderKind(output); {
		case f.kind == folderTranslation:
			return fmt.Errorf("-o %s is %s inside the export at %s, and an export can't go in it: a translation and an export aren't interchangeable. To export again, give the export's root, -o %s",
				output, f.describe(), f.root, exportRootOf(f.root))
		case f.kind == folderPlatformSet:
			return fmt.Errorf("-o %s is the export's own platform set (%s), and an export can't go in it. To export again, give the export's root, -o %s", output, f.rel, exportRootOf(f.root))
		}
		// checking if -o is a cluster's directory or inside one, an export there would nest inside the export
		if c := clusterDirAbove(output); c != "" {
			where := "inside the export's cluster directory " + c
			// checking if -o is the cluster's directory itself, if so it says so
			if abs, _ := filepath.Abs(output); abs == c {
				where = "an export's cluster directory"
			}
			return fmt.Errorf("-o %s is %s, and an export can't go in it. To export again, give the export's root, the directory holding clusters/: -o %s", output, where, exportRootOf(c))
		}
	}
	// checking if --from-dir was given, if so it must hold manifests
	if fromDir != "" {
		switch f := folderKind(fromDir); f.kind {
		case folderTranslation:
			return fmt.Errorf("--from-dir %s is %s, changes for another platform rather than manifests: a translation and an export aren't interchangeable. Export from the export, --from-dir %s, or from the cluster the translation was applied to", fromDir, f.describe(), f.root)
		case folderPlatformSet:
			return fmt.Errorf("--from-dir %s is the export's own platform set (%s), changes to the export rather than manifests: export from the export, --from-dir %s", fromDir, f.rel, f.root)
		}
	}
	return nil
}

// clusterDirAbove gives back the export's cluster directory dir is, or is inside, the nearest one with .setdrift-export, empty when theres none
func clusterDirAbove(dir string) string {
	abs, err := filepath.Abs(dir)
	// checking if the path can be made absolute, if not theres no cluster directory to find
	if err != nil {
		return ""
	}
	// walking up from dir to the filesystem root
	for d := abs; ; d = filepath.Dir(d) {
		// checking for .setdrift-export, if so d is the cluster directory
		if _, err := os.Stat(filepath.Join(d, kustomize.ExportInfoFile)); err == nil {
			return d
		}
		// checking if d is the filesystem root, if so theres nowhere left to look
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// exportRootOf gives back an export's root from its cluster's directory, two levels up from clusters/<cluster>
func exportRootOf(clusterDir string) string {
	return filepath.Dir(filepath.Dir(clusterDir))
}

// staleTranslation says when a translation is older than its export, so its overlay and decisions may be behind it, empty when it isnt
func staleTranslation(root, rel string, info *kustomize.ExportInfo) string {
	f := folderKind(filepath.Join(root, filepath.FromSlash(rel)))
	// checking if its a translation with an export to compare against, if not theres nothing to say
	if f.kind != folderTranslation || info == nil {
		return ""
	}
	ex, e1 := time.Parse(time.RFC3339, info.ExportedAt)
	tr, e2 := time.Parse(time.RFC3339, f.stamp.TranslatedAt)
	// checking if both times read and the export is the newer one, if not the translation isnt behind
	if e1 != nil || e2 != nil || !ex.After(tr) {
		return ""
	}
	return fmt.Sprintf("Note: the export was taken again (%s) after this translation (%s), so it may be behind it: run setdrift translate %s --to %s, which asks again about any decision whose object changed.",
		info.ExportedAt, f.stamp.TranslatedAt, exportRootOf(root), f.stamp.To)
}

// olderApplyNote says when verify found objects whose translation annotation differs from the translation's, applied from another run of it, empty when none
func olderApplyNote(r *verify.Report) string {
	n, from, to := 0, "", ""
	for _, d := range r.Diffs {
		for _, f := range d.Fields {
			// checking if the difference is the translation annotation, if so the object came from another run
			if strings.HasSuffix(f.Path, capability.TranslationAnnotation) || strings.Contains(f.Path, `"`+capability.TranslationAnnotation+`"`) {
				n++
				from, to = fmt.Sprint(f.Cluster), fmt.Sprint(f.Export)
				break
			}
		}
	}
	// checking if any were found, if not theres no note
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d of the differences are objects applied from another run of this translation (%s, where the export's is %s): apply the current translation.", n, from, to)
}

// keptTranslations says, for each translation an export kept from before, that its older than the export now and how to bring it in step
func keptTranslations(root, out string) []string {
	var lines []string
	// the error is dropped, no translations directory or one that cant be read means no translation to name here, the other commands report it
	entries, _ := os.ReadDir(filepath.Join(root, "translations"))
	for _, e := range entries {
		f := folderKind(filepath.Join(root, "translations", e.Name()))
		// checking if its a translation, anything else in translations/ is skipped
		if f.kind != folderTranslation {
			continue
		}
		lines = append(lines, fmt.Sprintf("Kept %s (translations/%s) and its decisions. It was made from the previous export: run setdrift translate %s --to %s to bring it in step.",
			f.describe(), e.Name(), out, f.stamp.To))
	}
	return lines
}

// must gives back a path, Rel only fails across volumes, which these never are
func must(s string, _ error) string { return s }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
