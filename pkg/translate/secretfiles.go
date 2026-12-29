// reads the secrets a Secrets Store CSI class mounts as its source provider reads them, and writes them for the target's provider under the same file names
// the app reads the files and the class's secretObjects name them (kubernetes-sigs/secrets-store-csi-driver@v1.6.2 pkg/util/secretutil/secret.go:199-201), so a file name is part of the class's meaning

package translate

import (
	"fmt"
	"regexp"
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
}

// secretKey is one top-level JSON key of a secret written to a file of its own
type secretKey struct {
	Key, File string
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
		JMESPath           []struct {
			Path        string `json:"path"`
			ObjectAlias string `json:"objectAlias"`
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
		for _, j := range it.JMESPath {
			// checking if the path reads one top-level key, if so another provider can split the same key out
			if jmesIdentifier.MatchString(j.Path) {
				o.Keys = append(o.Keys, secretKey{Key: j.Path, File: file(j.ObjectAlias)})
			} else if m := jmesQuoted.FindStringSubmatch(j.Path); m != nil {
				o.Keys = append(o.Keys, secretKey{Key: m[1], File: file(j.ObjectAlias)})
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
	}
	if yaml.Unmarshal([]byte(params["secrets"]), &list) != nil {
		return nil
	}
	var out []secretObject
	for _, it := range list {
		name, version := it.ResourceName, ""
		// projects/<project>/secrets/<name>/versions/<version>
		if i := strings.Index(name, "/secrets/"); i >= 0 {
			rest := strings.Split(name[i+len("/secrets/"):], "/")
			name = rest[0]
			if len(rest) >= 3 && rest[1] == "versions" {
				version = rest[2]
			}
		}
		file := cmpOrStr(it.Path, it.FileName)
		o := secretObject{Name: name, File: file}
		switch {
		case it.ExtractJSONKey != "":
			o.File, o.Keys = "", []secretKey{{Key: it.ExtractJSONKey, File: file}}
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
		for _, o := range objs {
			it := map[string]any{"objectName": o.Name, "objectType": "secretsmanager"}
			def := strings.ReplaceAll(o.Name, "/", tr)
			if tr == "" {
				def = strings.TrimLeft(o.Name, "/")
			}
			// checking if the file differs from the one the name gives, if so the alias keeps it, a secret written only by key keeps its own file beside them
			if o.File != "" && o.File != def {
				it["objectAlias"] = o.File
			}
			if keys && len(o.Keys) > 0 {
				var js []any
				for _, k := range o.Keys {
					js = append(js, map[string]any{"path": jmesPathOf(k.Key), "objectAlias": k.File})
				}
				it["jmesPath"] = js
			}
			l = append(l, it)
		}
		params["objects"] = yamlString(l)
	},
	// Azure's objects are an array of YAML strings, one per secret, its provider names a file by objectAlias
	capability.SecretsAzureObjects: func(objs []secretObject, params map[string]any, _ bool) {
		var arr []string
		for _, o := range objs {
			it := map[string]any{"objectName": o.Name, "objectType": "secret"}
			if o.File != "" && o.File != o.Name {
				it["objectAlias"] = o.File
			}
			arr = append(arr, yamlString(it))
		}
		params["objects"] = yamlString(map[string]any{"array": arr})
	},
	// the Google Cloud provider names a file by path, and extractJSONKey writes one top-level key
	capability.SecretsGCPSecrets: func(objs []secretObject, params map[string]any, keys bool) {
		var l []any
		for _, o := range objs {
			res := "projects/<project>/secrets/" + o.Name + "/versions/latest"
			if o.File != "" || !keys || len(o.Keys) == 0 {
				l = append(l, map[string]any{"resourceName": res, "path": cmpOrStr(o.File, o.Name)})
			}
			if keys {
				for _, k := range o.Keys {
					l = append(l, map[string]any{"resourceName": res, "path": k.File, "extractJSONKey": k.Key})
				}
			}
		}
		params["secrets"] = yamlString(l)
	},
}

// yamlString writes a value as the YAML string a SecretProviderClass parameter holds
func yamlString(v any) string {
	// the error is dropped, marshalling maps, strings and slices cant fail
	b, _ := yaml.Marshal(v)
	return string(b)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
