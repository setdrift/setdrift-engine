// names shaped like the accounts service accounts and robot users have, which the collector and the gatekeeper must both keep as a URL's user rather than take for tokens
// pkg/redact's tests and the parity test between it and the gatekeeper's detector share them, no detection code is here

package testnames

import (
	"math/rand/v2"
	"strings"
)

// Kept are account names a URL's user can be that neither detector takes for a token
var Kept = []string{
	"git",
	"oauth2",
	"x-access-token",
	"x-token-auth",
	"AWS",
	"_json_key",
	"deploy",
	"deploy-bot-production",
	"svc-shop-ci-2024-prod",
	"ServiceAccountForCiCd",
	"Shop_Deployer_2024_Prod_EUWest1_ReadOnly",
	"Acme-Shop-Deployer-Prod-EU-West1-2024-v2",
	"terraformcloudagentprod2024",
	"kubernetes123deployer456",
	"Sync-DB-1-Deploy-Vault-Secrets-Worker",
	"sync-v2-prod-US-EKS-ingress-2025-redis",
	"k8s_staging_operator_RO_secrets_controller",
	"Cluster_RW_Secrets_Shop_v2_01_v3_Deploy",
	"svcacctk8sprduseast1readonlydeployer2024",
	"bkstgpluginkbrntsrdrprd1usw2acmeshop2024",
	"cnpgpostgresqloperatorbackupwalarchiver2024",
	"svcacctk8sprdusw2shop",
	"prdusw2shopprdk8sbot",
	"shopprdusw2deployer01",
	"2025euw1k8smgmtstagingvault",
	"x86usw2archivereuw1mgmtregistry",
	"cnpg2026backupargocdarm64x86",
	"nightlyreportexporterwarehouse2024",
	"fulfillmentqueueconsumerusw2",
	"fintechledgerreconciler7",
}

// Realistic makes n users of the shape service accounts and robot users have, words, abbreviations, versions, regions and years, joined in the usual ways, by a fixed seed
func Realistic(n int) []string {
	words := []string{"acme", "shop", "deploy", "deployer", "sync", "vault", "secrets", "worker", "operator", "controller", "cluster", "staging", "prod", "production",
		"dev", "ingress", "redis", "postgres", "postgresql", "backup", "archiver", "readonly", "reader", "writer", "admin", "service", "account", "pipeline", "runner",
		"github", "gitlab", "bitbucket", "terraform", "argocd", "flux", "helm", "registry", "mirror", "cache", "metrics", "logging", "backstage", "plugin", "kubernetes",
		"orders", "payments", "billing", "catalog", "search", "gateway", "proxy", "agent", "bot", "robot", "release", "build", "ci", "cd", "eks", "aks", "gke"}
	abbrs := []string{"k8s", "svc", "acct", "prd", "stg", "ro", "rw", "db", "cnpg", "bkstg", "ops", "sre", "infra", "mgmt", "iam", "sa"}
	tags := []string{"v1", "v2", "v3", "01", "02", "2024", "2025", "2026", "use1", "usw2", "euw1", "us-east-1", "eu-west-1", "east1", "west2", "x86", "arm64"}
	seps := []string{"-", "_", "", "."}
	r := rand.New(rand.NewPCG(3, 4))
	var out []string
	for len(out) < n {
		sep := seps[r.IntN(len(seps))]
		style := r.IntN(4)
		var parts []string
		for len(strings.Join(parts, sep)) < 20+r.IntN(24) {
			var p string
			switch k := r.IntN(10); {
			case k < 6:
				p = words[r.IntN(len(words))]
			case k < 8:
				p = abbrs[r.IntN(len(abbrs))]
			default:
				p = tags[r.IntN(len(tags))]
			}
			// casing the part, all lower, a capital first, or upper case for a short one
			switch {
			case style == 1:
				p = strings.ToUpper(p[:1]) + p[1:]
			case style == 2 && len(p) <= 3:
				p = strings.ToUpper(p)
			case style == 3 && r.IntN(2) == 0:
				p = strings.ToUpper(p[:1]) + p[1:]
			}
			parts = append(parts, p)
		}
		out = append(out, strings.Join(parts, sep))
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
