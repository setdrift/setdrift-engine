// tests that a generator's data file is still checked when a plugin config can load it as a patch, and that a Kustomization named as data still counts

package kbuild

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// kustomizationHead starts every Kustomization here
const kustomizationHead = "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n"

// shopDeployment is the shop's one resource
const shopDeployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: shop\nspec:\n  replicas: 1\n"

// deploymentBomb gives back a Deployment patch whose aliases add about top*100,000 nodes once expanded
func deploymentBomb(top int) string {
	var b strings.Builder
	b.WriteString("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: shop\nspec:\n  template:\n    metadata:\n      annotations:\n        tier: web\n  l0: &l0 [a,a,a,a,a,a,a,a,a,a]\n")
	for i := 1; i <= 4; i++ {
		p := fmt.Sprintf("*l%d", i-1)
		fmt.Fprintf(&b, "  l%d: &l%d [%s]\n", i, i, strings.Repeat(p+",", 9)+p)
	}
	b.WriteString("  l5: [" + strings.TrimSuffix(strings.Repeat("*l4,", top), ",") + "]\n")
	return b.String()
}

// check that a file named as configMapGenerator data is refused once a plugin config can load it as a patch, and that the same patch with no generator is refused too
func TestBuildGeneratorDataLoadedByPlugin(t *testing.T) {
	gen := "configMapGenerator:\n- name: shop\n  files:\n  - bomb.yaml\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"PatchTransformer path", map[string]string{
			"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\n" + gen + "transformers:\n- pt.yaml\n",
			"pt.yaml":            "apiVersion: builtin\nkind: PatchTransformer\nmetadata:\n  name: shop\npath: bomb.yaml\n"}},
		{"PatchStrategicMergeTransformer paths", map[string]string{
			"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\n" + strings.Replace(gen, "- bomb.yaml", "- data=bomb.yaml", 1) + "transformers:\n- pt.yaml\n",
			"pt.yaml":            "apiVersion: builtin\nkind: PatchStrategicMergeTransformer\nmetadata:\n  name: shop\npaths:\n- bomb.yaml\n"}},
		{"inline PatchTransformer", map[string]string{
			"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\n" + gen + "transformers:\n- |\n  apiVersion: builtin\n  kind: PatchTransformer\n  metadata:\n    name: shop\n  path: bomb.yaml\n"}},
		{"no generator", map[string]string{
			"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\ntransformers:\n- pt.yaml\n",
			"pt.yaml":            "apiVersion: builtin\nkind: PatchTransformer\nmetadata:\n  name: shop\npath: bomb.yaml\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.files["d.yaml"] = shopDeployment
			tc.files["bomb.yaml"] = deploymentBomb(30)
			dir := writeTree(t, tc.files)
			_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
			var kerr *collect.KustomizeError
			if !errors.As(err, &kerr) || kerr.Dir != dir || kerr.Reason != collect.AliasFileReason(filepath.Join(dir, "bomb.yaml")) {
				t.Errorf("got %v, want a refusal naming bomb.yaml", err)
			}
		})
	}
}

// check that a generator's data file under the budget builds while a plugin config loads it as a patch
func TestBuildGeneratorDataPatchUnderBudget(t *testing.T) {
	patch := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: shop\nspec:\n  replicas: &r 2\n  minReadySeconds: *r\n"
	dir := writeTree(t, map[string]string{
		"kustomization.yaml": kustomizationHead + "resources:\n- d.yaml\nconfigMapGenerator:\n- name: shop\n  files:\n  - patch.yaml\ntransformers:\n- pt.yaml\n",
		"pt.yaml":            "apiVersion: builtin\nkind: PatchTransformer\nmetadata:\n  name: shop\npath: patch.yaml\n",
		"patch.yaml":         patch,
		"d.yaml":             shopDeployment,
	})
	out, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
	if err != nil || len(out) != 1 || !strings.Contains(string(out[0].Output), "replicas: 2") {
		t.Errorf("got %v, want the patched Deployment", err)
	}
}

// selfData gives back a Kustomization with n inline patches, each adding about 500,000 nodes, that names itself as configMapGenerator data when self is set
func selfData(n int, self bool) string {
	var b strings.Builder
	b.WriteString(kustomizationHead + "resources:\n- d.yaml\npatches:\n")
	for i := range n {
		p := strings.Replace(deploymentBomb(5), "tier: web", "tier: web"+strconv.Itoa(i), 1)
		b.WriteString("- patch: |\n    " + strings.ReplaceAll(strings.TrimSuffix(p, "\n"), "\n", "\n    ") + "\n")
	}
	if self {
		b.WriteString("configMapGenerator:\n- name: shop\n  files:\n  - kustomization.yaml\n")
	}
	return b.String()
}

// check that a Kustomization naming itself as a generator's data still counts what its inline patches add, each time kustomize reads it, so one builds alone and is refused once its also read as data, and three are refused either way
func TestBuildKustomizationAsGeneratorData(t *testing.T) {
	for _, tc := range []struct {
		n       int
		self    bool
		refused bool
	}{
		{1, false, false},
		{1, true, true},
		{3, false, true},
		{3, true, true},
	} {
		t.Run(fmt.Sprintf("%d patches, self %v", tc.n, tc.self), func(t *testing.T) {
			dir := writeTree(t, map[string]string{"kustomization.yaml": selfData(tc.n, tc.self), "d.yaml": shopDeployment})
			_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
			if !tc.refused {
				if err != nil {
					t.Errorf("got %v, want the build to pass", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), collect.BuildAliasReason+", once it reads "+filepath.Join(dir, "kustomization.yaml")) {
				t.Errorf("got %v, want a build alias refusal naming kustomization.yaml", err)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
