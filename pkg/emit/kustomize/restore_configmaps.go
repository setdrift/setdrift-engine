// writes RESTORE.md's warning for a kube-system ConfigMap with the name of one a platform keeps, like EKS standard's or AKS's coredns
// applying it there replaces the platform's own, which can break cluster DNS, so the warning names the file to take out first

package kustomize

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// ownConfigMaps writes a warning in the apply step for each written kube-system ConfigMap a platform keeps one of
// the source's own platform isnt named when the ConfigMap is its own, like EKS's coredns, the new cluster's is the same feature there
func (d *restoreData) ownConfigMaps(p *playbook) {
	// invoking capability.Load for the ConfigMaps each platform keeps, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		return
	}
	for _, w := range d.written {
		r := w.resource
		if w.referenceOnly || r.GetApiVersion() != "v1" || r.GetKind() != "ConfigMap" || r.GetNamespace() != "kube-system" {
			continue
		}
		var meta struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		}
		_ = json.Unmarshal([]byte(r.GetManifestJson()), &meta)
		var on, then []string
		// invoking ConfigMapOwners for the platforms that keep one of its name, its defined in pkg/capability/clouds.go
		for _, o := range m.ConfigMapOwners(r.GetName()) {
			// checking if its the source platform's own, if so that platform isnt named
			if o.Platform.Distribution == d.cls.Distribution && o.ConfigMap.Marks(meta.Metadata.Labels) {
				continue
			}
			on = append(on, fmt.Sprintf("%s (%s)", o.Owner(), o.ConfigMap.What))
			then = append(then, fmt.Sprintf("On %s, %s.", o.Owner(), o.ConfigMap.Then))
		}
		if len(on) == 0 {
			continue
		}
		bucket := path.Dir(path.Dir(w.path))
		p.printf("**ConfigMap kube-system/%s has the name of a ConfigMap the platform keeps** on %s.\n"+
			"Applying it there replaces the platform's, which can break cluster DNS. On those clusters,\n"+
			"take `%s` out of `%s/kustomization.yaml` before applying. %s\n\n",
			r.GetName(), lowerList(on), strings.TrimPrefix(w.path, bucket+"/"), bucket, strings.Join(then, " "))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
