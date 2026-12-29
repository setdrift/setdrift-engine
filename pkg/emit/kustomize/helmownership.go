// puts Helm's ownership label and annotations back on the objects of a Helm release as they are written, installed by hand or by Flux, so Helm can adopt them
// the work is in pkg/emit/exportset, which the agent's change check shares, so the manifest it hashes is the one written here

package kustomize

import (
	"setdrift.io/setdrift-engine/pkg/emit/exportset"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the label and annotations `helm install` and `helm upgrade` check before they take over an object that exists already
const (
	helmManagedBy        = exportset.HelmManagedBy
	helmReleaseName      = exportset.HelmReleaseName
	helmReleaseNamespace = exportset.HelmReleaseNamespace
)

// fluxHelmName is the label helm-controller puts on what a HelmRelease installs, the classifier keeps it as evidence
const fluxHelmName = exportset.FluxHelmName

// helmOwnership takes r and gives back its json manifest as the export writes it, invoking exportset.Manifest, its defined in pkg/emit/exportset/exportset.go
func helmOwnership(r *snapshotv1alpha1.Resource, fluxReleases map[string]string) ([]byte, error) {
	return exportset.Manifest(r, fluxReleases)
}

// fluxReleases maps each Flux HelmRelease in resources to the Helm release it installs, invoking exportset.FluxReleases, its defined in pkg/emit/exportset/exportset.go
func fluxReleases(resources []*snapshotv1alpha1.Resource) map[string]string {
	return exportset.FluxReleases(resources)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
