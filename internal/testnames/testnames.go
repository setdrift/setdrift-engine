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

// englishWords are plain English words a namespace, a component or a team can be named with, none of them among the detectors' known words
var englishWords = strings.Fields(`
	observability recommendations administrator notification notifications externalsecrets certificate certificates configuration configurations
	authentication authorization integration integrations environment environments application applications subscription subscriptions organization
	organizations replication replicator scheduler schedulers collector collectors exporter exporters importer importers processor processors analytics
	analyzer dashboard dashboards discovery identity identities provisioner provisioning reconciler reconcile translation translations localization
	messaging messenger publisher publishers subscriber subscribers consumer consumers producer producers listener listeners dispatcher dispatch storage
	persistent persistence volume volumes snapshot snapshots retention compliance security secure scanner scanning policy policies governance audit
	auditor auditing telemetry instrumentation profiler profiling debugger debugging diagnostics healthcheck health checker readiness liveness autoscaler
	autoscaling scaling balancer balancing networking network networks firewall routing router routers resolver resolvers endpoint endpoints connector
	connectors adapter adapters bridge bridges transformer transformers indexer indexing crawler crawlers searcher recommender ranking ranker
	personalization marketing campaign campaigns customer customers support ticketing helpdesk invoice invoices invoicing accounting finance treasury
	ledger reporting reporter reports warehouse warehousing fulfillment shipping shipment shipments delivery tracking tracker logistics supplier
	suppliers procurement purchasing merchant merchants vendor vendors partner partners affiliate affiliates loyalty rewards promotion promotions
	discount discounts pricing quotation quotes renewal renewals onboarding offboarding enrollment registration signup profile profiles preferences
	settings session sessions webhook webhooks callback callbacks notifier mailer mailing newsletter emailer chatbot assistant translator transcoder
	encoder decoder renderer rendering thumbnail thumbnails uploader uploads downloader downloads media streaming player playback recorder recording
	transcription moderation moderator classifier classification prediction predictor inference training trainer experiment experiments feature features
	flagging rollout canary blueprint template templates generator generators validator validation sanitizer formatter parser parsing compiler bundler
	packager installer updater upgrader migrator migration migrations seeder fixtures orchestrator coordinator supervisor watcher watchdog heartbeat
	janitor cleaner cleanup reaper garbage compactor aggregator aggregation summarizer calculator estimator forecaster planner allocator quota quotas
	limiter throttler ratelimiter circuit breaker retrier resilience failover recovery disaster continuity archival retrieval lookup directory everything
	somebody something wonderful beautiful knowledge community important different experience government question information understanding development
	education relationship background management performance technology university situation international opportunity population conversation literature
	particular economic political scientific professional necessary especially individual successful generally difficult certainly available possible
	remember increase evidence analysis material condition position response attention character interest building language problem process product
	program project property quality research resource society student surface system teacher theory thought treatment village weather window
`)

// sideNames are run-on names EnglishSides and LetterSides put a run after, with a dot
var sideNames = []string{"svcacctk8sprdusw2shop", "svcacctk8sprdusw2shopapi", "2025euw1k8smgmtstagingvault", "prdusw2shopprdk8sbot"}

// EnglishSides makes n users of a run-on name, a dot and englishWords joined until theyre 12 characters or more, like svcacctk8sprdusw2shop.observability, by a fixed seed
func EnglishSides(n int) []string {
	r := rand.New(rand.NewPCG(13, 14))
	out := make([]string, n)
	// making each user, joining words until the run is long enough for the side check to judge
	for i := range out {
		run := ""
		for len(run) < 12 {
			run += englishWords[r.IntN(len(englishWords))]
		}
		out[i] = sideNames[i%len(sideNames)] + "." + run
	}
	return out
}

// LetterSides makes n users of a run-on name, a dot and size random lower-case letters, by a fixed seed
func LetterSides(n, size int) []string {
	r := rand.New(rand.NewPCG(15, uint64(size)))
	out := make([]string, n)
	// making each user
	for i := range out {
		b := make([]byte, size)
		for j := range b {
			b[j] = byte('a' + r.IntN(26))
		}
		out[i] = sideNames[i%len(sideNames)] + "." + string(b)
	}
	return out
}

// RunOnInputs are the runs both detectors' run-on checks must answer alike, Realistic(20000) in lower case, with and without its separators, then 100000 random lower-case runs of 12 to 40 by a fixed seed
func RunOnInputs() []string {
	var out []string
	// going through the names, adding each in lower case as it is and with its separators taken out
	for _, u := range Realistic(20000) {
		u = strings.ToLower(u)
		out = append(out, u, strings.NewReplacer("-", "", "_", "", ".", "", "~", "").Replace(u))
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	r := rand.New(rand.NewPCG(11, 12))
	// making the random runs
	for range 100000 {
		b := make([]byte, 12+r.IntN(29))
		for j := range b {
			b[j] = alphabet[r.IntN(len(alphabet))]
		}
		out = append(out, string(b))
	}
	return out
}

// RunOnAnswers is how a run-on check answered RunOnInputs, how many it read as words and an FNV-1a hash of every answer in order
// each detector's test compares its own answers to RunOnWords and RunOnHash, so the two answer alike
func RunOnAnswers(check func(string) bool) (words int, hash uint64) {
	hash = 14695981039346656037
	// going through the inputs, counting the words and hashing each answer
	for _, s := range RunOnInputs() {
		b := byte(0)
		if check(s) {
			b = 1
			words++
		}
		hash = (hash ^ uint64(b)) * 1099511628211
	}
	return words, hash
}

// RunOnWords and RunOnHash are RunOnAnswers for the run-on check both detectors have, a change to one must change these and the other together
const (
	RunOnWords        = 22159
	RunOnHash  uint64 = 17518114866091560632
)

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
