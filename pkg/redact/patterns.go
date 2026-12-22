// matches values that are credentials whatever theyre called, like a private key, a token with a known prefix or a password in a connection string
// the token shapes with a vendor prefix are adapted from the gitleaks rule set (github.com/gitleaks/gitleaks, MIT License, Copyright (c) 2019 Zachary Rice), see NOTICE

package redact

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// valuePattern is one shape of credential, what it is and how to find it
type valuePattern struct {
	// the description the finding shows
	what string
	// the pattern a value of this kind matches
	re *regexp.Regexp
	// check takes the match and its groups and tells if its really a credential, nil means any match is
	check func(m []string) bool
}

// valuePatterns match values that are credentials whatever theyre called
var valuePatterns = []valuePattern{
	{"a private key", regexp.MustCompile(`-----BEGIN[ A-Z0-9]*PRIVATE KEY(?: BLOCK)?-----|PuTTY-User-Key-File-\d+:`), nil},
	{"an AWS access key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), nil},
	{"a JSON web token", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`), nil},
	// a URL or DSN password thats a variable, like ${DB_PASSWORD}, is a reference and left alone
	{"a URL with a password", regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:([^/\s@]{3,})@`), last(notReference)},
	{"a DSN with a password", regexp.MustCompile(`\b[A-Za-z0-9_.-]+:([^\s@/:]{3,})@(?:tcp|unix|udp)\(`), last(notReference)},
	{"a connection string with a password", regexp.MustCompile(`(?i)(?:^|[;\s"'])(?:password|pwd)\s*=\s*([^;\s"']{3,})`), last(plausibleValue)},
	{"a .pgpass line", regexp.MustCompile(`(?m)^[^:\s#]+:(?:\d+|\*):[^:\s]+:[^:\s]+:([^:\s]{3,})$`), last(plausibleValue)},
	{"an Azure SAS signature", regexp.MustCompile(`[?&;]sig=[A-Za-z0-9%+/=]{20,}`), nil},
	{"an Azure shared access key", regexp.MustCompile(`(?i)SharedAccessKey=[A-Za-z0-9+/]{40,}={0,2}`), nil},
	{"an Azure storage account key", regexp.MustCompile(`AccountKey=[A-Za-z0-9+/]{86}==`), nil},
	{"an Azure AD client secret", regexp.MustCompile(`(?:^|[^A-Za-z0-9_~.])[A-Za-z0-9_~.]{3}\dQ~[A-Za-z0-9_~.-]{31,34}`), nil},
	{"a bearer token", regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._~+/-]{16,}=*)`), last(mixedToken)},
	{"a basic auth credential", regexp.MustCompile(`(?i)\bbasic\s+([A-Za-z0-9+/]{6,}={0,2})`), last(userPassword)},
	{"a registry auth", regexp.MustCompile(`"auth"\s*:\s*"([A-Za-z0-9+/]{6,}={0,2})"`), last(userPassword)},
	{"a password hash", regexp.MustCompile(`\$(?:2[abxy]?|apr1|1|5|6|y|7|argon2(?:id|i|d)|scrypt|pbkdf2[-_a-z0-9]*)\$[./A-Za-z0-9$=,+-]{16,}`), nil},
	{"a credential in a URL query", regexp.MustCompile(`(?i)[?&](?:access_token|token|api_key|apikey|password|client_secret|secret|auth)=([^&\s#"']{8,})`), last(notReference)},
	{"a GitHub token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`), nil},
	{"a GitHub fine-grained token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{50,}`), nil},
	{"a GitLab token", regexp.MustCompile(`\bgl(?:pat|dt|rt|ptt|soat|ft|imt|oas|cbt)-[A-Za-z0-9_-]{20,}`), nil},
	{"a Slack token", regexp.MustCompile(`\bxox[abeoprs]-[A-Za-z0-9-]{10,}|\bxapp-\d-[A-Z0-9]+-\d+-[a-z0-9]+`), nil},
	{"a Slack webhook URL", regexp.MustCompile(`https://hooks\.slack\.com/(?:services|workflows|triggers)/T[A-Z0-9]+/[A-Za-z0-9]+/[A-Za-z0-9]{20,}`), nil},
	{"a Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), nil},
	{"a Google OAuth client secret", regexp.MustCompile(`\bGOCSPX-[A-Za-z0-9_-]{28}`), nil},
	{"a Stripe key", regexp.MustCompile(`\b[rs]k_(?:live|test)_[0-9A-Za-z]{24,}`), nil},
	{"an npm token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`), nil},
	{"a PyPI token", regexp.MustCompile(`\bpypi-AgEIcHlwaS5vcmc[A-Za-z0-9_-]{50,}`), nil},
	{"a Docker Hub token", regexp.MustCompile(`\bdckr_pat_[A-Za-z0-9_-]{27,}`), nil},
	{"a SendGrid API key", regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}`), nil},
	{"an Anthropic API key", regexp.MustCompile(`\bsk-ant-(?:api|admin)\d{2}-[A-Za-z0-9_-]{32,}`), nil},
	{"an OpenAI API key", regexp.MustCompile(`\bsk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{40,}|\bsk-[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20}`), nil},
	{"a Hugging Face token", regexp.MustCompile(`\bhf_[A-Za-z]{34,}`), nil},
	{"a HashiCorp Vault token", regexp.MustCompile(`\bhv[sbr]\.[A-Za-z0-9_-]{24,}`), nil},
	{"a Terraform Cloud token", regexp.MustCompile(`\b[A-Za-z0-9]{14}\.atlasv1\.[A-Za-z0-9_=-]{60,}`), nil},
	{"a DigitalOcean token", regexp.MustCompile(`\bdo[por]_v1_[a-f0-9]{64}`), nil},
	{"a Shopify token", regexp.MustCompile(`\bshp(?:at|ca|pa|ss)_[a-fA-F0-9]{32}`), nil},
	{"a Doppler token", regexp.MustCompile(`\bdp\.(?:pt|st|sa|ct|scim|audit)\.[A-Za-z0-9]{40,}`), nil},
	{"a Grafana token", regexp.MustCompile(`\bglc_[A-Za-z0-9+/]{32,}={0,2}|\bglsa_[A-Za-z0-9]{32}_[A-Fa-f0-9]{8}`), nil},
	{"a Linear API key", regexp.MustCompile(`\blin_api_[A-Za-z0-9]{40}`), nil},
	{"an Atlassian API token", regexp.MustCompile(`\bATATT3[A-Za-z0-9_=-]{180,}`), nil},
	{"a Postman API key", regexp.MustCompile(`\bPMAK-[a-f0-9]{24}-[a-f0-9]{34}`), nil},
	{"a New Relic key", regexp.MustCompile(`\bNRAK-[A-Z0-9]{27}`), nil},
	{"a Sentry token", regexp.MustCompile(`\bsntr[ysu]_[A-Za-z0-9_=+/-]{40,}`), nil},
	{"a Telegram bot token", regexp.MustCompile(`\b\d{8,10}:AA[A-Za-z0-9_-]{32,33}\b`), nil},
	{"a Square token", regexp.MustCompile(`\b(?:EAAA|sq0atp-|sq0csp-)[A-Za-z0-9_-]{22,60}`), nil},
	{"a Mailchimp API key", regexp.MustCompile(`\b[0-9a-f]{32}-us\d{1,2}\b`), nil},
	{"a Mailgun API key", regexp.MustCompile(`\bkey-[0-9a-f]{32}\b`), nil},
	{"a Twilio API key", regexp.MustCompile(`\bSK[0-9a-fA-F]{32}\b`), nil},
	{"a Databricks token", regexp.MustCompile(`\bdapi[a-f0-9]{32}(?:-\d)?\b`), nil},
	{"an Alibaba Cloud access key", regexp.MustCompile(`\bLTAI[A-Za-z0-9]{20}\b`), nil},
	{"an age secret key", regexp.MustCompile(`AGE-SECRET-KEY-1[QPZRY9X8GF2TVDW0S3JN54KHCE6MUA7L]{58}`), nil},
	{"a Kubernetes bootstrap token", regexp.MustCompile(`\b[a-z0-9]{6}\.([a-z0-9]{16})\b`), last(mixedToken)},
	{"a password in a config file", regexp.MustCompile(`(?im)^[ \t]*(?:requirepass|masterauth|bindpw|rootpw)[ \t]+["']?([^\s"']{4,})`), last(plausibleAssigned)},
	{"a password in a .netrc file", regexp.MustCompile(`(?i)\blogin\s+\S+\s+password\s+(\S{4,})`), last(plausibleAssigned)},
	{"a password in an XML file", regexp.MustCompile(`(?i)<(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|secret[_-]?key|client[_-]?secret)>([^<]{4,})</`), last(plausibleAssigned)},
	// a password assigned in a config file held in a ConfigMap, not one read from a variable ($VAR, ${VAR}, {{ .x }})
	{"a password in a config file", regexp.MustCompile(`(?i)(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)["']?\s*[:=]\s*["']?([^\s"',;]{4,})`), assignedValue},
}

// matchValue takes a value and gives back what kind of credential it unmistakably is, from valuePatterns, or empty when its none
func matchValue(v string) string {
	// trying each pattern in order, the first match names the value
	for _, p := range valuePatterns {
		// checking if the pattern has no check, if so any match names the value
		if p.check == nil {
			// checking if this pattern matches anywhere in the value
			if p.re.MatchString(v) {
				return p.what
			}
			continue
		}
		// going through the matches, the first that passes the check names the value
		for _, m := range p.re.FindAllStringSubmatch(v, 32) {
			// checking if this match is really a credential
			if p.check(m) {
				return p.what
			}
		}
	}
	return ""
}

// last takes a check on one string and gives back a check on a match, run on its last group, or the whole match when it has none
func last(check func(string) bool) func([]string) bool {
	return func(m []string) bool { return check(m[len(m)-1]) }
}

// assignedValue tells if a name and value caught in a config file are a secret, a plausible value thats not the name of a Secret, like key-secret=shop-db
func assignedValue(m []string) bool {
	return plausibleAssigned(m[2]) && !secretObjectName(m[1], m[2])
}

// notReference tells if a password caught in a URL or DSN is a value rather than a variable like ${DB_PASSWORD} or $(DB_PASSWORD)
func notReference(s string) bool {
	return !reference.MatchString(s) && !strings.HasPrefix(s, "${") && !strings.HasPrefix(s, "$(") && !strings.HasPrefix(s, "{{")
}

// plausibleAssigned tells if a value assigned in a config file could be the secret, a reference or template cut short at a space, like $(cat or {{, isnt
func plausibleAssigned(s string) bool {
	return notReference(s) && !strings.HasPrefix(s, "<%") && plausibleValue(s)
}

// mixedToken tells if a word after Bearer, or the secret half of a bootstrap token, looks like a token rather than a plain word, it has a digit or a symbol
func mixedToken(s string) bool {
	// going through the runes, looking for one thats not a letter
	for _, r := range s {
		// checking if its a digit or a symbol
		if !unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// userPassword tells if s is base64 of user:password, the shape of HTTP basic auth and a registry's auth field
func userPassword(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	// checking if it didnt decode, if so trying it without padding
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
		if err != nil {
			return false
		}
	}
	text := string(b)
	user, pass, ok := strings.Cut(text, ":")
	// checking if it reads as text holding a user and a password
	return ok && user != "" && pass != "" && utf8.ValidString(text) && printable(text)
}

// printable tells if s is text a person could read, with no control characters but tabs and line breaks
func printable(s string) bool {
	// going through the runes, any control character but a tab or line break means its binary
	for _, r := range s {
		// checking if its a control character other than a tab or line break, or a rune that didnt decode
		if r == utf8.RuneError || (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') {
			return false
		}
	}
	return true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
