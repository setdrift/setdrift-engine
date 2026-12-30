// tests that translating a stored snapshot with translate.FromSnapshot writes the same overlay as setdrift export then setdrift translate on the same objects

package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"setdrift.io/setdrift-engine/internal/version"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	"setdrift.io/setdrift-engine/pkg/translate"
)

// check that FromSnapshot on the snapshot setdrift export took writes the overlay setdrift translate writes from that export, file for file and byte for byte
func TestFromSnapshotMatchesTranslate(t *testing.T) {
	roundtrip := filepath.Join("..", "..", "pkg", "translate", "testdata", "roundtrip")
	for _, c := range []struct {
		name string
		// the manifests, one file each, copied into a directory for export --from-dir
		manifests string
		to        platform.Distribution
		// the flags setdrift translate takes, and the options they make
		flags []string
		opts  translate.Options
	}{
		{"EKS for GKE", filepath.Join(roundtrip, "eks.yaml"), platform.GKE, []string{"--unmatched", "keep-source"}, translate.Options{Unmatched: translate.KeepSource}},
		{"EKS for AKS, NetworkPolicies accepted", filepath.Join(roundtrip, "eks.yaml"), platform.AKS,
			[]string{"--unmatched", "leave-out", "--accept-unenforced-network-policies"}, translate.Options{Unmatched: translate.LeaveOut, AcceptUnenforced: true}},
		{"AKS for EKS", filepath.Join(roundtrip, "aks.yaml"), platform.EKS, []string{"--unmatched", "keep-source"}, translate.Options{Unmatched: translate.KeepSource}},
		// leave-out, export --from-dir reads no cloud, so GKE's HttpLoadBalancing add-on is unknown and the internal Ingress, which AKS's public-only class can't serve, is left out, and the fixture's classes have no claims of a known size, so AKS's Premium SSD, written without zones, asks storage-floor
		{"GKE for AKS", filepath.Join(roundtrip, "gke.yaml"), platform.AKS, []string{"--unmatched", "leave-out"}, translate.Options{Unmatched: translate.LeaveOut}},
		{"the small shop on AWS for GKE", filepath.Join(corpusSets, "shop-aws-small", "manifests.yaml"), platform.GKE, []string{"--unmatched", "keep-source"}, translate.Options{Unmatched: translate.KeepSource}},
		{"the small shop on Azure for EKS, target defaults", filepath.Join(corpusSets, "shop-azure-small", "manifests.yaml"), platform.EKS,
			[]string{"--unmatched", "keep-source", "--mode", translate.ModeTargetDefaults}, translate.Options{Unmatched: translate.KeepSource, Mode: translate.ModeTargetDefaults}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := t.TempDir()
			b, err := os.ReadFile(c.manifests) //#nosec G304 -- the test's own fixture
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(in, "manifests.yaml"), string(b))
			// the CLI's way, export then translate
			cli := t.TempDir()
			// invoking runCmd to export the manifests and translate the export, its defined in cmd_test.go
			if _, stderr, err := runCmd(t, "export", "--from-dir", in, "-o", cli); err != nil {
				t.Fatalf("export: %v\n%s", err, stderr)
			}
			cluster := filepath.Join(cli, "clusters", "local")
			// checking if it stopped for the load balancer class, which has no default for EKS, if so auto-mode is chosen, translate runs again, and FromSnapshot gets the same choices
			// invoking answerLoadBalancerClass, its defined in roundtrip_cli_test.go
			if out, stderr, err := runCmd(t, append([]string{"translate", cluster, "--to", string(c.to)}, c.flags...)...); err != nil {
				if !answerLoadBalancerClass(t, cluster) {
					t.Fatalf("translate: %v\n%s%s", err, out, stderr)
				}
				if out, stderr, err := runCmd(t, append([]string{"translate", cluster, "--to", string(c.to)}, c.flags...)...); err != nil {
					t.Fatalf("translate, with the load balancer class chosen: %v\n%s%s", err, out, stderr)
				}
				// invoking translate.ReadDecisions for the choices the CLI ran with, its defined in pkg/translate/write.go
				if c.opts.Earlier, err = translate.ReadDecisions(translationOf(t, cluster)); err != nil {
					t.Fatal(err)
				}
			}
			// the platform's way, from the snapshot the export took
			pbs, err := filepath.Glob(filepath.Join(cli, snapshotsDir, "*.pb"))
			if err != nil || len(pbs) != 1 {
				t.Fatalf("snapshots %v, %v: want the export's one", pbs, err)
			}
			raw, err := os.ReadFile(pbs[0])
			if err != nil {
				t.Fatal(err)
			}
			snap, err := snapshot.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			// the emitter with export's default flags, --external-secrets auto and --secret-store-kind ClusterSecretStore
			es, err := kustomize.DefaultExternalSecrets("auto")
			if err != nil {
				t.Fatal(err)
			}
			es.StoreKind = "ClusterSecretStore"
			if c.opts.Mode == "" {
				c.opts.Mode = translate.ModeMatch
			}
			plat := t.TempDir()
			// invoking translate.FromSnapshot and translate.WriteExport, theyre defined in pkg/translate/export.go
			r, ex, err := translate.FromSnapshot(snap, plat, c.to, kustomize.Emitter{ExternalSecrets: es}, c.opts)
			if err != nil {
				t.Fatal(err)
			}
			if und := r.Undecided(); len(und) > 0 {
				t.Fatalf("%d decisions open", len(und))
			}
			if err := translate.WriteExport(r, ex, version.Version); err != nil {
				t.Fatal(err)
			}
			// comparing the translation directories, every file in either
			want, got := treeFiles(t, filepath.Join(cluster, "translations")), treeFiles(t, filepath.Join(ex.Root, "translations"))
			if len(want) == 0 {
				t.Fatal("the CLI wrote no translation")
			}
			for p, w := range want {
				g, ok := got[p]
				switch {
				case !ok:
					t.Errorf("FromSnapshot wrote no %s", p)
				case !bytes.Equal(g, w):
					t.Errorf("%s differs:\n--- translate\n%s\n--- FromSnapshot\n%s", p, w, g)
				}
			}
			for p := range got {
				if _, ok := want[p]; !ok {
					t.Errorf("FromSnapshot wrote %s, the CLI didnt", p)
				}
			}
		})
	}
}

// translatedAt is the stamp's line saying when it was written, to the second
var translatedAt = regexp.MustCompile(`(?m)^translatedAt: .*$`)

// treeFiles takes a directory, with the stamp's translatedAt blanked, gives back each file under it by its slash path relative to it, with its contents
func treeFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p) //#nosec G304,G122 -- the test's own output
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		// checking if its the stamp, if so its translatedAt line is blanked, the two runs can straddle a second, every other byte is compared
		if d.Name() == translate.StampFile {
			b = translatedAt.ReplaceAll(b, []byte("translatedAt:"))
		}
		out[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
