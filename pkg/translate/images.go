// the image copy plan: images in a cloud's private registry that the target cluster can't pull from, with the commands that copy them to the target cloud's registry
// SetDrift writes the commands, the user runs them with their own credentials, nothing is copied by SetDrift

package translate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// Image is an image the workloads use from a cloud's private registry, which the target cloud can't pull from as is
type Image struct {
	// Ref is the image as the manifests name it, like 111122223333.dkr.ecr.us-east-2.amazonaws.com/acme/shop:1.4
	Ref string
	// Host is its registry, Repo its repository path, and Tag its tag or digest with the : or @ in front
	Host, Repo, Tag string
	// Cloud is the registry's cloud, aws, azure or gcp
	Cloud string
	// Region is the registry's region where the host names one, ECR's
	Region string
	// To is the registry the target profile's map copies it to, empty for the profile's own registry or, without one, the user's
	To string
	// ToRepo is the repository it's copied to, when the map's key names a path in the registry, which the copy drops, empty for its own Repo
	ToRepo string
}

// destRepo gives back the repository an image is copied to, its own unless the map's key took a path off it
func (img Image) destRepo() string {
	if img.ToRepo != "" {
		return img.ToRepo
	}
	return img.Repo
}

// registryFor takes the target profile's map of registries and an image's host and repository, and gives back the longest key naming its registry,
// the host alone or the host with a path its repository starts with, and the repository under that key
func registryFor(mapped map[string]string, host, repo string) (key, under string, ok bool) {
	full := host + "/" + repo
	for k := range mapped {
		// checking if the key is the host, or the host with a path the image is under, the longest wins
		if (k == host || strings.HasPrefix(full, k+"/")) && len(k) > len(key) {
			key, ok = k, true
		}
	}
	// checking if no key names it, or the key is the host alone, if so the repository stays whole
	if !ok || key == host {
		return key, repo, ok
	}
	return key, strings.TrimPrefix(full, key+"/"), true
}

// dest gives back the registry an image is copied to, its own from the profile's map, else the profile's registry, empty when neither names one
func (img Image) dest(registry string) string {
	if img.To != "" {
		return img.To
	}
	return registry
}

// jsonString gives back s as a JSON string, with <, > and & as they are, so a value from the cluster stays one string and placeholders read as written
func jsonString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	// the error is dropped: encoding a string can't fail
	_ = enc.Encode(s)
	var out strings.Builder
	// going through the string, writing each rune past ASCII as a \u escape, two for one past U+FFFF, so no hidden character reaches the file as it is
	for _, r := range strings.TrimSuffix(b.String(), "\n") {
		switch {
		case r < utf8.RuneSelf:
			out.WriteRune(r)
		case r > 0xFFFF:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&out, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.String()
}

// cloudOf takes an image's registry host and gives back its cloud's id and region, empty for a public or other registry
func cloudOf(m *capability.Map, host string) (cloud, region string) {
	if c, r := m.RegistryCloud(host); c != nil {
		return c.ID, r
	}
	return "", ""
}

// public tells if an image is in a well-known public repository on a cloud's registry host, pulled from anywhere without credentials
func public(m *capability.Map, ref string) bool {
	for _, c := range m.Clouds {
		if slices.ContainsFunc(c.Registry.PublicRepositories, func(p string) bool { return strings.HasPrefix(ref, p) }) {
			return true
		}
	}
	return false
}

// parseImage splits an image reference into its registry host, repository path and tag or digest
func parseImage(ref string) (host, repo, tag string) {
	i := strings.Index(ref, "/")
	// checking if theres no host part, like nginx:1.27, if so its Docker Hub's and not a cloud's
	if i < 0 || !strings.ContainsAny(ref[:i], ".:") {
		return "", ref, ""
	}
	host, rest := ref[:i], ref[i+1:]
	// checking for a digest first, then a tag after the last slash
	if at := strings.Index(rest, "@"); at >= 0 {
		return host, rest[:at], rest[at:]
	}
	if c := strings.LastIndex(rest, ":"); c > strings.LastIndex(rest, "/") {
		return host, rest[:c], rest[c:]
	}
	return host, rest, ""
}

// imagesToCopy takes the export's objects, the target, the target profile's registry and its map of source registries, and gives back the images in another cloud's private registry than the target's, once each, sorted
// with a registry, an image in another registry of the target's own cloud is copied too, like another region's or account's
// the map keeps a source registry's images where they are, or names the registry they're copied to
func imagesToCopy(m *capability.Map, objs []*unstructured.Unstructured, to platform.Distribution, registry string, mapped map[string]string) []Image {
	regHost, _, _ := strings.Cut(registry, "/")
	target := m.For(to).Cloud
	seen := map[string]bool{}
	var out []Image
	// going through each object that has a pod template, or is a Pod
	for _, o := range objs {
		base, ok := podSpecPath(o.GetKind())
		// checking if it runs containers, if not theres no image
		if !ok {
			continue
		}
		// going through its init containers and containers
		for _, field := range []string{"initContainers", "containers"} {
			cs, _, _ := unstructured.NestedSlice(o.Object, append(append([]string{}, base...), field)...)
			for _, c := range cs {
				// a null container is skipped, reading a nil map gives no image
				ctr, _ := c.(map[string]any)
				ref, _ := ctr["image"].(string)
				host, repo, tag := parseImage(ref)
				cloud, region := cloudOf(m, host)
				// invoking registryFor for the map's key naming the image's registry, its defined above
				key, under, inMap := registryFor(mapped, host, repo)
				dest := mapped[key]
				// checking if the profile's map keeps the registry, or copies it to itself, if so the image stays where it is
				if inMap && (dest == targetprofile.Keep || dest == key) {
					continue
				}
				// checking if its in a cloud's private registry other than the target's, not a well-known public one, and not listed yet
				// a registry the map names is copied even on the target's own cloud
				if cloud == "" || (cloud == target && !inMap && (registry == "" || host == regHost)) || seen[ref] || public(m, ref) {
					continue
				}
				seen[ref] = true
				img := Image{Ref: ref, Host: host, Repo: repo, Tag: tag, Cloud: cloud, Region: region}
				if inMap && dest != targetprofile.TargetValue {
					img.To = dest
				}
				// checking if the map's key took a path off the repository, if so the copy goes under what's left
				if inMap && under != repo {
					img.ToRepo = under
				}
				out = append(out, img)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// sourceLogin gives back the user name and the command that prints a password for pulling from an image's registry, as its cloud's YAML says
func sourceLogin(m *capability.Map, img Image) (user, password string) {
	c := m.Cloud(img.Cloud)
	if c == nil {
		return "", ""
	}
	name, _, _ := strings.Cut(img.Host, ".")
	// the region and name come from the image, so each is checked as a word of the command, shellmd is defined in internal/shellmd
	return c.Registry.Login.User, strings.NewReplacer("{region}", shellmd.ArgWord(img.Region), "{name}", shellmd.ArgWord(name)).Replace(c.Registry.Login.Password)
}

// imagesStep writes RESTORE.md's step that copies the images to the target's registry, then points the translation at the copies
// registry is the target profile's, empty without one, with it the commands name it and the overlay already points at the copies
// region is the target profile's region as profileRegion gives it, empty without one, with it the setup commands name it in place of the placeholder
func imagesStep(m *capability.Map, b *strings.Builder, imgs []Image, to platform.Distribution, dir, registry, region string) {
	fmt.Fprintf(b, "The workloads use %s from another cloud's registry, which the new cluster can't pull from without that cloud's credentials. Copy each to %s's registry, then point the translation at the copies. An image you know is public pulls as it is, skip it. Copy by tag as shown, or pin a digest (`crane digest '<image>'`). `crane copy` copies every platform of a multi-platform image.\n\n",
		text.Plural(len(imgs), "image", "images"), to.Name())
	ic := m.For(to).Translate.Images
	// invoking setupLines for the target's setup, with the profile's registry and region in place of their placeholders, its defined below
	cmds := setupLines(ic.Setup, registry, region)
	// checking if the profile names the region, if so the command creating each repository names it too
	if region != "" {
		ic.CreateRepository = strings.ReplaceAll(ic.CreateRepository, regionPlaceholder, region)
	}
	// invoking the target's copy strategy for the commands after its setup, theyre in strategies.go
	if copyImages := imageCopies[ic.Strategy]; copyImages != nil {
		cmds = append(cmds, copyImages(m, imgs, ic)...)
	}
	// invoking shellmd.Block for the commands, a command with a value from the cluster a CLI could read as something else is listed to run by hand, its defined in internal/shellmd
	b.WriteString(shellmd.Block("sh", cmds))
	// the images the target profile names a registry for, the overlay already points the Pods at their copies
	var open []Image
	for _, img := range imgs {
		if img.dest(registry) == "" {
			open = append(open, img)
		}
	}
	if len(open) < len(imgs) {
		fmt.Fprintf(b, "The translation already points the Pods at the copies in the target profile's registries, in %s/kustomization.yaml's images.\n\n", shellmd.TextCell(dir))
	}
	if len(open) == 0 {
		return
	}
	fmt.Fprintf(b, "Then add these to %s/kustomization.yaml, with your registry in place of `<registry>`, so the Pods pull the copies:\n\n```yaml\nimages:\n", shellmd.TextCell(dir))
	names := []string{}
	for _, img := range open {
		name := img.Host + "/" + img.Repo
		if !slices.Contains(names, name) {
			names = append(names, name)
			// quoted with every rune past ASCII escaped, so a value from the cluster stays one YAML string and no hidden character reaches the file as it is
			fmt.Fprintf(b, "- name: %s\n  newName: %s\n", strconv.QuoteToASCII(name), strconv.QuoteToASCII("<registry>/"+img.destRepo()))
		}
	}
	b.WriteString("```\n\n")
}

// regionPlaceholder is the quoted region a setup line or a repository's create command names until the profile names one
const regionPlaceholder = "'<region>'"

// setupLines takes the target's setup lines, the profile's registry and region, and gives back the lines with the registry in place of the placeholder that names it, unchanged without one
// the placeholder is the line that sets REGISTRY, or ACR for Azure's import, which takes the registry's name
// region is the profile's region, a word profileRegion checked, put in place of the quoted region placeholder, empty to keep it
func setupLines(setup []string, registry, region string) []string {
	out := append([]string{}, setup...)
	// checking if the profile names the region, if so it takes the quoted placeholder's place, the one inside REGISTRY's placeholder stays with it
	if region != "" {
		for i, l := range out {
			out[i] = strings.ReplaceAll(l, regionPlaceholder, region)
		}
	}
	// checking if theres a registry to put in, one a CLI could read as something else keeps the placeholder, so no command that reads the variable is left in the block without its setting
	if registry == "" || shellmd.ArgRefused(registry, false) {
		return out
	}
	for i, l := range out {
		switch {
		case strings.HasPrefix(l, "REGISTRY="):
			out[i] = "REGISTRY=" + shellmd.ArgWord(registry) + "   # the target profile's registry"
		case strings.HasPrefix(l, "ACR="):
			name, _, _ := strings.Cut(registry, ".")
			out[i] = "ACR=" + shellmd.ArgWord(name) + "   # the target profile's registry"
		}
	}
	return out
}

// loginLines gives back the crane sign-in to each source registry
func loginLines(m *capability.Map, imgs []Image) []string {
	// collecting each source registry once, for its sign-in line
	var hosts, out []string
	for _, img := range imgs {
		if !slices.Contains(hosts, img.Host) {
			hosts = append(hosts, img.Host)
		}
	}
	for _, h := range hosts {
		i := slices.IndexFunc(imgs, func(img Image) bool { return img.Host == h })
		user, pw := sourceLogin(m, imgs[i])
		out = append(out, fmt.Sprintf("%s | crane auth login %s -u %s --password-stdin", pw, shellmd.ArgWord(h), user))
	}
	return out
}

// tagOrLatest gives back the tag or digest, or :latest when the image names none, which is what a pull takes
func tagOrLatest(tag string) string {
	if tag == "" {
		return ":latest"
	}
	// a digest copies to a tag named after it, since az acr import and a new repository need a tag
	if strings.HasPrefix(tag, "@") {
		return ":" + strings.TrimPrefix(strings.ReplaceAll(tag, ":", "-"), "@")
	}
	return tag
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
