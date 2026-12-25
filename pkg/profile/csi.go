// lists the CSI drivers the feature table has rows for only when the export uses them, since the clouds turn some on in every cluster
// AKS runs Azure Disks and Files, and GKE persistent disk and often Filestore, whether or not anything stores a byte on them

package profile

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// addonModeLabel is the label the add-on manager puts on the objects it makes, on GKE and AKS it makes the cloud's own StorageClasses
// https://github.com/kubernetes/kubernetes/tree/master/cluster/addons/addon-manager
const addonModeLabel = "addonmanager.kubernetes.io/mode"

// csiDriverOf is the driver each of csiDriverComponents' components runs, by the component's name
var csiDriverOf = func() map[string]string {
	out := map[string]string{}
	for driver, k := range csiDriverComponents {
		out[k.name] = driver
	}
	return out
}()

// heldComponent is a driver's component found before the export is all read, listed once its known the driver is used
type heldComponent struct {
	k            known
	version, src string
}

// volumePaths are where a Pod, a workload's template and a CronJob's job template keep their volumes
var volumePaths = [][]string{
	{"spec", "volumes"},
	{"spec", "template", "spec", "volumes"},
	{"spec", "jobTemplate", "spec", "template", "spec", "volumes"},
}

// useDriver takes a CSI driver and the object that uses it and notes the use, the first object read is the one kept
func (b *builder) useDriver(driver, src string) {
	// checking if its a driver the table has a row for and its use isnt noted yet
	if _, ok := csiDriverComponents[driver]; !ok || b.csiUsed[driver] != "" {
		return
	}
	b.csiUsed[driver] = src
}

// classDriver takes a StorageClass and notes its provisioner as used, unless the add-on manager made the class, those the cloud makes in every cluster count only once a claim names them
func (b *builder) classDriver(o *resource.Object, provisioner string) {
	// checking if the add-on manager made it, if so finish decides by its claims
	if o.GetLabels()[addonModeLabel] != "" {
		b.addonClasses[o.GetName()] = o.Ref()
		return
	}
	b.useDriver(provisioner, o.Ref())
}

// volumeDriver takes a PersistentVolume and notes the CSI driver it was made by
func (b *builder) volumeDriver(o *resource.Object, src string) {
	driver, _, _ := unstructured.NestedString(o.Object, "spec", "csi", "driver")
	b.useDriver(driver, src)
}

// inlineDrivers takes any object and notes the CSI drivers its pods mount inline, like Cloud Storage FUSE's ephemeral volumes
func (b *builder) inlineDrivers(o *resource.Object, src string) {
	// going through the places a pod's volumes are kept
	for _, path := range volumePaths {
		// going through the volumes there
		for _, v := range maps(o.Object, path...) {
			driver, _, _ := unstructured.NestedString(v, "csi", "driver")
			b.useDriver(driver, src)
		}
	}
}

// settleDrivers lists the drivers the export uses, from the workloads found running them, else from the first object using them
// it runs in finish, after the claims are given to the classes
func (b *builder) settleDrivers() {
	// going through the classes the add-on manager made, a claim naming one uses its provisioner
	for _, sc := range b.p.StorageClasses {
		// checking if the add-on manager made it and a claim names it
		if src, ok := b.addonClasses[sc.Name]; ok && sc.Claims > 0 {
			b.useDriver(sc.Provisioner, src)
		}
	}
	b.csiSettled = true
	// going through the components held back, listing the ones whose driver is used
	for _, h := range b.csiHeld {
		if b.csiUsed[csiDriverOf[h.k.name]] != "" {
			b.addComponent(h.k, h.version, h.src)
		}
	}
	drivers := make([]string, 0, len(b.csiUsed))
	for d := range b.csiUsed {
		drivers = append(drivers, d)
	}
	slices.Sort(drivers)
	// going through the used drivers, those no workload showed are listed from where theyre used
	for _, d := range drivers {
		b.addComponent(csiDriverComponents[d], "", b.csiUsed[d])
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
