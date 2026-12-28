// tests that a Kustomization field spelled in any case, and a !!binary string, are checked as kustomize decodes them

package kbuild

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// patchTransformer starts a PatchTransformer config aimed at the shop's Deployment
const patchTransformer = "apiVersion: builtin\nkind: PatchTransformer\nmetadata:\n  name: shop\ntarget:\n  kind: Deployment\n"

// indented gives back s with every line indented by indent
func indented(s, indent string) string {
	return indent + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+indent) + "\n"
}

// buildErr builds the Kustomization in files, with the shop's Deployment, and gives back the directory and the error
func buildErr(t *testing.T, files map[string]string) (string, error) {
	t.Helper()
	files["d.yaml"] = shopDeployment
	dir := writeTree(t, files)
	_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
	return dir, err
}

// check that a plugin field kustomize decodes whatever its case is checked like the lowercase one, the file it names, an inline patch in it, and a generator's data it loads
func TestBuildPluginFieldAnyCase(t *testing.T) {
	for _, field := range []string{"transformers", "Transformers", "TRANSFORMERS", "tranſformers", "Generators", "Validators"} {
		t.Run(field, func(t *testing.T) {
			t.Run("inline patch", func(t *testing.T) {
				_, err := buildErr(t, map[string]string{
					"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\n" + field + ":\n- t.yaml\n",
					"t.yaml":             patchTransformer + "patch: |\n" + indented(deploymentBomb(30), "  "),
				})
				if err == nil || !strings.Contains(err.Error(), "name t.yaml, a plugin config whose yaml aliases expand past") {
					t.Errorf("got %v, want an alias refusal naming t.yaml", err)
				}
			})
			t.Run("generator data", func(t *testing.T) {
				dir, err := buildErr(t, map[string]string{
					"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\nconfigMapGenerator:\n- name: shop\n  files:\n  - bomb.yaml\n" + field + ":\n- t.yaml\n",
					"t.yaml":             patchTransformer + "path: bomb.yaml\n",
					"bomb.yaml":          deploymentBomb(30),
				})
				var kerr *collect.KustomizeError
				if !errors.As(err, &kerr) || kerr.Reason != collect.AliasFileReason(filepath.Join(dir, "bomb.yaml")) {
					t.Errorf("got %v, want a refusal naming bomb.yaml", err)
				}
			})
		})
	}
}

// check that an inline plugin config under a field in any case is checked for anything remote, as kustomize configures it
func TestBuildInlinePluginAnyCaseRemote(t *testing.T) {
	_, err := buildErr(t, map[string]string{
		"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\nTransformers:\n- |\n" + indented(patchTransformer+"path: https://example.com/acme/shop/patch.yaml", "  "),
	})
	if err == nil || !strings.Contains(err.Error(), "its transformers hold a plugin config that pulls in https://example.com") {
		t.Errorf("got %v, want a remote refusal", err)
	}
}

// check that a !!binary string, which yaml decodes from base64, is checked as decoded, however its tag is written, in a plugin config file and inline
func TestBuildBinaryPatch(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte(deploymentBomb(30)))
	// wrapped is the base64 in lines of 76, as a block scalar holds it
	var wrapped strings.Builder
	for i := 0; i < len(b64); i += 76 {
		wrapped.WriteString("  " + b64[i:min(i+76, len(b64))] + "\n")
	}
	for _, tc := range []struct {
		name, cfg string
	}{
		{"short tag", patchTransformer + "patch: !!binary " + b64 + "\n"},
		{"verbatim tag", patchTransformer + "patch: !<tag:yaml.org,2002:binary> " + b64 + "\n"},
		{"tag handle", "%TAG !e! tag:yaml.org,2002:\n---\n" + patchTransformer + "patch: !e!binary " + b64 + "\n"},
		{"uri-escaped tag", patchTransformer + "patch: !!bin%61ry " + b64 + "\n"},
		{"block scalar", patchTransformer + "patch: !!binary |\n" + wrapped.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("file", func(t *testing.T) {
				_, err := buildErr(t, map[string]string{"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\ntransformers:\n- t.yaml\n", "t.yaml": tc.cfg})
				if err == nil || !strings.Contains(err.Error(), "its transformers name t.yaml, a plugin config whose yaml aliases expand past") {
					t.Errorf("got %v, want an alias refusal naming t.yaml", err)
				}
			})
			t.Run("inline", func(t *testing.T) {
				_, err := buildErr(t, map[string]string{"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\ntransformers:\n- |\n" + indented(tc.cfg, "  ")})
				if err == nil || !strings.Contains(err.Error(), "its transformers field holds a string whose yaml aliases expand past") {
					t.Errorf("got %v, want an alias refusal naming the transformers field", err)
				}
			})
		})
	}
	t.Run("kustomization patch", func(t *testing.T) {
		_, err := buildErr(t, map[string]string{"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\npatches:\n- patch: !!binary " + b64 + "\n"})
		if err == nil || !strings.Contains(err.Error(), "its patches field holds a string whose yaml aliases expand past") {
			t.Errorf("got %v, want an alias refusal naming the patches field", err)
		}
	})
}

// check that a small !!binary patch builds, decoded as kustomize decodes it
func TestBuildBinaryPatchUnderBudget(t *testing.T) {
	patch := base64.StdEncoding.EncodeToString([]byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: shop\nspec:\n  replicas: &r 3\n  minReadySeconds: *r\n"))
	dir := writeTree(t, map[string]string{
		"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\ntransformers:\n- t.yaml\n",
		"t.yaml":             patchTransformer + "patch: !!binary " + patch + "\n",
		"d.yaml":             shopDeployment,
	})
	out, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
	if err != nil || len(out) != 1 || !strings.Contains(string(out[0].Output), "replicas: 3") {
		t.Errorf("got %v, want the patched Deployment", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
