// reads the secrets a Secrets Store CSI class mounts as its source provider reads them, and writes them for the target's provider under the same file names
// the app reads the files and the class's secretObjects name them (kubernetes-sigs/secrets-store-csi-driver@v1.6.2 pkg/util/secretutil/secret.go:199-201), so a file name is part of the class's meaning

package translate

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// secretObject is one secret a class mounts
type secretObject struct {
	// Name is the secret's own name, from an ARN or resource name too
	Name string
	// File is the file the source's provider writes the whole secret to, empty when it writes only some of its keys
	File string
	// Keys are the secret's JSON keys written to files of their own
	Keys []secretKey
	// Unsplit are the splits of the secret no provider but the source's makes, like a JMESPath that isn't a top-level key, written as the source has them
	Unsplit []string
	// Said are what the source sets on the secret that doesn't carry, each said in a note, like a pinned version
	Said []string
	// Mode is the whole file's permission bits the source sets, as four octal digits like 0400, empty for the provider's default
	Mode string
}

// secretKey is one top-level JSON key of a secret written to a file of its own, Mode its permission bits as for secretObject
type secretKey struct {
	Key, File, Mode string
}

// octalMode takes a permission the AWS or Azure provider reads, octal digits, and gives it back as four octal digits, ok false when the provider wouldn't read it
// aws/secrets-store-csi-driver-provider-aws@4.0.0 provider/secret_descriptor.go:16, 237, 244-251, Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/provider/types/parameters.go:133-144
func octalMode(v string) (string, bool) {
	n, err := strconv.ParseInt(v, 8, 32)
	if err != nil || n < 0 || n > 0o777 {
		return "", false
	}
	return fmt.Sprintf("%04o", n), true
}

// secretReaders read the secrets of a class's parameters as each cloud's provider reads them, by the cloud's format
var secretReaders = map[string]func(params map[string]string) []secretObject{
	capability.SecretsAWSObjects:   awsSecrets,
	capability.SecretsAzureObjects: azureSecrets,
	capability.SecretsGCPSecrets:   gcpSecrets,
}

// secretParams are the parameters each format reads its secrets from, any other the class sets is the source provider's own and is said when it doesn't carry
var secretParams = map[string][]string{
	capability.SecretsAWSObjects:   {"objects", "pathTranslation"},
	capability.SecretsAzureObjects: {"objects"},
	capability.SecretsGCPSecrets:   {"secrets"},
}

// jmesIdentifier is a JMESPath unquoted identifier, which reads one top-level key, https://jmespath.org/specification.html#identifiers read 2026-12-29
var jmesIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// jmesQuoted is a JMESPath quoted identifier without escapes, which reads one top-level key too
var jmesQuoted = regexp.MustCompile(`^"([^"\\]*)"$`)

// gcpResource is a resource the Google Cloud provider reads, a Secret Manager secret, global or regional, or a Parameter Manager parameter, by project, location, kind, name and version
// GoogleCloudPlatform/secrets-store-csi-driver-provider-gcp@v1.23.0 util/constants.go:18-29
var gcpResource = regexp.MustCompile(`^projects/([^/]+)/(?:locations/([a-z0-9-]+)/)?(secrets|parameters)/([^/]+)/versions/([^/]+)$`)

// arnSuffix is the hyphen and six characters Secrets Manager adds to a secret's name in its ARN, https://docs.aws.amazon.com/secretsmanager/latest/userguide/troubleshoot.html read 2026-12-29
var arnSuffix = regexp.MustCompile(`-[A-Za-z0-9]{6}$`)

// awsSecrets reads the AWS provider's objects, aws/secrets-store-csi-driver-provider-aws@4.0.0 provider/secret_descriptor.go
// the file is objectAlias or else objectName, slashes in it becoming pathTranslation, _ by default, or a leading one cut when it's False (lines 115-129, 393-403)
// each jmesPath entry writes one more file named by its objectAlias (lines 188-200), objectType ssmparameter reads an SSM parameter (lines 104-110)
func awsSecrets(params map[string]string) []secretObject {
	tr := "_"
	if v, ok := params["pathTranslation"]; ok && v != "" {
		tr = v
		if strings.EqualFold(v, "false") {
			tr = ""
		}
	}
	file := func(n string) string {
		if tr != "" {
			return strings.ReplaceAll(n, "/", tr)
		}
		return strings.TrimLeft(n, "/")
	}
	var list []struct {
		ObjectName         string `json:"objectName"`
		ObjectAlias        string `json:"objectAlias"`
		ObjectType         string `json:"objectType"`
		ObjectVersion      string `json:"objectVersion"`
		ObjectVersionLabel string `json:"objectVersionLabel"`
		FilePermission     string `json:"filePermission"`
		JMESPath           []struct {
			Path           string `json:"path"`
			ObjectAlias    string `json:"objectAlias"`
			FilePermission string `json:"filePermission"`
		} `json:"jmesPath"`
		FailoverObject map[string]any `json:"failoverObject"`
	}
	// checking if objects parses, if not theres nothing SetDrift can read and the placeholder stands in
	if yaml.Unmarshal([]byte(params["objects"]), &list) != nil {
		return nil
	}
	var out []secretObject
	for _, it := range list {
		o := secretObject{Name: it.ObjectName, File: file(cmpOrStr(it.ObjectAlias, it.ObjectName))}
		typ := it.ObjectType
		// checking if its named by ARN, if so the name follows its resource type, and an ARN names the type itself
		if strings.HasPrefix(it.ObjectName, "arn:") {
			parts := strings.SplitN(it.ObjectName, ":", 6)
			if len(parts) == 6 {
				typ = cmpOrStr(typ, parts[2])
				switch {
				case strings.HasPrefix(parts[5], "secret:"):
					n := strings.TrimPrefix(parts[5], "secret:")
					o.Name = arnSuffix.ReplaceAllString(n, "")
					// checking if a suffix was cut, if so its said, a partial ARN of a name ending the same way reads alike
					if o.Name != n {
						o.Said = append(o.Said, fmt.Sprintf("its ARN names %s, taken as the secret %s without the %s Secrets Manager adds to every ARN (if the name itself ends that way, change it back)", n, o.Name, strings.TrimPrefix(n, o.Name)))
					}
				case strings.HasPrefix(parts[5], "parameter"):
					o.Name = strings.TrimPrefix(parts[5], "parameter")
				}
			}
		}
		if typ == "ssmparameter" || typ == "ssm" {
			o.Said = append(o.Said, "it's an SSM parameter on AWS, so put its value in a secret")
		}
		if it.ObjectVersion != "" || it.ObjectVersionLabel != "" {
			o.Said = append(o.Said, "it names a version of the secret, "+cmpOrStr(it.ObjectVersion, it.ObjectVersionLabel)+", and the target's secret has its own versions, so the latest is mounted")
		}
		if len(it.FailoverObject) > 0 {
			o.Said = append(o.Said, "its failover secret in another region doesn't carry over")
		}
		// a filePermission the provider takes is carried, a jmesPath entry's own or else the secret's (lines 189-193)
		mode := func(v string) string {
			if v == "" {
				return ""
			}
			m, ok := octalMode(v)
			if !ok {
				o.Said = append(o.Said, "its filePermission "+v+" isn't four octal digits, which the AWS provider refuses, so the target's default is used")
			}
			return m
		}
		o.Mode = mode(it.FilePermission)
		for _, j := range it.JMESPath {
			km := cmpOrStr(mode(j.FilePermission), o.Mode)
			// checking if the path reads one top-level key, if so another provider can split the same key out
			if jmesIdentifier.MatchString(j.Path) {
				o.Keys = append(o.Keys, secretKey{Key: j.Path, File: file(j.ObjectAlias), Mode: km})
			} else if m := jmesQuoted.FindStringSubmatch(j.Path); m != nil {
				o.Keys = append(o.Keys, secretKey{Key: m[1], File: file(j.ObjectAlias), Mode: km})
			} else {
				o.Unsplit = append(o.Unsplit, fmt.Sprintf("%s (jmesPath %s)", file(j.ObjectAlias), j.Path))
			}
		}
		out = append(out, o)
	}
	return out
}

// azureSecrets reads the Azure provider's objects, an array of YAML strings, the file is objectAlias or else objectName
// Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/provider/types/parameters.go:123-131, objectType key or cert reads a Key Vault key or certificate (types.go:6-11)
func azureSecrets(params map[string]string) []secretObject {
	var az struct {
		Array []string `json:"array"`
	}
	if yaml.Unmarshal([]byte(params["objects"]), &az) != nil {
		return nil
	}
	var out []secretObject
	for _, s := range az.Array {
		var it struct {
			ObjectName           string `json:"objectName"`
			ObjectAlias          string `json:"objectAlias"`
			ObjectType           string `json:"objectType"`
			ObjectVersion        string `json:"objectVersion"`
			ObjectVersionHistory int    `json:"objectVersionHistory"`
			ObjectFormat         string `json:"objectFormat"`
			ObjectEncoding       string `json:"objectEncoding"`
			FilePermission       string `json:"filePermission"`
		}
		if yaml.Unmarshal([]byte(s), &it) != nil {
			continue
		}
		o := secretObject{Name: it.ObjectName, File: cmpOrStr(it.ObjectAlias, it.ObjectName)}
		if it.ObjectType == "key" || it.ObjectType == "cert" {
			o.Said = append(o.Said, fmt.Sprintf("it's a Key Vault %s, so put its content, as the file had it, in a secret", it.ObjectType))
		}
		if it.ObjectVersion != "" {
			o.Said = append(o.Said, "it names a version of the secret, "+it.ObjectVersion+", and the target's secret has its own versions, so the latest is mounted")
		}
		if it.ObjectVersionHistory > 1 {
			o.Said = append(o.Said, "it mounts its last versions in a folder (objectVersionHistory), which only Azure's provider does")
		}
		if it.ObjectFormat != "" || it.ObjectEncoding != "" {
			o.Said = append(o.Said, "its objectFormat or objectEncoding is Azure's provider's own, so put the value in the form the app reads")
		}
		if it.FilePermission != "" {
			var ok bool
			if o.Mode, ok = octalMode(it.FilePermission); !ok {
				o.Said = append(o.Said, "its filePermission "+it.FilePermission+" isn't an octal number, which Azure's provider refuses, so the target's default is used")
			}
		}
		out = append(out, o)
	}
	return out
}

// gcpSecrets reads the Google Cloud provider's secrets, the file is path or else fileName, and extractJSONKey writes one top-level key of a JSON secret
// GoogleCloudPlatform/secrets-store-csi-driver-provider-gcp@v1.23.0 config/config.go:41-58 and 100-106, util/key_extractor.go:26-37
func gcpSecrets(params map[string]string) []secretObject {
	var list []struct {
		ResourceName   string `json:"resourceName"`
		Path           string `json:"path"`
		FileName       string `json:"fileName"`
		ExtractJSONKey string `json:"extractJSONKey"`
		ExtractYAMLKey string `json:"extractYAMLKey"`
		Mode           *int32 `json:"mode"`
	}
	if yaml.Unmarshal([]byte(params["secrets"]), &list) != nil {
		return nil
	}
	var out []secretObject
	for _, it := range list {
		name, version, o := it.ResourceName, "", secretObject{}
		// the provider reads a global or regional Secret Manager secret, or a Parameter Manager parameter's version, util/constants.go:18-29
		// projects/<project>[/locations/<location>]/secrets/<name>/versions/<version>, projects/<project>/locations/<location>/parameters/<name>/versions/<version>
		if m := gcpResource.FindStringSubmatch(name); m != nil && (m[3] == "secrets" || m[2] != "") {
			name, version = m[4], m[5]
			switch {
			case m[3] == "parameters":
				o.Said = append(o.Said, "it's a Parameter Manager parameter's version on Google Cloud, not a Secret Manager secret, so put its value in a secret")
			case m[2] != "":
				o.Said = append(o.Said, "it's a regional secret in "+m[2]+" on Google Cloud, so put the target's secret where the target's rules on location want it")
			}
		} else {
			o.Said = append(o.Said, "its resourceName isn't a Secret Manager or Parameter Manager path the provider reads, so it's written as it is")
		}
		file := cmpOrStr(it.Path, it.FileName)
		o.Name, o.File = name, file
		// the provider reads mode as a number, octal or decimal in the YAML, config/config.go:55-57
		if it.Mode != nil {
			if *it.Mode >= 0 && *it.Mode <= 0o777 {
				o.Mode = fmt.Sprintf("%04o", *it.Mode)
			} else {
				o.Said = append(o.Said, fmt.Sprintf("its mode %d is outside 0 to 0777, which the provider refuses, so the target's default is used", *it.Mode))
			}
		}
		switch {
		case it.ExtractJSONKey != "":
			o.File, o.Keys = "", []secretKey{{Key: it.ExtractJSONKey, File: file, Mode: o.Mode}}
		case it.ExtractYAMLKey != "":
			o.File, o.Unsplit = "", []string{fmt.Sprintf("%s (extractYAMLKey %s)", file, it.ExtractYAMLKey)}
		}
		if version != "" && version != "latest" {
			o.Said = append(o.Said, "it names version "+version+" of the secret, and the target's secret has its own versions, so the latest is mounted")
		}
		out = append(out, o)
	}
	return out
}

// cmpOrStr gives back a, or b when a is empty
func cmpOrStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// jmesPathOf writes a top-level key as a JMESPath, quoted when it isn't an identifier
func jmesPathOf(k string) string {
	if jmesIdentifier.MatchString(k) {
		return k
	}
	return `"` + k + `"`
}

// secretFormats name the secrets in a Secrets Store CSI class's parameters as a cloud's provider reads them, each file under the name the source wrote it to
// keys is false when the split files are left out, as decided
var secretFormats = map[string]func(objs []secretObject, params map[string]any, keys bool){
	// the AWS provider names a file by objectAlias with slashes made _, so an alias with a slash turns that off (provider/secret_descriptor.go:115-129, 393-403)
	// it refuses two objects of one objectName unless their aliases or version labels tell them apart, and an alias used twice, a jmesPath entry's too (lines 435-505),
	// so a secret's files are merged by name: one object per whole file, aliased where its file isn't the name's own, and every key on the first
	capability.SecretsAWSObjects: func(objs []secretObject, params map[string]any, keys bool) {
		tr := "_"
		for _, o := range objs {
			hasSlash := strings.Contains(o.File, "/")
			for _, k := range o.Keys {
				hasSlash = hasSlash || strings.Contains(k.File, "/")
			}
			if hasSlash {
				tr, params["pathTranslation"] = "", "False"
			}
		}
		var l []any
		for _, g := range secretGroups(objs) {
			def := strings.ReplaceAll(g.name, "/", tr)
			if tr == "" {
				def = strings.TrimLeft(g.name, "/")
			}
			// a secret written only by key still gets one object, the provider writes its whole value under the name's own file beside the keys
			wholes := g.wholes
			if len(wholes) == 0 {
				wholes = []secretFile{{}}
			}
			for i, w := range wholes {
				it := map[string]any{"objectName": g.name, "objectType": "secretsmanager"}
				// checking if the file differs from the one the name gives, if so the alias keeps it
				if w.file != "" && w.file != def {
					it["objectAlias"] = w.file
				}
				if w.mode != "" {
					it["filePermission"] = w.mode
				}
				if keys && i == 0 && len(g.keys) > 0 {
					var js []any
					for _, k := range g.keys {
						j := map[string]any{"path": jmesPathOf(k.Key), "objectAlias": k.File}
						if k.Mode != "" {
							j["filePermission"] = k.Mode
						}
						js = append(js, j)
					}
					it["jmesPath"] = js
				}
				l = append(l, it)
			}
		}
		params["objects"] = yamlString(l)
	},
	// Azure's objects are an array of YAML strings, one per secret, its provider names a file by objectAlias and takes filePermission in octal
	// an object written twice is written once, its file would be the same
	capability.SecretsAzureObjects: func(objs []secretObject, params map[string]any, _ bool) {
		var arr []string
		for _, g := range secretGroups(objs) {
			wholes := g.wholes
			if len(wholes) == 0 {
				wholes = []secretFile{{}}
			}
			for _, w := range wholes {
				it := map[string]any{"objectName": g.name, "objectType": "secret"}
				if w.file != "" && w.file != g.name {
					it["objectAlias"] = w.file
				}
				if w.mode != "" {
					it["filePermission"] = w.mode
				}
				if y := yamlString(it); !slices.Contains(arr, y) {
					arr = append(arr, y)
				}
			}
		}
		params["objects"] = yamlString(map[string]any{"array": arr})
	},
	// the Google Cloud provider names a file by path, extractJSONKey writes one top-level key, and mode is a number (config/config.go:41-58)
	capability.SecretsGCPSecrets: func(objs []secretObject, params map[string]any, keys bool) {
		var l []any
		for _, g := range secretGroups(objs) {
			res := "projects/<project>/secrets/" + g.name + "/versions/latest"
			wholes := g.wholes
			if len(wholes) == 0 && (!keys || len(g.keys) == 0) {
				wholes = []secretFile{{file: g.name}}
			}
			for _, w := range wholes {
				it := map[string]any{"resourceName": res, "path": cmpOrStr(w.file, g.name)}
				if n, err := strconv.ParseInt(w.mode, 8, 32); w.mode != "" && err == nil {
					it["mode"] = n
				}
				l = append(l, it)
			}
			if keys {
				for _, k := range g.keys {
					it := map[string]any{"resourceName": res, "path": k.File, "extractJSONKey": k.Key}
					if n, err := strconv.ParseInt(k.Mode, 8, 32); k.Mode != "" && err == nil {
						it["mode"] = n
					}
					l = append(l, it)
				}
			}
		}
		params["secrets"] = yamlString(l)
	},
}

// secretFile is one whole file a secret is written to, with its permission bits
type secretFile struct{ file, mode string }

// secretGroup is one secret's files across a class, every whole file once and every key once, by file
type secretGroup struct {
	name   string
	wholes []secretFile
	keys   []secretKey
}

// secretGroups takes a class's secrets and gives back one group per secret name, in the order the names first come, a file written twice kept once
// the source's providers each take a secret listed more than once, a key per entry in Google Cloud's, so the same name's entries are merged before they're written
func secretGroups(objs []secretObject) []secretGroup {
	var out []secretGroup
	at := map[string]int{}
	for _, o := range objs {
		i, ok := at[o.Name]
		if !ok {
			i = len(out)
			at[o.Name] = i
			out = append(out, secretGroup{name: o.Name})
		}
		g := &out[i]
		if o.File != "" && !slices.ContainsFunc(g.wholes, func(w secretFile) bool { return w.file == o.File }) {
			g.wholes = append(g.wholes, secretFile{file: o.File, mode: o.Mode})
		}
		for _, k := range o.Keys {
			if !slices.ContainsFunc(g.keys, func(e secretKey) bool { return e.File == k.File }) {
				g.keys = append(g.keys, k)
			}
		}
	}
	return out
}

// yamlString writes a value as the YAML string a SecretProviderClass parameter holds
func yamlString(v any) string {
	// the error is dropped, marshalling maps, strings and slices cant fail
	b, _ := yaml.Marshal(v)
	return string(b)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
