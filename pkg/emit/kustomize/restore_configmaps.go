// writes RESTORE.md's warning for a kube-system ConfigMap with the name of one a platform keeps, like EKS standard's or AKS's coredns
// applying it there replaces the platform's own, which can break cluster DNS, so the warning names the file to take out first

package kustomize

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
)

// ownConfigMaps writes a warning in the apply step for each written kube-system ConfigMap a platform keeps one of, and a note for one a platform reads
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
			Data map[string]string `json:"data"`
		}
		_ = json.Unmarshal([]byte(r.GetManifestJson()), &meta)
		var owners, why, then []string
		// invoking ConfigMapOwners for the platforms that keep one of its name, its defined in pkg/capability/clouds.go
		for _, o := range m.ConfigMapOwners(r.GetName()) {
			// checking if its the source platform's own, if so that platform isnt named
			if o.Platform.Distribution == d.cls.Distribution && o.ConfigMap.Marks(meta.Metadata.Labels) {
				continue
			}
			owners = append(owners, o.Owner())
			// a why that names the platform first reads on its own, like AKS puts its own back
			if strings.HasPrefix(o.ConfigMap.Why, o.Platform.Name+" ") {
				why = append(why, sentence(o.ConfigMap.Why)+".")
			} else {
				why = append(why, fmt.Sprintf("On %s, %s.", o.Owner(), o.ConfigMap.Why))
			}
			then = append(then, fmt.Sprintf("On %s, %s.", o.Owner(), o.ConfigMap.Then))
		}
		if len(owners) > 0 {
			bucket := path.Dir(path.Dir(w.path))
			// the name comes from the snapshot, so its a code span, inlineCode is defined in restore_controllers.go
			p.printf("**%s %s a ConfigMap of this name, %s.** %s\n"+
				"%s, take `%s` out of `%s/kustomization.yaml` before applying. %s\n\n",
				lowerList(owners), text.Choose(len(owners) == 1, "keeps", "keep"), inlineCode("kube-system/"+r.GetName()), strings.Join(why, " "),
				text.Choose(len(owners) == 1, "On that cluster", "On those clusters"), strings.TrimPrefix(w.path, bucket+"/"), bucket, strings.Join(then, " "))
		}
		// going through the platforms that read one of yours of its name, like AKS's coredns-custom, or a variant ignores, like GKE Autopilot's kube-dns
		// the source's own platform isnt named unless the variant ignores it, the export doesnt say which variant the new cluster is
		for i := range m.Platforms {
			pl := &m.Platforms[i]
			for j := range pl.ReadConfigMaps {
				rc := &pl.ReadConfigMaps[j]
				if rc.Name != r.GetName() || (pl.Distribution == d.cls.Distribution && !rc.Ignored) || !rc.Applies(meta.Data) {
					continue
				}
				p.printf("**On %s, ConfigMap %s %s.** %s. %s.\n\n", rc.Owner(pl), inlineCode("kube-system/"+r.GetName()), rc.EffectOr(), sentence(rc.Why), rc.Then)
			}
		}
	}
}

// sentence gives back s with its first letter capitalized
func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
