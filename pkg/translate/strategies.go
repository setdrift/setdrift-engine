// the strategies the capability map names, each a mechanism that differs by more than its values, implemented here
// a platform or cloud picks one by name in its YAML, TestStrategiesImplemented fails when a name the map takes has none here

package translate

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/capability"
	"sigs.k8s.io/yaml"
)

// trusts write RESTORE.md's steps that make an identity's cloud trust a new cluster's OIDC issuer for one ServiceAccount, subject is its OIDC subject
var trusts = map[string]func(b *strings.Builder, id Identity, subject string){
	capability.TrustAWSIAMRole: func(b *strings.Builder, id Identity, subject string) {
		account := ""
		if parts := strings.Split(id.ID, ":"); len(parts) >= 5 {
			account = parts[4]
		}
		role := id.ID[strings.LastIndex(id.ID, "/")+1:]
		get := "`aws iam get-role` shows it"
		// checking if the role's name can go in the command as it is, if not the command names no role, a name like --endpoint-url=... would be an option
		if !shellmd.ArgRefused(role, false) {
			get = shellmd.CodeSpan("aws iam get-role "+shellmd.FlagArg("--role-name", role)) + " shows it"
		}
		fmt.Fprintf(b, " keeps AWS IAM role %s. Register the issuer with AWS IAM once, then add a statement to the role's trust policy (%s; keep its other statements).\n\n", shellmd.InlineCode(id.ID), get)
		b.WriteString(shellmd.Block("sh", []string{`aws iam create-open-id-connect-provider --url "$ISSUER" --client-id-list sts.amazonaws.com`}))
		// the account and subject are JSON strings, so a value from the cluster cant end one and add to the policy, jsonString is defined in images.go
		fmt.Fprintf(b, "```json\n{\n  \"Effect\": \"Allow\",\n  \"Principal\": {\"Federated\": %s},\n  \"Action\": \"sts:AssumeRoleWithWebIdentity\",\n  \"Condition\": {\"StringEquals\": {\n    \"<ISSUER without https://>:sub\": %s,\n    \"<ISSUER without https://>:aud\": \"sts.amazonaws.com\"\n  }}\n}\n```\n\n",
			jsonString("arn:aws:iam::"+account+":oidc-provider/<ISSUER without https://>"), jsonString(subject))
	},
	capability.TrustAzureFederatedCredential: func(b *strings.Builder, id Identity, subject string) {
		find := "`az identity list` finds the identity with this client ID, and its name and resource group"
		// checking if the client ID is a GUID, as Azure's are, if so the lookup names it, anything else from the cluster stays out of a command
		if azureGUID.MatchString(id.ID) {
			find = fmt.Sprintf("`az identity list --query \"[?clientId=='%s']\"` finds the identity's name and resource group", id.ID)
		}
		fmt.Fprintf(b, " keeps Azure managed identity %s. Add a federated credential for the new cluster (%s).\n\n", shellmd.InlineCode(id.ID), find)
		b.WriteString(shellmd.Block("sh", []string{"az identity federated-credential create " + shellmd.FlagArg("--name", id.Namespace+"-"+id.ServiceAccount) +
			" --identity-name '<identity name>' --resource-group '<resource group>' \\\n  --issuer \"$ISSUER\" " + shellmd.FlagArg("--subject", subject) + " --audiences api://AzureADTokenExchange"}))
	},
	capability.TrustGCPWorkloadIdentityPool: func(b *strings.Builder, id Identity, subject string) {
		fmt.Fprintf(b, " keeps Google service account %s. Google Cloud federates another cluster through a workload identity pool and a credential configuration file, which isn't added to the Pods for you. Create the pool's provider for the issuer and let the ServiceAccount act as the Google service account, then follow Google's guide to mount the configuration (create-cred-config) and a projected token, with GOOGLE_APPLICATION_CREDENTIALS pointing at it.\n\n", shellmd.InlineCode(id.ID))
		b.WriteString(shellmd.Block("sh", []string{
			"gcloud iam workload-identity-pools providers create-oidc '<provider>' --location global --workload-identity-pool '<pool>' \\\n  --issuer-uri \"$ISSUER\" --attribute-mapping google.subject=assertion.sub",
			"gcloud iam service-accounts add-iam-policy-binding " + shellmd.ArgWord(id.ID) + " --role roles/iam.workloadIdentityUser \\\n  " +
				shellmd.FlagArg("--member", "principal://iam.googleapis.com/projects/<project number>/locations/global/workloadIdentityPools/<pool>/subject/"+subject),
		}))
	},
}

// imageCopies write RESTORE.md's commands that copy images to a platform's registry, after its setup lines
var imageCopies = map[string]func(m *capability.Map, imgs []Image, ic capability.ImageCopy) []string{
	// az acr import pulls each from the source with a password, one command per image
	capability.ImagesACRImport: func(m *capability.Map, imgs []Image, _ capability.ImageCopy) []string {
		var cmds []string
		for _, img := range imgs {
			user, pw := sourceLogin(m, img)
			acr := `--name "$ACR"`
			// checking if the profile's map names the registry, if so its name is written in place of the variable
			if img.To != "" {
				name, _, _ := strings.Cut(img.To, ".")
				acr = shellmd.FlagArg("--name", name)
			}
			// each value from the cluster goes in the one-word form, checked, so none is read as an option or a file, shellmd is defined in internal/shellmd
			cmds = append(cmds, fmt.Sprintf("az acr import %s %s %s --username %s --password \"$(%s)\"", acr, shellmd.FlagArg("--source", img.Ref), shellmd.FlagArg("--image", img.destRepo()+tagOrLatest(img.Tag)), user, pw))
		}
		return cmds
	},
	// crane signs in to each source registry, creates each repository where the registry needs it, then copies each image
	capability.ImagesCrane: func(m *capability.Map, imgs []Image, ic capability.ImageCopy) []string {
		cmds := loginLines(m, imgs)
		if ic.CreateRepository != "" {
			var repos []string
			for _, img := range imgs {
				if !slices.Contains(repos, img.destRepo()) {
					repos = append(repos, img.destRepo())
					cmds = append(cmds, strings.ReplaceAll(ic.CreateRepository, "{repository}", shellmd.ArgWord(img.destRepo())))
				}
			}
		}
		for _, img := range imgs {
			reg := `"$REGISTRY"`
			// checking if the profile's map names the registry, if so its written in place of the variable
			if img.To != "" {
				reg = shellmd.ArgWord(img.To)
			}
			// the source is checked as a word of its own, the repository and tag follow the registry, where only a hidden character can make them read as something else
			cmds = append(cmds, fmt.Sprintf("crane copy %s %s/%s", shellmd.ArgWord(img.Ref), reg, shellmd.PartWord(img.destRepo()+tagOrLatest(img.Tag))))
		}
		return cmds
	},
}

// bucketWriters write a cloud's object storage bucket for equivalent, the functions are in buckets.go
var bucketWriters = map[string]func(o *unstructured.Unstructured, b bucket, obj newObject) ([]*unstructured.Unstructured, []string){
	capability.BucketsACKS3:                ackS3Bucket,
	capability.BucketsConfigConnector:      configConnectorBucket,
	capability.BucketsAzureServiceOperator: azureBlobContainer,
}

// secretFormats name the secrets in a Secrets Store CSI class's parameters as a cloud's provider reads them
var secretFormats = map[string]func(names []string, params map[string]any){
	capability.SecretsAWSObjects: func(names []string, params map[string]any) {
		params["objects"] = listYAML(names, func(n string) map[string]any { return map[string]any{"objectName": n, "objectType": "secretsmanager"} })
	},
	// Azure's objects are an array of YAML strings, one per secret
	capability.SecretsAzureObjects: func(names []string, params map[string]any) {
		var arr []string
		for _, n := range names {
			// the error is dropped: marshalling plain maps, strings and slices can't fail
			b, _ := yaml.Marshal(map[string]any{"objectName": n, "objectType": "secret"})
			arr = append(arr, string(b))
		}
		// the error is dropped: marshalling plain maps, strings and slices can't fail
		b, _ := yaml.Marshal(map[string]any{"array": arr})
		params["objects"] = string(b)
	},
	capability.SecretsGCPSecrets: func(names []string, params map[string]any) {
		params["secrets"] = listYAML(names, func(n string) map[string]any {
			return map[string]any{"resourceName": "projects/<project>/secrets/" + n + "/versions/latest", "path": n}
		})
	},
}

// createCommands write RESTORE.md's step that creates the target cluster from the source's shape
var createCommands = map[string]func(b *strings.Builder, r *Result, ri RestoreInfo){
	capability.CreateAzAKS: azAKSCreate,
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
