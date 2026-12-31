// matches values that are credentials whatever theyre called, like a private key, a token with a known prefix or a password in a connection string
// the token shapes with a vendor prefix are adapted from the gitleaks rule set (github.com/gitleaks/gitleaks, MIT License, Copyright (c) 2019 Zachary Rice), see NOTICE

package redact

import (
	"encoding/base64"
	"maps"
	"net/url"
	"regexp"
	"slices"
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

// locators are, for a kind of credential, how to find it inside its pattern's last group, like one part of a URL's path, a kind without one is the whole group
// each takes the match and its groups, so it can go by the others, like a webhook URL's host, a match it finds none in isnt a credential
var locators = map[string]func(m []string) (start, end int, ok bool){
	"a webhook URL token":     hookPath,
	"a token in a URL's path": urlPathToken,
}

// literalOpen is how a quoted literal opens, a quote or a triple quote, after a prefix like Python's b or rb, each quote escaped or not, as in code held in a JSON string
const literalOpen = `(?:[rbuf]{0,2}(?:\\?["'\x60]){1,3})`

// typeName is the pattern of a type written after a name, like str, &'a str, String?, Optional[str], Vec<u8> or str | None
const typeName = `["']?&?(?:'[a-z]+[ \t]+)?(?:mut[ \t]+)?[A-Za-z_][\w.]*(?:\[(?:[^\[\]\r\n]|\[[^\[\]\r\n]*\])*\]|<(?:[^<>\r\n]|<[^<>\r\n]*>)*>|\?)*(?:[ \t]*\|[ \t]*[A-Za-z_][\w.]*(?:\[[^\[\]\r\n]*\])?)*["']?`

// typedValuePattern is a quoted value given to a name, with its type between them or not, from where the name ends, its what finds the forms of a literal the config file pattern below doesnt
// its a pattern of its own, so nothing that one finds is lost to a longer match, and findTyped runs it only after a secret word, so it costs little where theres none
var typedValuePattern = regexp.MustCompile(`(?i)^(?:(?:["']?[ \t]*\??:[ \t]*` + typeName + `|[ \t]+\*?string)[ \t]*=|\\?["']?[ \t]*(?:[?:+.]?=>?|:))[ \t]*` + literalOpen + `([^\s"'\x60]{4,})`)

// secretWords are the words a secret's name ends with, as the config file pattern below has them
var secretWords = []string{"password", "passwd", "pwd", "secret", "token", "apikey", "api_key", "api-key", "accesskey", "access_key", "access-key", "privatekey", "private_key", "private-key"}

// maxBinding is how far after a name its type and the value's start are read, so each name costs the same however long its line
const maxBinding = 512

// finders are, for a pattern run only at certain places, what finds its matches, as FindAllStringSubmatchIndex would give them
var finders = map[*regexp.Regexp]func(v string, n int, yield func(ix []int) bool){typedValuePattern: findTyped}

// wordEnd takes a value and a place in it and gives back where the secret word starting there ends, in any case, or 0 when none does
func wordEnd(v string, i int) int {
	// checking the first letter before comparing each word
	switch v[i] | 0x20 {
	case 'p', 's', 't', 'a':
		for _, w := range secretWords {
			if i+len(w) <= len(v) && strings.EqualFold(v[i:i+len(w)], w) {
				return i + len(w)
			}
		}
	}
	return 0
}

// isNameByte tells if c can be part of a name
func isNameByte(c byte) bool {
	return c == '_' || c == '-' || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z'
}

// findTyped gives yield the first n matches of typedValuePattern after a secret word, each with its groups an empty declaration, the name and the value, until yield gives back false
func findTyped(v string, n int, yield func(ix []int) bool) {
	// end is where the last match ended, none overlaps it
	end := 0
	for i := 0; i < len(v) && n != 0; i++ {
		after := wordEnd(v, i)
		if after == 0 {
			continue
		}
		window := v[after:min(len(v), after+maxBinding)]
		m := typedValuePattern.FindStringSubmatchIndex(window)
		if m == nil {
			continue
		}
		value, stop := after+m[2], after+m[3]
		// checking if the value runs to the end of what was read, if so it goes on to where it ends
		if stop == after+len(window) {
			// going on to the first space or quote, or the value's end
			if more := strings.IndexAny(v[stop:], " \t\r\n\f\"'`"); more >= 0 {
				stop += more
			} else {
				stop = len(v)
			}
		}
		// the name starts where its run of name characters does
		name := i
		for name > end && isNameByte(v[name-1]) {
			name--
		}
		start := max(name-1, 0)
		// checking if a colon comes before the name, a word after one isnt a name, unless more of the name comes before the secret word
		if name > 0 && v[name-1] == ':' {
			if name == i {
				continue
			}
			start, name = name, name+1
		}
		end, i = stop, stop-1
		n--
		if !yield([]int{start, stop, -1, -1, name, after, value, stop}) {
			return
		}
	}
}

// quotedAssigned tells if typedValuePattern could find something the config file pattern doesnt, a quote after an =, past any spaces
// or after a : a literal opened by more than one plain quote, escaped, prefixed or repeated, so a plain YAML or JSON value costs nothing
func quotedAssigned(s string) bool {
	// going through each = and :
	for {
		i := strings.IndexAny(s, "=:")
		if i < 0 {
			return false
		}
		assigned := s[i] == '='
		s = s[i+1:]
		// checking the literal after it, past its spaces and a prefix
		v := strings.TrimLeft(s, " \t")
		q := strings.TrimLeft(v, "rRbBuUfF")
		prefix := len(v) - len(q)
		escaped := strings.HasPrefix(q, `\`)
		q = strings.TrimPrefix(q, `\`)
		// checking if a quote follows it, if not its no literal
		if prefix > 2 || q == "" || strings.IndexByte("\"'`", q[0]) < 0 {
			continue
		}
		if assigned || prefix > 0 || escaped || (len(q) > 1 && strings.IndexByte("\"'`", q[1]) >= 0) {
			return true
		}
	}
}

// valuePatterns match values that are credentials whatever theyre called
var valuePatterns = []valuePattern{
	{"a private key", regexp.MustCompile(`-----BEGIN[ A-Z0-9]*PRIVATE KEY(?: BLOCK)?-----|-----BEGIN (?i:OpenVPN Static key V1)-----|PuTTY-User-Key-File-\d+:`), nil},
	// a key is upper case and digits, so a lower-case letter on either side is a boundary too, like prodAKIA…, as the gatekeeper has it, which would block a snapshot holding one it doesnt replace
	{"an AWS access key", regexp.MustCompile(`(?:^|[^0-9A-Z])((?:AKIA|ASIA)[0-9A-Z]{16})(?:[^0-9A-Z]|$)`), nil},
	// its header and payload are as short as the gatekeeper takes them, so a token it refuses is never kept, TestDetectorParity checks every shape against the gatekeeper
	{"a JSON web token", alnumBound(`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{10,}`, false), nil},
	// a URL or DSN password thats a variable, like ${DB_PASSWORD}, is a reference and left alone
	// a password of any length is one, and it can hold a slash, a plus or an equals sign, like base64, the user can be empty, as in redis://:<password>@redis
	// a port before a path or query, like https://git.acme.io:8443/acme/shop.git@v1.2.3, isnt a password (urlPassword)
	// a password can hold an @ too, its the last before a host, which holds none and ends the URL or goes on with a path, query or fragment
	// the slashes can be escaped or encoded, as schemeSlash lists, like https:\/\/u:<password>@git.acme.io\/acme in JSON or https:%2F%2Fu:<password>@git.acme.io in a query
	// a user holding the scheme's own encoded slash, like the app.acme.io%2Fcb&state=a of https:%2F%2Fapp.acme.io%2Fcb&state=a:b@c, runs past the host, so its no user (slashSkips)
	{"a URL with a password", urlPasswordPattern, urlPassword},
	// the same encoded whole, as encodeURIComponent writes it, like https%3A%2F%2Fu%3A<password>%40db.acme.internal, the password judged decoded (percentPassword)
	{"a URL with a password", percentPasswordPattern, percentPassword},
	// the same encoded twice, as a URL inside an encoded URL's query has it, the password judged decoded twice (twicePassword)
	{"a URL with a password", twicePasswordPattern, twicePassword},
	// a URL whose userinfo alone is encoded, like https://admin%3A<password>%40db.acme.io or amqp://shop%3A<password>@cache, the password judged decoded (percentPassword)
	{"a URL with a password", userinfoPasswordPattern, percentPassword},
	// a URL encoded in part, each of its scheme's colon, two slashes, userinfo's colon and @ plain or encoded, like https%3A//admin:<password>@db or https://admin:<password>%40db (percentPassword)
	{"a URL with a password", partPasswordPattern, partPassword},
	// a user that is itself a token, like Azure DevOps' https://<PAT>@dev.azure.com/acme/shop/_git/shop, with or without a password after it (tokenUser)
	// an Azure Blob URL's userinfo is its container's name, like the shop-data of abfss://shop-data at acme.dfs.core.windows.net, not a user (urlTokenUser)
	{"a URL with a token as its user", urlTokenUserPattern, urlTokenUser},
	// the same in git's scp form, <token>@github.com:acme/shop.git, a host with a dot then a colon, so an image digest like shop@sha256: isnt one
	// it starts the value or follows a space, a quote, =, a comma, a bracket, <, ;, | or a backtick, like repo=<token>@host:path or x;<token>@host:path
	{"a URL with a token as its user", scpTokenUserPattern, last(tokenUser)},
	// a URL whose userinfo holds a quote anywhere, like a shell's 'postgres://app:<password>'"'"'<password>@db or a " or backtick in a password, replaced scheme to host (quotedURL)
	{"a URL with a password", quotedURLPattern, quotedURL},
	{"a DSN with a password", regexp.MustCompile(`\b[A-Za-z0-9_.-]+:([^\s@/:]+)@(?:tcp|unix|udp)\(`), last(notReference)},
	{"a connection string with a password", regexp.MustCompile(`(?i)(?:^|[;\s"'])(?:password|pwd)\s*=\s*([^;\s"']{3,})`), last(plausibleAssigned)},
	{"a .pgpass line", regexp.MustCompile(`(?m)^[^:\s#]+:(?:\d+|\*):[^:\s]+:[^:\s]+:([^:\s]{3,})$`), last(plausibleValue)},
	{"an Azure SAS signature", regexp.MustCompile(`[?&;]sig=[A-Za-z0-9%+/=]{20,}`), nil},
	{"an Azure shared access key", regexp.MustCompile(`(?i)SharedAccessKey=[A-Za-z0-9+/]{40,}={0,2}`), nil},
	{"an Azure storage account key", regexp.MustCompile(`AccountKey=[A-Za-z0-9+/]{86}==`), nil},
	{"an Azure AD client secret", regexp.MustCompile(`(?:^|[^A-Za-z0-9_~.])[A-Za-z0-9_~.]{3}\dQ~[A-Za-z0-9_~.-]{31,34}`), nil},
	{"a bearer token", regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._~+/-]{16,}=*)`), last(mixedToken)},
	{"a basic auth credential", regexp.MustCompile(`(?i)\bbasic\s+([A-Za-z0-9+/]{6,}={0,2})`), last(userPassword)},
	{"a registry auth", regexp.MustCompile(`"auth"\s*:\s*"([A-Za-z0-9+/]{6,}={0,2})"`), last(userPassword)},
	{"a password hash", regexp.MustCompile(`\$(?:2[abxy]?|apr1|1|5|6|y|7|argon2(?:id|i|d)|scrypt|pbkdf2[-_a-z0-9]*)\$[./A-Za-z0-9$=,+-]{16,}`), nil},
	// a token in a repo or chart URL's query, like GitLab's ?private_token= or the session token of an S3 presigned URL, a parameter like ?ref=main isnt one
	{"a credential in a URL query", regexp.MustCompile(`(?i)[?&](?:access_token|private_token|job_token|oauth_token|refresh_token|x-amz-security-token|token|api_key|apikey|password|client_secret|secret|auth)=([^&\s#"']{8,})`), last(notReference)},
	// the signature of an S3 or Google Cloud Storage presigned URL, or a CloudFront signed URL, which grants access to whoever holds the URL
	{"a signed URL signature", regexp.MustCompile(`(?i)[?&](?:x-amz-signature|x-goog-signature|signature)=([^&\s#"']{16,})`), last(notReference)},
	{"a GitHub token", alnumBound(`gh[pousr]_[A-Za-z0-9]{36,}`, true), nil},
	{"a GitHub fine-grained token", alnumBound(`github_pat_[A-Za-z0-9_]{50,}`, false), nil},
	{"a GitLab token", alnumBound(`gl(?:pat|dt|rt|ptt|soat|ft|imt|oas|cbt)-[A-Za-z0-9_-]{20,}`, false), nil},
	{"a Slack token", alnumBound(`xox[abeoprs]-[A-Za-z0-9-]{10,}|xapp-\d-[A-Z0-9]+-\d+-[a-z0-9]+`, false), nil},
	// a slash before each part can be escaped, as JSON text writes it, like https:\/\/hooks.slack.com\/services\/T…\/B…\/<token>, and the host can be in any case and end in a dot
	{"a Slack webhook URL", regexp.MustCompile(`https:\\?/\\?/(?i:hooks\.slack\.com)\.?\\?/(?:services|workflows|triggers)\\?/T[A-Z0-9]+\\?/[A-Za-z0-9]+\\?/[A-Za-z0-9]{20,}`), nil},
	// the same without its scheme, like curl -X POST hooks.slack.com/services/T…/B…/<token>, with nothing like a letter or dot before it, so its not part of a longer host
	// a slash can be before it, a proxy can take the webhook's URL in its path, like https://proxy.shop.example/forward/hooks.slack.com/services/T…/B…/<token>
	{"a Slack webhook URL", regexp.MustCompile(`(?:^|[^A-Za-z0-9._-])((?i:hooks\.slack\.com)\.?\\?/(?:services|workflows|triggers)\\?/T[A-Z0-9]+\\?/[A-Za-z0-9]+\\?/[A-Za-z0-9]{20,})`), nil},
	// a webhook URL on a hooks or webhooks host, like https://hooks.shop.example:8443/<token>, holds its token in the path, whoever has the URL can post to it
	// its first group is the host and its second the path, each part of the path is judged by hookToken, a cluster's own .svc host is an admission webhook and never holds one (hookPath)
	// a slash can be escaped, as JSON text writes it, and the path can hold a comma, like notify,<token>, so a list of URLs split by commas is one match whose path holds the next URL
	{"a webhook URL token", regexp.MustCompile(`(?i)\bhttps?:\\?/\\?/(?:[^\s/@?#]+@)?((?:[a-z0-9-]+\.)*webhooks?(?:-[a-z0-9]+)*\.[a-z0-9.-]+|(?:[a-z0-9-]+\.)*hooks?(?:-[a-z0-9]+)*\.[a-z0-9.-]+)(?::\d{1,5})?(\\?/[^\s?#"'<>\[\]]*)`), nil},
	// a webhook URL without its scheme, like curl -X POST hook.eu1.make.com/<token>, is taken only on the hosts known to give webhooks, so a host named in text isnt judged
	// it needs a path after the host, and nothing like a letter, dot or slash before it, so its not the end of a longer host
	// a slash can be before it when its a proxy's path holding the URL, like forward/ or forward\/, not the scheme's, that URL is the one above
	{"a webhook URL token", regexp.MustCompile(`(?i)(?:^|[^a-z0-9._/-]|(?:^|[^:/\\])\\?/)(` + makeHosts + `|hooks\.slack\.com)\.?(?::\d{1,5})?(\\?/[^\s?#"'<>\[\]]*)`), nil},
	// a URL on any host whose path holds a token, like https://discord.com/api/webhooks/<id>/<token> or https://api.telegram.org/bot<id>:<token>/sendMessage, whoever has the URL can use it
	// its first group is the host and its second the path, the path is judged part by part (urlPathToken), a webhook host is judged by the patterns above first
	{"a token in a URL's path", regexp.MustCompile(`(?i)\bhttps?:\\?/\\?/(?:[^\s/@?#]+@)?([a-z0-9.-]+)(?::\d{1,5})?(\\?/[^\s?#"'<>\[\]]*)`), nil},
	{"a Google API key", alnumBound(`AIza[0-9A-Za-z_-]{35}`, false), nil},
	{"a Google OAuth client secret", alnumBound(`GOCSPX-[A-Za-z0-9_-]{28}`, false), nil},
	// cloud tokens known by their own prefix, so error text, which gives no name to go on, is caught too
	{"a Google OAuth access token", alnumBound(`ya29\.[A-Za-z0-9_-]{50,}`, false), nil},
	{"a Google OAuth refresh token", alnumBound(`1//0[A-Za-z0-9_-]{40,}`, false), nil},
	{"an AWS session token", alnumBound(`(?:IQoJb3JpZ2lu|FwoGZXIvYXdz)[A-Za-z0-9+/=]{100,}`, false), nil},
	{"an EKS token", alnumBound(`k8s-aws-v1\.[A-Za-z0-9_-]{60,}`, false), nil},
	// as short as the gatekeeper takes it, as the JSON web token above
	{"a Stripe key", alnumBound(`[rs]k_(?:live|test)_[0-9A-Za-z]{20,}`, false), nil},
	{"an npm token", alnumBound(`npm_[A-Za-z0-9]{36}`, true), nil},
	{"a PyPI token", alnumBound(`pypi-AgEIcHlwaS5vcmc[A-Za-z0-9_-]{50,}`, false), nil},
	{"a Docker Hub token", alnumBound(`dckr_pat_[A-Za-z0-9_-]{27,}`, false), nil},
	{"a SendGrid API key", alnumBound(`SG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}`, false), nil},
	{"an Anthropic API key", alnumBound(`sk-ant-(?:api|admin)\d{2}-[A-Za-z0-9_-]{32,}`, false), nil},
	{"an OpenAI API key", alnumBound(`sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{40,}|sk-[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20}`, false), nil},
	{"a Hugging Face token", alnumBound(`hf_[A-Za-z]{34,}`, false), nil},
	{"a HashiCorp Vault token", alnumBound(`hv[sbr]\.[A-Za-z0-9_-]{24,}`, false), nil},
	// it starts with 14 random characters, not a fixed prefix, so it keeps \b, after an _ they could be the end of a longer word
	{"a Terraform Cloud token", regexp.MustCompile(`\b[A-Za-z0-9]{14}\.atlasv1\.[A-Za-z0-9_=-]{60,}`), nil},
	{"a DigitalOcean token", alnumBound(`do[por]_v1_[a-f0-9]{64}`, false), nil},
	{"a Shopify token", alnumBound(`shp(?:at|ca|pa|ss)_[a-fA-F0-9]{32}`, false), nil},
	{"a Doppler token", alnumBound(`dp\.(?:pt|st|sa|ct|scim|audit)\.[A-Za-z0-9]{40,}`, false), nil},
	{"a Grafana token", alnumBound(`glc_[A-Za-z0-9+/]{32,}={0,2}|glsa_[A-Za-z0-9]{32}_[A-Fa-f0-9]{8}`, false), nil},
	{"a Linear API key", alnumBound(`lin_api_[A-Za-z0-9]{40}`, false), nil},
	{"an Atlassian API token", alnumBound(`ATATT3[A-Za-z0-9_=-]{180,}`, false), nil},
	{"a Postman API key", alnumBound(`PMAK-[a-f0-9]{24}-[a-f0-9]{34}`, false), nil},
	{"a New Relic key", alnumBound(`NRAK-[A-Z0-9]{27}`, false), nil},
	{"a Sentry token", alnumBound(`sntr[ysu]_[A-Za-z0-9_=+/-]{40,}`, false), nil},
	// it starts with digits, not a fixed prefix, so it keeps \b, after an _ they could be the end of a longer ID
	{"a Telegram bot token", regexp.MustCompile(`\b\d{8,10}:AA[A-Za-z0-9_-]{32,33}\b`), nil},
	{"a Square token", alnumBound(`(?:EAAA|sq0atp-|sq0csp-)[A-Za-z0-9_-]{22,60}`, false), nil},
	{"a Mailchimp API key", alnumBound(`[0-9a-f]{32}-us\d{1,2}`, true), nil},
	{"a Mailgun API key", alnumBound(`key-[0-9a-f]{32}`, true), nil},
	{"a Twilio API key", alnumBound(`SK[0-9a-fA-F]{32}`, true), nil},
	{"a Databricks token", alnumBound(`dapi[a-f0-9]{32}(?:-\d)?`, true), nil},
	{"an Alibaba Cloud access key", alnumBound(`LTAI[A-Za-z0-9]{20}`, true), nil},
	// an org API token the SetDrift platform issues, matching its own scan, a 44th token character means its some other value
	// it keeps \b, as the gatekeeper and the platform's scan do, so one after an _, like shop_ then a token, isnt one
	{"a SetDrift API token", regexp.MustCompile(`\b(sdt_[A-Za-z0-9_-]{43})(?:$|[^A-Za-z0-9_-])`), nil},
	{"an age secret key", regexp.MustCompile(`AGE-SECRET-KEY-1[QPZRY9X8GF2TVDW0S3JN54KHCE6MUA7L]{58}`), nil},
	// it starts with 6 random characters, not a fixed prefix, so it keeps \b, after an _ they could be the end of a longer word
	{"a Kubernetes bootstrap token", regexp.MustCompile(`\b[a-z0-9]{6}\.([a-z0-9]{16})\b`), last(mixedToken)},
	{"a password in a config file", regexp.MustCompile(`(?im)^[ \t]*(?:requirepass|masterauth|bindpw|rootpw)[ \t]+["']?([^\s"']{4,})`), last(plausibleAssigned)},
	// a MySQL or MariaDB client given its password joined to -p, like mysql -uroot -p<password> shop in a shell command, not one read from a variable
	{"a password after a MySQL client's -p", regexp.MustCompile(`(?:^|[\s;&|(\x60'"])(?:mysql|mysqldump|mysqladmin|mysqlimport|mariadb|mariadb-dump|mariadb-admin)(?:\s+[^\s;&|]+)*?\s-p([^\s;&|'"\x60]{4,})`), last(mysqlPassword)},
	{"an Adobe client secret", alnumBound(`p8e-[A-Za-z0-9]{32}`, true), nil},
	{"a Cloudflare origin CA key", alnumBound(`v1\.0-[a-f0-9]{24}-[a-f0-9]{146}`, true), nil},
	{"a PlanetScale token", alnumBound(`pscale_(?:pw|tkn|oauth)_[A-Za-z0-9_=.-]{32,64}`, false), nil},
	// curl given its user and password, or an Authorization header with no scheme word before the credential
	{"a password on a curl command", regexp.MustCompile(`\bcurl\b[^\n]*?[ \t](?:-u|--user)[ \t=]+["']?[^\s:"']+:([^\s"']{4,})`), last(scriptPassword)},
	{"a credential in a curl header", regexp.MustCompile(`\bcurl\b[^\n]*?Authorization:[ \t]*([A-Za-z0-9._~+/=-]{16,})["']`), last(plausibleAssigned)},
	{"a password after a --password flag", regexp.MustCompile(`(?m)^[ \t]*(?:mysql|mysqldump|mysqladmin|mysqlimport|mariadb|mariadb-dump|mariadb-admin)\b[^\n;&|]*?[ \t]--password[ \t]+([^\s;&|'"-][^\s;&|'"]{3,})`), last(scriptPassword)},
	// a name and its value on two lines of YAML, like a container's env list in a config file
	{"a password in a name and value pair", regexp.MustCompile(`\bname:[ \t]*["']?([A-Za-z0-9_.-]+)["']?[ \t]*\r?\n[ \t]*value:[ \t]*["']?([^\s"']{4,})`), checkNamed},
	// the same in JSON, in either order
	{"a password in a name and value pair", regexp.MustCompile(`"(?:name|key)"[ \t]*:[ \t]*"([A-Za-z0-9_.-]+)"[ \t]*,[ \t]*"(?:value|default)"[ \t]*:[ \t]*"([^"\\\n]{4,})"`), checkNamed},
	{"a password in a value and name pair", regexp.MustCompile(`("(?:value|default)"[ \t]*:[ \t]*"[^"\\\n]{4,}"[ \t]*,[ \t]*"(?:name|key)"[ \t]*:[ \t]*"[A-Za-z0-9_.-]+")`), checkReversed},
	// a YAML block scalar under a secret-like name, its one word on the next line
	{"a password in a block of text", regexp.MustCompile(`(?m)^[ \t]*([A-Za-z0-9_.-]+):[ \t]*[|>][-+]?[ \t]*\r?\n[ \t]+([^\s]{4,})[ \t]*\r?$`), checkNamed},
	// the default a program falls back to when an env var is unset
	{"a password as an env default", regexp.MustCompile(`(?:environ\.get|getenv)\([ \t]*["']([A-Za-z0-9_]+)["'][ \t]*,[ \t]*["']([^"'\n]{4,})["']`), checkNamed},
	// database addresses written without a scheme, and Oracle's user/password@host
	{"a password in a database address", regexp.MustCompile(`^[A-Za-z0-9_.-]+:([^\s:/@]{4,})@(?:[A-Za-z0-9-]+\.)+[A-Za-z0-9-]+:\d{2,5}(?:/\S*)?$`), last(scriptPassword)},
	{"a password in an Oracle JDBC URL", regexp.MustCompile(`(?i)jdbc:oracle:[a-z]+:[A-Za-z0-9_$#]+/([^\s@/]{4,})@`), last(scriptPassword)},
	{"a password in a .netrc file", regexp.MustCompile(`(?i)\blogin\s+\S+\s+password\s+(\S{4,})`), last(plausibleAssigned)},
	{"a password in an XML file", regexp.MustCompile(`(?i)<[A-Za-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|secret[_-]?key|client[_-]?secret)>\s*([^<\s]{4,})\s*</`), last(plausibleAssigned)},
	// a quoted password given to a name, like def login(password: str = "x"), const password: string = "x", Go's var password string = "x" or password = b"x"
	// a type, a prefix or a triple quote hides the value from the pattern below, so only a quoted value is one, its before that pattern so the value is whats replaced, not the type
	{"a password in a config file", typedValuePattern, assignedValue},
	// a password assigned in a config file held in a ConfigMap, not one read from a variable ($VAR, ${VAR}, {{ .x }})
	// a word after a colon isnt a name, the :secret: in an ARN like arn:aws:secretsmanager:...:secret:shop-db is part of a pointer
	// the assignment can be = or :, or a Makefile's ?=, :=, += or .=, or => as in a Logstash pipeline
	// its first group is the whole name the word ends, like initial-cluster-token, so a name known to hold no secret can be ruled out
	// a declaration before it, local, let, var or const, is its own group, so a lookup like parts[2] can be read as code
	{"a password in a config file", regexp.MustCompile(`(?i)(?:^|[^:])((?:local|let|var|const)\s+)?([A-Za-z0-9_-]*?(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key))["']?\s*(?:[?:+.]?=>?|:)\s*["'\x60]?([^\s"'\x60,;]{4,})`), assignedValue},
	// the same names with a space before the value, not = or :, like token <value>, --password <value> or export API_TOKEN <value> in a shell line, a log or a config file
	// a word after a space is as often prose or a name, like token expired, secret shop-db-7f9c2 or --password $DB_PASSWORD, so only a value shaped like a password is one (afterSpace)
	{"a password in a config file", regexp.MustCompile(`(?i)(?:^|[^:A-Za-z0-9_-])([A-Za-z0-9_-]*?(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key))["']?[ \t]+["'\x60]?([^\s"'\x60,;]{8,})`), afterSpace},
}

// alnumBound takes the pattern of a token that starts with a fixed prefix, and gives back one that finds it with no letter or digit just before it, or after it too when trail is true
// thats \b but with an _ as a boundary, so a token joined to other text by one, like prod_ before an AWS access key, is still found, as label.go judges a name by its parts
// the token is the pattern's group, so the character on either side, matched as the boundary, isnt part of the span replaced
// a token whose characters can hold an _, like a Google API key, is still found after one, its prefix is where it starts, but trail is false for it, an _ after it could be its own
// a token without a fixed prefix, like a Telegram bot token's digits, keeps \b, the _ before it could be part of a longer run of the same characters
func alnumBound(token string, trail bool) *regexp.Regexp {
	end := ""
	// checking if the token cant be followed by a letter or digit, as a \b after it said
	if trail {
		end = `(?:[^0-9A-Za-z]|$)`
	}
	return regexp.MustCompile(`(?:^|[^0-9A-Za-z])(` + token + `)` + end)
}

// patternSet is a list of value patterns and how to find the credential inside a match, the current one or the narrow one, the webhook patterns as they were before they judged more shapes
// scrub replaces what the narrow one finds first, so nothing it replaced is kept now that the current one finds the credential more exactly
type patternSet struct {
	// the patterns, tried in order
	patterns []valuePattern
	// for a kind of credential, how to find it inside its pattern's last group, as locators explains
	locators map[string]func(m []string) (start, end int, ok bool)
	// current is true for the current set, whose patterns with a locator search every match and replace from the credential to the end of its URL's path
	current bool
	// gates are, for each pattern, what mayMatch checks for its kind, looked up once
	gates []kindGate
}

// newPatternSet makes a set of patterns, looking up each pattern's gate, invoking gateFor, its defined below
func newPatternSet(patterns []valuePattern, locators map[string]func(m []string) (start, end int, ok bool), current bool) *patternSet {
	ps := &patternSet{patterns: patterns, locators: locators, current: current, gates: make([]kindGate, len(patterns))}
	// going through the patterns, looking up each one's gate
	for i, p := range patterns {
		ps.gates[i] = gateFor(p.what)
		// checking if the pattern has its own precheck, if so it takes the kind's place, its defined below
		if pre := patternPrechecks[p.re]; pre != nil {
			ps.gates[i].pre = pre
			// typedValuePattern finds only what follows a secret word, so its kind's keywords come first
			ps.gates[i].keywordsToo = p.re == typedValuePattern
		}
	}
	return ps
}

var (
	// currentSet is the patterns valuePatterns lists
	currentSet = newPatternSet(valuePatterns, locators, true)
	// narrowSet is the same but for the webhook patterns, which are as they were before, in narrowPatterns
	narrowSet = newPatternSet(narrowValuePatterns(), narrowLocators, false)
)

// matchValue takes a value and gives back what kind of credential it unmistakably is, from valuePatterns, or the narrow webhook patterns, or empty when its none
func matchValue(v string) string {
	lower := strings.ToLower(v)
	// invoking presentKeywords to find which keywords the value holds, in one pass, its defined below
	present := presentKeywords(lower)
	// invoking matchSpanIn to find the first credential by the current patterns, then, for a value that could hold a webhook URL, by the narrow ones, its defined below
	if why, _, _ := matchSpanIn(currentSet, v, lower, present); why != "" || !strings.Contains(lower, "hook") {
		return why
	}
	// the current patterns found none, so the narrow ones they share find none either and only the narrow webhook patterns are run
	why, _, _ := matchSpanFrom(narrowSet, v, lower, present, true)
	return why
}

// valueSpan is matchValue giving back too where the credential is, the start and end of the credential itself, as matchSpan finds it
func valueSpan(v string) (why string, start, end int) {
	lower := strings.ToLower(v)
	present := presentKeywords(lower)
	if why, start, end = matchSpanIn(currentSet, v, lower, present); why != "" || !strings.Contains(lower, "hook") {
		return why, start, end
	}
	return matchSpanFrom(narrowSet, v, lower, present, true)
}

// sharedPatterns tells, for each place in the patterns, if the current and narrow sets have the same pattern there, judged the same way, every place but the webhook patterns
// a value one set found nothing in at those places has nothing the other set would find there, so its judged there only once
var sharedPatterns = func() []bool {
	out := make([]bool, len(currentSet.patterns))
	// going through the places, comparing the two sets' patterns
	for i, p := range currentSet.patterns {
		n := narrowSet.patterns[i]
		out[i] = p.what == n.what && p.re == n.re && currentSet.locators[p.what] == nil && narrowSet.locators[n.what] == nil
	}
	return out
}()

// matchValueIn takes a set of patterns and a value and gives back what kind of credential it unmistakably is by them, or empty when its none
// a nil set is both, as matchValue judges
func matchValueIn(ps *patternSet, v string) string {
	// checking if its both sets
	if ps == nil {
		return matchValue(v)
	}
	why, _, _ := matchSpan(ps, v)
	return why
}

// matchSpan takes a set of patterns and a value and gives back what kind of credential it unmistakably holds by them and where, the start and end of the credential itself
// thats the pattern's last group, like the password in a URL, or the whole match when it has none, and why is empty when theres none
// a placeholder put in place of an earlier one isnt a credential, so the same value can be searched again after a replacement
func matchSpan(ps *patternSet, v string) (why string, start, end int) {
	lower := strings.ToLower(v)
	// invoking presentKeywords to find which keywords the value holds, in one pass, its defined below
	return matchSpanIn(ps, v, lower, presentKeywords(lower))
}

// matchSpanIn is matchSpan given the value in lower case and the keywords it holds
func matchSpanIn(ps *patternSet, v, lower string, present []bool) (why string, start, end int) {
	return matchSpanFrom(ps, v, lower, present, false)
}

// matchSpanFrom is matchSpanIn, skipping the patterns both sets share when skipShared is true, for a value already known to hold nothing they find
// the example credentials are no shape, invoking withoutExamples, its defined in examples.go
func matchSpanFrom(ps *patternSet, v, lower string, present []bool, skipShared bool) (why string, start, end int) {
	v, lower = withoutExamples(v, lower)
	var buf []string
	// trying each pattern in order, the first match names the value
	for i, p := range ps.patterns {
		// checking if its a shared pattern thats known to find nothing
		if skipShared && sharedPatterns[i] {
			continue
		}
		// invoking mayMatch to skip a pattern whose keywords arent in the value, its defined below
		if !ps.gates[i].mayMatch(lower, present) {
			continue
		}
		locate := ps.locators[p.what]
		// checking if its a current pattern with a locator, if so every match is searched, from where the last ended, its defined below
		if ps.current && locate != nil {
			if st, en, ok := locateEach(p, locate, v); ok {
				return p.what, st, en
			}
			continue
		}
		// going through the first 32 matches, or every match for a URL's pattern, the first that passes the check names the value
		// invoking eachMatch, its defined below
		found := false
		// code is where the first match read as code is, seen how many matches were checked
		var code []int
		seen, isCode := 0, codeAt[p.re]
		eachMatch(p, v, matchLimit(p), func(ix []int) bool {
			seen++
			m := groupsInto(buf, v, ix)
			buf = m
			last := len(m) - 1
			// checking if the credential part is the placeholder, or the match doesnt pass the check, if so its not a credential
			if m[last] == Placeholder || (p.check != nil && !p.check(m)) {
				return true
			}
			// checking if its code by the text around it, if so the search goes on
			if isCode != nil && isCode(v, ix) {
				if code == nil {
					code = ix[2*last : 2*last+2]
				}
				return true
			}
			// checking if the pattern finds the credential inside its last group, like one part of a URL's path, if so thats the span
			if locate != nil {
				st, en, ok := locate(m)
				if !ok {
					return true
				}
				start, end = ix[2*last]+st, ix[2*last]+en
			} else {
				start, end = ix[2*last], ix[2*last+1]
			}
			// checking if its the pattern of a URL whose userinfo alone is encoded, if so invoking userinfoSpanEnd for where its replacement ends, its defined below
			if p.re == userinfoPasswordPattern {
				end = userinfoSpanEnd(v, start, end)
			}
			found = true
			return false
		})
		if found {
			return p.what, start, end
		}
		// checking if matches read as code used up the limit, if so a credential could be past it, so the first of them is reported
		if code != nil && seen == matchLimit(p) {
			return p.what, code[0], code[1]
		}
	}
	return "", 0, 0
}

// everyMatch are the URL patterns whose every match is checked, as the gatekeeper checks them, so a URL with a password after more than 32 with a reference, like ${PW}, is still found
// each is searched once whatever its number of matches, one with matches to pass over one match at a time from where the last ended, so none of those can start with ^
var everyMatch = map[*regexp.Regexp]bool{
	urlPasswordPattern:      true,
	urlTokenUserPattern:     true,
	scpTokenUserPattern:     true,
	percentPasswordPattern:  true,
	twicePasswordPattern:    true,
	userinfoPasswordPattern: true,
	quotedURLPattern:        true,
	partPasswordPattern:     true,
}

// matchLimit takes a pattern and gives back how many of its matches are checked, every one, as -1, for a pattern in everyMatch, else 32
func matchLimit(p valuePattern) int {
	if everyMatch[p.re] {
		return -1
	}
	return 32
}

// eachMatch takes a pattern, a value, a number and a function, and gives the function the pattern's first n matches in the value, or every match when n is negative, as FindAllStringSubmatchIndex finds them, until it gives back false
// a URL's match that runs past its host, as slashSkips tells, isnt one, and the search goes on from where its user starts, so a URL inside it is still found
// like the next= of https:%2F%2Fa.io%2Fcb&next=https:%2F%2Fu:<password>@git.acme.io
// a URL's match its check fails that holds what starts another URL, a colon then a slash, is searched again from its user too, like the redis URL after https://git.acme.io:8443/acme/shop.git@v1.2.3,
// for an encoded URL's pattern the colon and slash can be encoded too, as encodedScheme finds them, like the second URL of https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3A<password>%40db, whose host the first runs on over
// after maxPassedOver such matches the rest are kept, judged as they are, and so is one longer than maxPassedLen, as the gatekeeper does
func eachMatch(p valuePattern, v string, n int, yield func(ix []int) bool) {
	// checking if its a pattern run only at certain places, if so its finder gives the matches
	if find := finders[p.re]; find != nil {
		find(v, n, yield)
		return
	}
	skip := slashSkips[p.re]
	encoded := false
	// checking if its an encoded URL's pattern, if so none runs past its host, a match is searched again from its user only when its check fails
	if encodedPatterns[p.re] {
		skip = func(v string, ix []int) (int, bool) { return ix[2], false }
		encoded = true
	}
	// checking if its a pattern with no matches to pass over, if so theyre found at once, each search going on where the last ended with what comes before in view
	// so a ^ matches only at the value's start, not where a match ended, like a token after an scp-form address with an account name as its user
	if skip == nil {
		for _, ix := range p.re.FindAllStringSubmatchIndex(v, n) {
			if !yield(ix) {
				return
			}
		}
		return
	}
	var buf []string
	pp := passwordPatterns[p.re]
	passed, count := 0, 0
	// going through the matches, from where the last one ended, or from where the user of one passed over starts
	for off := 0; off <= len(v) && (n < 0 || count < n); {
		ix := p.re.FindStringSubmatchIndex(v[off:])
		// checking if theres no other match
		if ix == nil {
			return
		}
		// moving the match's places to where they are in the value
		for k := range ix {
			if ix[k] >= 0 {
				ix[k] += off
			}
		}
		// checking if its the pattern of a URL whose userinfo alone is encoded, if so its password runs to the last @ before the URL ends, invoking userinfoLastAt, its defined below
		if p.re == userinfoPasswordPattern {
			userinfoLastAt(v, ix)
		}
		pass := passed < maxPassedOver && ix[1]-ix[0] <= maxPassedLen
		if pass {
			restart, past := skip(v, ix)
			// checking if it runs past its host, if so the search goes on from where its user starts
			if past {
				passed++
				off = restart
				continue
			}
			// checking if its check fails and it holds what starts another URL, if so the search goes on from its user too
			buf = groupsInto(buf, v, ix)
			if (buf[len(buf)-1] == Placeholder || (p.check != nil && !p.check(buf))) && (nextScheme(v, restart, ix[1]) || encoded && encodedScheme(v[restart:ix[1]])) {
				passed++
				off = restart
				continue
			}
		}
		count++
		if !yield(ix) {
			return
		}
		switch {
		// checking if its a password's pattern judged as it is, after maxPassedOver passed over or longer than maxPassedLen, if so the search goes on from a URL inside it, invoking resumeAt, its defined below
		case !pass && pp != nil:
			off = resumeAt(pp, v, ix)
		// checking if its an encoded URL's pattern, if so the search goes on from the % its host ends at when it ends at one, invoking nextFrom, its defined below
		case encoded:
			off = nextFrom(v, ix[0], ix[1])
		default:
			// moving past the match, and past one more byte for an empty one
			off = max(ix[1], ix[0]+1)
		}
	}
}

// strayTail matches a host's end at a %, an escape plain or with its % encoded, or a % that starts no escape, with what the end takes after it, at the end of a match
// like the %2F of db%2Fs3%3A%2F%2F or the %Fs of db%Fs3%3A%2F%2F, each taking what starts the next URL's scheme
var strayTail = regexp.MustCompile(`(?:%25|%)(?:[0-9a-fA-F]{2}|[^0-9a-fA-F]|[0-9a-fA-F](?:[^0-9a-fA-F]|$)|$)$`)

// maxStrayTail is the longest a host's end at a % can be, %25, a hex digit and a character of 4 bytes
const maxStrayTail = 8

// nextFrom takes a value and where a match of an encoded URL's pattern starts and ends, and gives back where the search goes on after it
// from the % its host ends at when it ends at one, as the end can take the first letters of the next URL's scheme, else from where it ends, the gatekeeper has it alike
func nextFrom(v string, start, stop int) int {
	from := max(start, stop-maxStrayTail)
	// checking if its host ends at a %, if so the search goes on from it
	if loc := strayTail.FindStringIndex(v[from:stop]); loc != nil {
		return max(from+loc[0], start+1)
	}
	return max(stop, start+1)
}

// passwordPattern is a URL pattern whose last group is a password, with the same pattern anchored at the start and whether its an encoded URL's, whose colon can be encoded too
type passwordPattern struct {
	anchor  *regexp.Regexp
	encoded bool
}

// passwordPatterns are the URL patterns whose last group is a password, each searched again from a URL inside a match judged as it is (resumeAt)
// a URL whose userinfo alone is encoded isnt one, its password holds no slash, so no URL starts inside it
var passwordPatterns = map[*regexp.Regexp]*passwordPattern{
	urlPasswordPattern:     anchored(urlPasswordPattern, false),
	percentPasswordPattern: anchored(percentPasswordPattern, true),
	twicePasswordPattern:   anchored(twicePasswordPattern, true),
	partPasswordPattern:    anchored(partPasswordPattern, true),
}

// anchored takes a URL pattern and whether its an encoded URL's, and gives back its passwordPattern, the anchored copy made once
func anchored(re *regexp.Regexp, encoded bool) *passwordPattern {
	return &passwordPattern{anchor: regexp.MustCompile(`^(?:` + re.String() + `)`), encoded: encoded}
}

// maxResumeTries is how many URLs that start inside a password resumeAt tries, from the last, so a password full of colons costs a bounded number of tries
const maxResumeTries = 32

// maxScheme is the longest scheme the gatekeeper's URL pattern takes after its first letter and colon, 21 bytes, a match inside a longer one starts 21 before the colon there
const maxScheme = 21

// resumeAt takes a URL pattern whose last group is a password, a value and a match of it judged as it is, after maxPassedOver passed over or longer than maxPassedLen,
// and gives back where the search goes on, so a URL that starts inside the match is still found, like the redis URL after a list of 33 like https://git.acme.io:8443/acme/shop.git,
// from the last URL that starts inside the password and makes a match there, else the first that starts inside the host, else the match's end, the gatekeeper has it alike
func resumeAt(p *passwordPattern, v string, ix []int) int {
	start, end, stop := ix[len(ix)-2], ix[len(ix)-1], ix[1]
	// going through the URLs that start inside the password, from the last, checking if one makes a match before the end
	tries := 0
	for c := end - 1; c >= start && tries < maxResumeTries; c-- {
		if !schemeColon(v, c, p.encoded) {
			continue
		}
		tries++
		if at, ok := startsMatch(p, v, start, c, stop); ok {
			return at
		}
	}
	// going through the host, checking if a URL starts in it
	for c := end; c < stop; c++ {
		if schemeColon(v, c, p.encoded) {
			return max(schemeStart(v, end, c), ix[0]+1)
		}
	}
	// checking if its an encoded URL's pattern, if so the search goes on from the % its host ends at when it ends at one
	if p.encoded {
		return nextFrom(v, ix[0], stop)
	}
	return max(stop, ix[0]+1)
}

// schemeColon tells if a scheme's colon is at a place of a value, a colon then a slash in any form schemeSlash takes, or for an encoded URL's pattern a colon then a slash encoded as encodedScheme has them
func schemeColon(v string, c int, encoded bool) bool {
	if v[c] == ':' {
		return oneSlash.MatchString(v[c+1 : min(len(v), c+1+maxSlash)])
	}
	return encoded && v[c] == '%' && encodedSchemeAt.MatchString(v[c:min(len(v), c+10)])
}

// encodedSchemeAt matches what encodedSchemeStart does at the start of a string
var encodedSchemeAt = regexp.MustCompile(`^(?:` + encodedSchemeStart.String() + `)`)

// startsMatch takes a URL pattern whose last group is a password, a value, where the password starts, a scheme's colon inside it and where the judged match ends,
// a match from there can run up to maxPassedLen past that end, like redis://u:@<password>@cache, whose password the judged match ended inside
// and gives back where a match of the URL with that colon starts, and whether one does before that end, from the scheme's first letter, or for a scheme longer than the gatekeeper's 21 before the colon
func startsMatch(p *passwordPattern, v string, from, colon, stop int) (int, bool) {
	i := firstLetter(v, schemeStart(v, from, colon), colon)
	if i < 0 {
		return 0, false
	}
	if p.anchor.MatchString(v[i:min(len(v), stop+maxPassedLen)]) {
		return i, true
	}
	// checking if the scheme is longer than the gatekeeper takes, if so a match starts 21 before the colon, as it does there
	if colon-i <= maxScheme {
		return 0, false
	}
	j := firstLetter(v, colon-maxScheme, colon)
	return j, j >= 0 && p.anchor.MatchString(v[j:min(len(v), stop+maxPassedLen)])
}

// schemeStart takes a value, a place to go back no further than and a scheme's colon, and gives back where the scheme's characters before the colon start
func schemeStart(v string, from, colon int) int {
	i := colon
	for i > from && strings.IndexByte(schemeChars, v[i-1]) >= 0 {
		i--
	}
	return i
}

// schemeChars are the characters a scheme holds
const schemeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+.-"

// firstLetter gives back the place of the first ASCII letter of a value from one place to another, -1 when theres none
func firstLetter(v string, from, to int) int {
	for i := from; i < to; i++ {
		if c := v[i] | 0x20; c >= 'a' && c <= 'z' {
			return i
		}
	}
	return -1
}

// nextScheme tells if a string has, from one place to another, what starts another URL, a colon then a slash in any of the forms schemeSlash takes
// the slash can run on past the end, like the &#x2F; of a match that ends at its #
func nextScheme(s string, from, to int) bool {
	// going through each colon
	for i := strings.IndexByte(s[from:to], ':'); i >= 0; {
		c := from + i + 1
		// checking if a slash follows it
		if oneSlash.MatchString(s[c:min(len(s), c+maxSlash)]) {
			return true
		}
		next := strings.IndexByte(s[c:to], ':')
		// checking if theres another colon
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

// encodedPatterns are the patterns of a URL encoded whole, encoded twice or with its userinfo alone encoded, each one's first group is its user
var encodedPatterns = map[*regexp.Regexp]bool{
	percentPasswordPattern:  true,
	twicePasswordPattern:    true,
	userinfoPasswordPattern: true,
	partPasswordPattern:     true,
}

// encodedScheme tells if a string holds what starts another URL with its colon encoded, once or twice, a colon then a slash plain or encoded, in any case, the gatekeeper has it alike
func encodedScheme(s string) bool {
	return encodedSchemeStart.MatchString(s)
}

// encodedSchemeStart matches an encoded colon then a slash, plain or encoded, or both encoded twice
var encodedSchemeStart = regexp.MustCompile(`(?i)%3a(?:/|%2f)|%253a%252f`)

// oneSlash matches a slash in any of the forms schemeSlash takes at the start of a string
var oneSlash = regexp.MustCompile(`^` + schemeSlash)

// maxSlash is the longest a slash in schemeSlash's forms can be, 7 backslashes then u002f
const maxSlash = 12

// maxPassedOver is how many matches of a URL pattern one value can have passed over, so a value is searched a bounded number of times
const maxPassedOver = 32

// maxPassedLen is the longest match of a URL pattern that can be passed over, an image or a redirect URL is far shorter, a longer one is judged as it is, so each search again is short
const maxPassedLen = 4096

// locateEach takes a pattern, its locator and a value, and gives back where the first credential the locator finds in a match is, searching the matches one at a time from where the last ended
// a list of many webhook URLs that hold no token can be before the one that does, so none is left unsearched, and only one match is held at a time
// a webhook URL holds no space and holds hook, so only the runs between spaces that hold hook, or a character a hook could be written with without case, are searched, each on its own
// the span is from the credential to the end of its URL's path, or to a comma before that, which starts the next item of a list, the slash before the credential is kept
func locateEach(p valuePattern, locate func(m []string) (start, end int, ok bool), v string) (start, end int, ok bool) {
	var buf []string
	// going through the runs between spaces
	for i := 0; i < len(v); {
		// finding where the run starts and ends, invoking spaceByte, its defined below
		for i < len(v) && spaceByte(v[i]) {
			i++
		}
		j := i
		for j < len(v) && !spaceByte(v[j]) {
			j++
		}
		// checking if it could hold a URL the pattern finds, invoking mayHoldHook or the pattern's own check in runChecks, theyre defined below
		may := mayHoldHook
		if c, ok := runChecks[p.what]; ok {
			may = c
		}
		if j > i && may(v[i:j]) {
			// going through the matches in the run, from where the last one ended
			for off := i; off < j; {
				// checking if the pattern can start only at some places, if so the search starts at the next of them, invoking the pattern's own finder in runStarts, theyre defined below
				if next, ok := runStarts[p.what]; ok {
					if off = next(v, off, j); off < 0 {
						break
					}
				}
				ix := p.re.FindStringSubmatchIndex(v[off:j])
				// checking if theres no other match
				if ix == nil {
					break
				}
				// moving the match's places to where they are in the value
				for k := range ix {
					if ix[k] >= 0 {
						ix[k] += off
					}
				}
				off = max(ix[1], ix[0]+1)
				m := groupsInto(buf, v, ix)
				buf = m
				last := len(m) - 1
				// checking if the credential part is the placeholder, or the match doesnt pass the check, if so its not a credential
				if m[last] == Placeholder || (p.check != nil && !p.check(m)) {
					continue
				}
				st, en, found := locate(m)
				// checking if the locator found none in this match
				if !found {
					continue
				}
				// checking if a comma follows the credential in the path, if so the span ends there, if not at the path's end
				if c := strings.IndexByte(m[last][en:], ','); c >= 0 {
					en += c
				} else {
					en = len(m[last])
				}
				return ix[2*last] + st, ix[2*last] + en, true
			}
		}
		i = j
	}
	return 0, 0, false
}

// spaceByte tells if c is a space as a regular expression's \s is, a space, tab, line break, carriage return or form feed
func spaceByte(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

// mayHoldHook tells if a run holds hook in any case, or a character beyond ASCII, which can match a letter of it without case, like a Kelvin sign for k
func mayHoldHook(run string) bool {
	// going through each byte
	for k := 0; k < len(run); k++ {
		c := run[k]
		// checking if its beyond ASCII, or the start of hook
		if c >= 0x80 || ((c == 'h' || c == 'H') && k+4 <= len(run) && strings.EqualFold(run[k:k+4], "hook")) {
			return true
		}
	}
	return false
}

// runChecks are, for a pattern with a locator that isnt a webhook pattern, what a run between spaces must hold to be searched, in place of mayHoldHook
var runChecks = map[string]func(run string) bool{
	"a token in a URL's path": mayHoldURL,
}

// runStarts are, for a pattern with a locator, where in v from from to to the next match can start, -1 when nowhere, so the expression isnt stepped over every byte of a long run
// a match the expression finds from there is the one it finds from from, as none can start before it
var runStarts = map[string]func(v string, from, to int) int{
	"a token in a URL's path": nextURL,
}

// nextURL gives back where the next http in any case is that \b allows before it, from from to to, or -1
// a match of "a token in a URL's path" starts with \bhttp, and no character beyond ASCII matches a letter of http without case
// the search starts at from as if nothing were before it, as the expression does when given v from there, so a place at from is allowed whatever is before it
func nextURL(v string, from, to int) int {
	for k := from; k+4 <= to; k++ {
		// checking if its the start of http, and from, or not after a letter, digit or _, which \b would refuse
		if c := v[k]; (c == 'h' || c == 'H') && strings.EqualFold(v[k:k+4], "http") && (k == from || !wordByte(v[k-1])) {
			return k
		}
	}
	return -1
}

// wordByte tells if c is a character \w matches, a letter, digit or _
func wordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// mayHoldURL tells if a run holds http in any case, or a character beyond ASCII, which can match a letter of it without case
func mayHoldURL(run string) bool {
	// going through each byte
	for k := 0; k < len(run); k++ {
		c := run[k]
		// checking if its beyond ASCII, or the start of http
		if c >= 0x80 || ((c == 'h' || c == 'H') && k+4 <= len(run) && strings.EqualFold(run[k:k+4], "http")) {
			return true
		}
	}
	return false
}

// groupsInto takes a value and a match's places and gives back the match and its groups as strings, empty for a group that took no part
// it puts them in buf when its large enough, so a loop over matches makes the list once
func groupsInto(buf []string, v string, ix []int) []string {
	m := buf[:0]
	// checking if buf is large enough, if not a new list is made
	if cap(buf) < len(ix)/2 {
		m = make([]string, 0, len(ix)/2)
	}
	// collecting each group
	for g := range len(ix) / 2 {
		// checking if this group took part in the match
		if ix[2*g] >= 0 {
			m = append(m, v[ix[2*g]:ix[2*g+1]])
		} else {
			m = append(m, "")
		}
	}
	return m
}

// keywords are, for each kind of credential, the strings in lower case that every match of its pattern holds one of
// a value with none of them cant match, so the pattern isnt run, which keeps a large ConfigMap fast
// a kind missing here is always run, and every keyword must be in every match, or a credential would be missed
var keywords = map[string][]string{
	"a private key":                        {"-----begin", "putty-user-key-file-"},
	"an AWS access key":                    {"akia", "asia"},
	"a JSON web token":                     {"eyj"},
	"an Adobe client secret":               {"p8e-"},
	"a Cloudflare origin CA key":           {"v1.0-"},
	"a PlanetScale token":                  {"pscale_"},
	"a password on a curl command":         {"curl"},
	"a credential in a curl header":        {"curl"},
	"a password after a --password flag":   {"--password"},
	"a password in a name and value pair":  {"value", "default"},
	"a password in a value and name pair":  {"value", "default"},
	"a password in a block of text":        {":"},
	"a password as an env default":         {"environ.get", "getenv"},
	"a password in a database address":     {"@"},
	"a password in an Oracle JDBC URL":     {"jdbc:oracle"},
	"a URL with a token as its user":       {"@"},
	"a DSN with a password":                {"@tcp(", "@unix(", "@udp("},
	"a connection string with a password":  {"password", "pwd"},
	"a .pgpass line":                       {":"},
	"an Azure SAS signature":               {"sig="},
	"an Azure shared access key":           {"sharedaccesskey="},
	"an Azure storage account key":         {"accountkey="},
	"an Azure AD client secret":            {"q~"},
	"a bearer token":                       {"bearer"},
	"a basic auth credential":              {"basic"},
	"a registry auth":                      {`"auth"`},
	"a password hash":                      {"$"},
	"a credential in a URL query":          {"token=", "api_key=", "apikey=", "password=", "secret=", "auth="},
	"a signed URL signature":               {"signature="},
	"a GitHub token":                       {"ghp_", "gho_", "ghu_", "ghs_", "ghr_"},
	"a GitHub fine-grained token":          {"github_pat_"},
	"a GitLab token":                       {"gl"},
	"a Slack token":                        {"xox", "xapp-"},
	"a Slack webhook URL":                  {"hooks.slack.com"},
	"a webhook URL token":                  {"hook"},
	"a token in a URL's path":              {"http"},
	"a password after a MySQL client's -p": {"mysql", "mariadb"},
	"a Google API key":                     {"aiza"},
	"a Google OAuth access token":          {"ya29."},
	"a Google OAuth refresh token":         {"1//0"},
	"an AWS session token":                 {"iqojb3jpz2lu", "fwogzxivyxdz"},
	"an EKS token":                         {"k8s-aws-v1."},
	"a Google OAuth client secret":         {"gocspx-"},
	"a Stripe key":                         {"k_live_", "k_test_"},
	"an npm token":                         {"npm_"},
	"a PyPI token":                         {"pypi-"},
	"a Docker Hub token":                   {"dckr_pat_"},
	"a SendGrid API key":                   {"sg."},
	"an Anthropic API key":                 {"sk-ant-"},
	"an OpenAI API key":                    {"sk-"},
	"a Hugging Face token":                 {"hf_"},
	"a HashiCorp Vault token":              {"hvs.", "hvb.", "hvr."},
	"a Terraform Cloud token":              {".atlasv1."},
	"a DigitalOcean token":                 {"_v1_"},
	"a Shopify token":                      {"shp"},
	"a Doppler token":                      {"dp."},
	"a Grafana token":                      {"glc_", "glsa_"},
	"a Linear API key":                     {"lin_api_"},
	"an Atlassian API token":               {"atatt3"},
	"a Postman API key":                    {"pmak-"},
	"a New Relic key":                      {"nrak-"},
	"a Sentry token":                       {"sntr"},
	"a Telegram bot token":                 {":aa"},
	"a Square token":                       {"eaaa", "sq0atp-", "sq0csp-"},
	"a Mailchimp API key":                  {"-us"},
	"a Mailgun API key":                    {"key-"},
	"a Twilio API key":                     {"sk"},
	"a Databricks token":                   {"dapi"},
	"an Alibaba Cloud access key":          {"ltai"},
	"a SetDrift API token":                 {"sdt_"},
	"an age secret key":                    {"age-secret-key-1"},
	"a password in a .netrc file":          {"login"},
	"a password in an XML file":            {"<"},
	// both config-file patterns share the name, so these cover both, the words of the generic one and requirepass, masterauth, bindpw and rootpw
	"a password in a config file": {"password", "passwd", "pwd", "secret", "token", "apikey", "api_key", "api-key", "accesskey", "access_key", "access-key",
		"privatekey", "private_key", "private-key", "requirepass", "masterauth", "bindpw", "rootpw"},
}

// required are, for a kind of credential, a character every match of its pattern holds and how many times, checked besides its keywords
// a URL with a password holds an @
var required = map[string]struct {
	char  string
	count int
}{
	"a URL with a password":          {"@", 1},
	"a URL with a token as its user": {"@", 1},
}

// prechecks are, for a kind of credential without a keyword, a quick check its pattern could match, run in place of the keywords
var prechecks = map[string]func(string) bool{
	"a URL with a password":        schemeSlashes,
	"a Kubernetes bootstrap token": bootstrapShape,
	"a .pgpass line":               pgpassShape,
}

// schemeSlash matches one of the slashes after a scheme, plain or escaped by up to 7 backslashes, as a URL in JSON escaped up to three times has them, like :// or :\\/\\/,
// or encoded, as a URL inside another URL's query, a JSON string or HTML has them, %2F, \u002f, \x2f, &#x2F; or &#47;, the hex in either case
const schemeSlash = `(?:\\{0,7}/|%2[fF]|\\{1,7}u002[fF]|\\{1,7}x2[fF]|&#[xX]0{0,4}2[fF];|&#0{0,4}47;)`

// twoSlashes matches the two slashes after a scheme at the start of a string, in any of the forms schemeSlash takes
var twoSlashes = regexp.MustCompile(`^` + schemeSlash + `{2}`)

// maxTwoSlashes is the longest two slashes in schemeSlash's forms can be, 7 backslashes then u002f, twice
const maxTwoSlashes = 24

// schemeSlashes tells if a value has a colon then two slashes in any of the forms schemeSlash takes, or the %3A%2F%2F of a URL encoded whole, a URL's pattern can match only then
// its checked at each colon, and only after one followed by what a form starts with, so a value with many colons, like a list of images, is read fast
func schemeSlashes(lower string) bool {
	// checking if its a URL encoded whole, percentPasswordPattern can match only then
	if strings.Contains(lower, "%3a%2f%2f") {
		return true
	}
	// going through each colon
	for i := strings.IndexByte(lower, ':'); i >= 0; {
		rest := lower[i+1:]
		// checking if what follows starts a form, if so twoSlashes judges the bytes the two slashes can take
		if rest != "" && strings.IndexByte(`/\%&`, rest[0]) >= 0 && twoSlashes.MatchString(rest[:min(len(rest), maxTwoSlashes)]) {
			return true
		}
		next := strings.IndexByte(rest, ':')
		// checking if theres another colon
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

// pgpassShape tells if a value has a line .pgpass's pattern could match, host:port:database:user:password
// the pattern takes a whole line, so that line has four colons exactly, no space, tab, carriage return or form feed, and no # before its first colon
// a long JSON line with many colons, like a dashboard's, is read once and never given to the pattern
func pgpassShape(lower string) bool {
	colons, blank := 0, false
	// going through each byte and one past the end, judging each line as it ends
	for i := 0; i <= len(lower); i++ {
		if i == len(lower) || lower[i] == '\n' {
			if colons == 4 && !blank {
				return true
			}
			colons, blank = 0, false
			continue
		}
		switch c := lower[i]; c {
		case ':':
			colons++
		case ' ', '\t', '\r', '\f':
			blank = true
		case '#':
			// checking if its before the line's first colon, the host cant hold one
			if colons == 0 {
				blank = true
			}
		}
	}
	return false
}

// bootstrapShape tells if a value has a dot with 6 lower-case letters or digits before it and 16 after, the shape of a bootstrap token, without a regular expression
func bootstrapShape(lower string) bool {
	// going through each dot
	for i := strings.IndexByte(lower, '.'); i >= 0; {
		// checking if the 6 before and the 16 after are lower-case letters or digits
		if i >= 6 && i+16 < len(lower) && alnumRun(lower[i-6:i]) && alnumRun(lower[i+1:i+17]) {
			return true
		}
		next := strings.IndexByte(lower[i+1:], '.')
		// checking if theres another dot
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

// alnumRun tells if s is all lower-case letters and digits
func alnumRun(s string) bool {
	// checking each byte
	for i := range len(s) {
		if c := s[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// kindGate is what mayMatch checks for a kind of credential, looked up once for each pattern
type kindGate struct {
	// its precheck, which decides when theres one
	pre func(string) bool
	// a character every match holds and how many times, none when count is 0
	char  string
	count int
	// its keywords by their place in allKeywords, and whether it has any
	kws      []int
	keywords bool
	// keywordsToo is true when its precheck runs after its keywords, not in their place
	keywordsToo bool
}

// gateFor gives back the gate of a kind of credential
func gateFor(what string) kindGate {
	g := kindGate{pre: prechecks[what]}
	if r, ok := required[what]; ok {
		g.char, g.count = r.char, r.count
	}
	g.kws, g.keywords = kindKeywords[what]
	return g
}

// mayMatch takes a value in lower case and the keywords it holds, and tells if it holds one of the kind's keywords and the character it needs, or passes its precheck, or the kind has neither
func (g *kindGate) mayMatch(lower string, present []bool) bool {
	// checking if the kind has a precheck, if so it decides
	if g.pre != nil && !g.keywordsToo {
		return g.pre(lower)
	}
	// checking if the kind needs a character the value doesnt hold as many times, if so its pattern cant match
	if g.count > 0 && strings.Count(lower, g.char) < g.count {
		return false
	}
	// checking if the kind has no keywords, if so its pattern always runs
	if !g.keywords {
		return g.pre == nil || g.pre(lower)
	}
	// checking each keyword
	for _, k := range g.kws {
		if present[k] {
			return g.pre == nil || g.pre(lower)
		}
	}
	return false
}

// allKeywords lists every keyword once, and kindKeywords gives each kind its keywords by their place in it
// keywordsByByte lists the places by the keyword's first byte, for presentKeywords
var allKeywords, kindKeywords, keywordsByByte = func() ([]string, map[string][]int, [256][]int) {
	var all []string
	index := map[string]int{}
	kinds := map[string][]int{}
	var byByte [256][]int
	// going through the kinds in a fixed order, each keyword listed once
	for _, what := range slices.Sorted(maps.Keys(keywords)) {
		for _, k := range keywords[what] {
			i, ok := index[k]
			// checking if its new, if so its given the next place
			if !ok {
				i = len(all)
				index[k] = i
				all = append(all, k)
				byByte[k[0]] = append(byByte[k[0]], i)
			}
			kinds[what] = append(kinds[what], i)
		}
	}
	return all, kinds, byByte
}()

// presentKeywords takes a value in lower case and tells, by place in allKeywords, which keywords it holds, in one pass over it
func presentKeywords(lower string) []bool { return presentKeywordsInto(nil, lower) }

// presentKeywordsInto is presentKeywords, putting them in buf when its large enough, so a loop over lines makes the list once
func presentKeywordsInto(buf []bool, lower string) []bool {
	present := buf[:0]
	// checking if buf is large enough, if not a new list is made, if so its cleared
	if cap(buf) < len(allKeywords) {
		present = make([]bool, len(allKeywords))
	} else {
		present = present[:len(allKeywords)]
		clear(present)
	}
	// going through each byte, checking the keywords that start with it
	for i := range len(lower) {
		for _, k := range keywordsByByte[lower[i]] {
			kw := allKeywords[k]
			// checking if the keyword is found already, or its second byte isnt next, before comparing the rest
			if present[k] || (len(kw) > 1 && (i+1 >= len(lower) || lower[i+1] != kw[1])) {
				continue
			}
			// checking if the keyword starts here
			if strings.HasPrefix(lower[i:], kw) {
				present[k] = true
			}
		}
	}
	return present
}

// last takes a check on one string and gives back a check on a match, run on its last group, or the whole match when it has none
func last(check func(string) bool) func([]string) bool {
	return func(m []string) bool { return check(m[len(m)-1]) }
}

// assignedValue tells if a name and value caught in a config file are a secret, a plausible value thats not the name of a Secret, like key-secret=shop-db
// a value ending in a colon on the line after the name is the next line's key, the name opens a block like secret: then name: on the line after
// on the name's own line its a password that ends in a colon, like password: Zq8x<password>:, unless it ends in ): or ]):, the end of a function's signature
// a name known to hold no secret, like etcd's initial-cluster-token, isnt one either (notSecretNames in names.go)
// a lookup like parts[2] is code only after a declaration, local token = parts[2], a password like hunter2[1] isnt
func assignedValue(m []string) bool {
	decl, name, v := m[1], m[2], m[3]
	// whats between the name and the value is the separator and the space around it, the match ends with the value
	before := m[0][:len(m[0])-len(v)]
	sep := before[strings.LastIndex(before, name)+len(name):]
	// a value in quotes is a literal, never code, however it reads
	quoted := sep != "" && strings.IndexByte("\"'`", sep[len(sep)-1]) >= 0
	// checking if its a lookup after a declaration, if so its code, invoking fillIn, its defined in names.go
	if !quoted && decl != "" && lookup.MatchString(v) {
		return false
	}
	// checking if the value ends a function's signature, like SecretStr): or Optional[str]):, with a type's name before it, if so its code, invoking typeShaped, its defined below
	// a password there, like Zq8x<password>): or Zq8x<password>]):, isnt one
	if !quoted && strings.HasSuffix(v, "):") && typeShaped(strings.TrimSuffix(v, "):")) {
		return false
	}
	// checking if the value ends in a colon and a line break comes between the name and it, if so its the next line's key
	if strings.HasSuffix(v, ":") && strings.ContainsAny(sep, "\n\r") {
		return false
	}
	return plausibleAssigned(v) && !fillIn(name, v) && !secretObjectName(name, v) && !notSecretNames[strings.Join(segments(name), " ")]
}

// codeAt are, for a pattern, what tells if a match its check passed is code, by the text around it on its line
var codeAt = map[*regexp.Regexp]func(v string, ix []int) bool{}

// init gives the config file pattern whose name and value are its second and third groups typedParam
func init() {
	// going through the patterns, finding the one assignedValue checks, the last
	codeAt[valuePatterns[len(valuePatterns)-1].re] = typedParam
}

// signatureHead matches a line up to a parameter's name, the function's keyword and name right before the ( that holds it
// only modifiers come before the keyword, so free words, like # def run( or call fn main(, are no signature, and an earlier parameter holds no quote, brace or =
var signatureHead = regexp.MustCompile(`^[ \t]*(?:(?:export|default|async|public|private|protected|static|pub)[ \t]+)*(?:def|function|fn|func)[ \t]+[A-Za-z_$][\w$]*[ \t]*\((?:[^()\r\n{}"'\x60=]*,)?[ \t]*$`)

// typeSeparator matches whats between a parameter's name and its type
var typeSeparator = regexp.MustCompile(`^[ \t]*:[ \t]*$`)

// typeTail matches a parameter's type and what ends the parameter, a default only when its empty, like = None, any other is left to be judged as before
var typeTail = regexp.MustCompile(`^[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)*(?:\[(?:[\w., |]|\[[\w., |]*\])*\])?(?:[ \t]*\|[ \t]*[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)*)*(?:[ \t]*=[ \t]*(?:None|null|undefined|""|''))?[ \t]*[,)]`)

// maxSignature is how far before a name and after it a signature is read, so each match costs the same however long its line
const maxSignature = 512

// typedParam tells if a match of a name and value is a parameter and its type in a function's signature on one line, like def login(password: SecretStr), not a value
func typedParam(v string, ix []int) bool {
	name, nameEnd, value := ix[4], ix[5], ix[6]
	from := max(0, name-maxSignature)
	head := v[from:name]
	start := strings.LastIndexAny(head, "\r\n")
	// checking if the line starts further back than is read, if so its not judged a signature
	if start < 0 && from > 0 {
		return false
	}
	tail := v[value:min(len(v), value+maxSignature)]
	// checking if the line ends in what is read, if so it stops there
	if end := strings.IndexAny(tail, "\r\n"); end >= 0 {
		tail = tail[:end]
	}
	return signatureHead.MatchString(head[start+1:]) && typeSeparator.MatchString(v[nameEnd:value]) && typeTail.MatchString(tail) && typeShaped(tail)
}

// typeNamePart matches one dotted part of a type's name, letters with digits only at the end, like str, u64 or TokenHolder2,
// or words around one bit width or standard's number, like Uint8Array, Base64Str or Ed25519PrivateKey, a password mixes digits all through, like Zq8xW2vLr5Tn9Kp3
var typeNamePart = regexp.MustCompile(`^(?:[A-Za-z_]+\d*|(?:[A-Z][a-z]+|[A-Z]{1,4}|[a-z]{2,})+(?:8|16|32|64|128|256|384|512|448|509|25519)(?:[A-Z][a-z]{2,}|[A-Z]{1,4})*\d*)$`)

// loneLower matches a lower-case letter on its own before a capital, a word in a type's name has two or more
var loneLower = regexp.MustCompile(`(?:^|[^a-z])[a-z][A-Z]`)

// typeShaped takes what starts at a parameter's type and tells if its first name, up to a bracket, union, default or the parameter's end, reads as a type's, every dotted part of it
func typeShaped(s string) bool {
	// cutting the name at what ends it
	if end := strings.IndexAny(s, "[|=, \t)"); end >= 0 {
		s = s[:end]
	}
	// going through the dotted parts, checking each reads as a type's
	for _, part := range strings.Split(s, ".") {
		// checking if this part isnt a type's, or holds a lone lower-case letter before a capital, like the q of ZqWv, as a random password does and a name of words doesnt, if so the name isnt
		if !typeNamePart.MatchString(part) || loneLower.MatchString(part) {
			return false
		}
	}
	return true
}

// afterSpace tells if a name and the value a space after it are a secret, as assignedValue does, and the value is shaped like a password (passwordShape)
func afterSpace(m []string) bool {
	name, v := strings.TrimLeft(m[1], "-"), m[2]
	return passwordShape(v) && plausibleAssigned(v) && !fillIn(name, v) && !notSecretNames[strings.Join(segments(name), " ")]
}

// passwordShape tells if a word of 8 to 128 bytes reads as a password rather than a word, a name, a number or a blob, it holds a letter and a digit or a password symbol, like ! @ # %,
// and isnt an object or host name in lower case, like shop-db-7f9c2 or redis:6379, or a variable's name in upper case, like GITHUB_TOKEN2
// it doesnt start like a sign, a flag, a variable or a template, like =, --stdin, $DB_PASSWORD or {{, and holds no slash, as a path or a Secret's namespace/name does
// prose punctuation, a bracket, a period or a star, isnt a password symbol, so default), Deployments). and *.example.com read as words
func passwordShape(v string) bool {
	if len(v) < 8 || len(v) > 128 || strings.IndexByte("=:<>|&-$({[%*^", v[0]) >= 0 || strings.IndexByte(v, '/') >= 0 {
		return false
	}
	letter, mark, lowerName, upperName := false, false, true, true
	// going through each byte, a byte past ASCII reads as neither
	for i := range len(v) {
		switch c := v[i]; {
		case c >= 'a' && c <= 'z':
			letter, upperName = true, false
		case c >= 'A' && c <= 'Z':
			letter, lowerName = true, false
		case c >= '0' && c <= '9':
			mark = true
		default:
			mark = mark || strings.IndexByte(passwordSymbols, c) >= 0
			lowerName = lowerName && strings.IndexByte("._:@-", c) >= 0
			upperName = upperName && strings.IndexByte("._-", c) >= 0
		}
	}
	return letter && mark && !lowerName && !upperName
}

// passwordSymbols are the symbols that make a word read as a password, the ones password rules ask for, not prose punctuation or a name's joiners
const passwordSymbols = "!@#%^&+~?$"

// quoteRun matches a run of up to six plain ', YAML inside single quotes writes each one twice, so a password holding a run of two has four there and one holding three has six
const quoteRun = `'{1,6}`

// encodedQuoteRun matches the same in a URL encoded whole or with its userinfo alone encoded, each ' plain or %27, like the %27%27 of postgres%3A%2F%2Fapp%3Aq%27%27Z7<password>%40db
const encodedQuoteRun = `(?:'|\x2527){1,6}`

// withQuotes takes the pattern of one character of a URL's user or password, of one a run of ' can sit next to, a run of ' and the repeat, and gives back the pattern of the whole part
// a run can start or end the part, like the ' of app:'Z7<password>@db or of app:Z7<password>'@db, inside it a run needs a neighbor on each side,
// a neighbor is any character the part takes but one that splits fields, a comma, semicolon, colon, bracket, brace, parenthesis, |, +, =, & or a user's @,
// so a quoted list like 'a://u:p','x@y' runs into no password, and a part of quotes alone isnt one
func withQuotes(char, near, run, repeat string) string {
	return `(?:` + run + `)?(?:` + char + `|` + near + `(?:` + run + near + `)+)` + repeat + `(?:` + run + `)?`
}

// userChar and userNear are what withQuotes takes for a URL's user, passwordChar and passwordNear for its password
// a password's run can sit next to an @, like the q'@Z7 of postgres://app:q'@Z7<password>@db, as the gatekeeper finds it
const (
	userChar     = `[^/\s:@\[\]"'<>?#\x60]`
	userNear     = `[^/\s:@\[\]"'<>?#\x60,;(){}|+=&]`
	passwordChar = `[^\s"'<>\x60]`
	passwordNear = `[^\s"'<>\x60,;:\[\](){}|+=&]`
)

// urlPasswordPattern finds scheme://user:password@host, its groups are the scheme's first slash, the user and the password
// the scheme can have up to eight slashes, like https:///admin:<password>@db.acme.internal, a browser skips the extra ones
// the user and the password can hold a run of ' (withQuotes), like postgres://o'brien:q'Z7<password>@db or postgres://app:'Z7<password>@db
var urlPasswordPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*:(` + schemeSlash + `)` + schemeSlash + `{1,7}((?:` + withQuotes(userChar, userNear, quoteRun, "+") + `)?):(` + withQuotes(passwordChar, passwordNear, quoteRun, "+?") + `)@[^\s@/?#"'<>\x60]*(?:[/?#\s"'<>\x60]|$)`)

// scpTokenUserPattern finds git's scp form, user@host:path, its group is the user
var scpTokenUserPattern = regexp.MustCompile(`(?:^|[\s"'=,(\[<;|\x60])([A-Za-z0-9_.~+-]{20,})@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+:`)

// urlTokenUserPattern finds scheme://user@host, with or without a password after the user, its groups are the scheme, the scheme's first slash and the user
var urlTokenUserPattern = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*):(` + schemeSlash + `)` + schemeSlash + `{1,7}([^/\s:@\[\]"'<>?#\x60]+)(?::[^/\s@"'<>\x60]*)?@`)

// the patterns of a URL encoded whole write each escape's % as \x25, so the same URL encoded twice, its escapes written %25, has its pattern made from them (twice)
// a plain % inside brackets stays %, a URL encoded twice holds none

// percentUser matches one character of a URL's user when the URL is encoded whole, as encodeURIComponent writes it, any but a plain or encoded slash, colon, @, ?, # or bracket
// a plain &, + or = or an encoded space, control character, quote, comma, semicolon, equals sign, <, >, | or backtick isnt one either, those are a form's fields or text around a URL,
// like the %20owner of text=Alert%20from%20https%3A%2F%2Fgrafana.acme.io%20owner%3A%20ops%20on%20call or the %22%2C%22email of an encoded JSON object
// so a user never holds the scheme's own %2F, a match runs past no host, and an image like https%3A%2F%2Fghcr.io%2Facme%2Fshop%3Av1%40sha256%3A0123 holds none
// a ' plain or %27 is one as withQuotes has it, encodeURIComponent leaves it plain, like the o'brien of https%3A%2F%2Fo'brien%3A<password>%40cache, a quote around a field isnt
const percentUser = `(?:[^%/\s:@\[\]"'<>?#\x60&+=]|\x25(?:2[14-689abdeABDE]|3[0-9]|4[1-9a-fA-F]|5[0-9ac-fAC-F]|6[1-9a-fA-F]|7[0-9abdeABDE]|[89a-fA-F][0-9a-fA-F]))`

// percentPasswordEscape matches an escape in a URL's password when the URL is encoded whole, any but an encoded space, control character, quote, <, > or backtick
// a % that starts no escape is one, like the % of 100%ZZ, but never the start of one of those escapes, so %22 is never read as a % then 22
const percentPasswordEscape = `\x25(?:2[13-689a-fA-F]|3[0-9abdfABDF]|[45][0-9a-fA-F]|6[1-9a-fA-F]|7[0-9a-eA-E]|[89a-fA-F][0-9a-fA-F])|\x25(?:[^0-9a-fA-F%\s"'<>\x60&]|[0-9a-fA-F][^0-9a-fA-F%\s"'<>\x60&])`

// percentPasswordChar matches one character of a URL's password when the URL is encoded whole, an escape percentPasswordEscape takes, or a plain one but a space, control character, quote, <, >, backtick or &
// a ' plain or %27 is one, as in percentUser, like the s3'cret of https%3A%2F%2Fo'brien%3As3'cret%40cache or the q%27Z7 of postgres%3A%2F%2Fapp%3Aq%27Z7<password>%40db
const percentPasswordChar = `(?:[^%\s"'<>\x60&]|` + percentPasswordEscape + `)`

// percentNearEscape matches an escape a run of ' can sit next to in an encoded URL's user, one of !, $, %, *, -, ., _ or ~ or a byte of a character past ASCII, none splits fields
const percentNearEscape = `\x25(?:2[145aAdDeE]|5[fF]|7[eE]|[89a-fA-F][0-9a-fA-F])`

// percentPasswordNearEscape matches the same in a password, or an encoded slash, ? or #, like the %2F of q%2F%27Z7<password>, as a plain one is in q/'Z7<password>
const percentPasswordNearEscape = `\x25(?:2[13-5aAdDeEfF]|3[fF]|5[fF]|7[eE]|[89a-fA-F][0-9a-fA-F])`

// percentUserNear and percentPasswordNear are what withQuotes takes for a neighbor in an encoded URL's user and password
const (
	percentUserNear     = `(?:[^%/\s:@\[\]"'<>?#\x60&+=,;(){}|]|` + percentNearEscape + `)`
	percentPasswordNear = `(?:[^%\s"'<>\x60&@,;:\[\](){}|+=/?#]|` + percentPasswordNearEscape + `)`
)

// percentHost matches one character of the host after a URL's encoded @, any but a plain or encoded @, slash, ?, # or what ends a password, which end it
// it can be an escape from the start, like the %5B of an IPv6 host or the %C3%A9 of a host with an accent
const percentHost = `(?:[^%\s@/?#"'<>\x60&]|\x25(?:2[14-689a-eA-E]|3[0-9abdABD]|4[1-9a-fA-F]|5[0-9a-fA-F]|6[1-9a-fA-F]|7[0-9a-eA-E]|[89a-fA-F][0-9a-fA-F]))`

// percentHostStart matches the first character of that host, a letter, digit, bracket, $, { or _, plain or encoded, or one past ASCII, as a hostname, an IP or a variable starts
// so what follows an encoded @ inside a password, like the -'0' or )%23 of app%3A-'Z7%40-'0'<password>@db, isnt a host and the password runs on to the next @
const percentHostStart = `(?:[A-Za-z0-9\[$_{]|[^\x00-\x7f]|\x25(?:5[bBfF]|24|7[bB]|[3][0-9]|[46][1-9a-fA-F]|[57][0-9aA]|[89a-fA-F][0-9a-fA-F]))`

// percentHostQuote matches a run of ' plain or %27 that closes a quote around the URL, one followed by what cant go on in a host or password, a space, quote, comma, bracket or the end
// a ' between characters never ends a host, like the ' of %40-'0'<password>@db, a host holds none
const percentHostQuote = `(?:'|\x2527)+(?:[\s"<>\x60,;)\]}&/?#|]|\x25(?:2[029cC]|3[bB]|5[dD]|7[dD])|$)`

// percentHostEnd matches what ends the host, a plain or encoded slash, ? or #, an encoded space, control character, " , < or >, a plain one, an &, a closing quote, or the end of the string
const percentHostEnd = `(?:\x252[fF]|\x253[fF]|\x2523|\x25[01][0-9a-fA-F]|\x252[02]|\x253[cCeE]|\x2560|\x257[fF]|` + strayEnd + `|[/?#&\s"<>\x60]|` + percentHostQuote + `|$)`

// percentWholeHostEnd is what ends the host of a URL encoded whole or twice, as percentHostEnd but a plain ' or %27 always ends it and the host can start with any character it takes
// these keep the wider host they had, a password partly replaced there has its whole value replaced (leftUserinfo in scrub.go)
// a % that starts no escape ends it too, like the %Z of cache,%Zfoo, a plain host holds one, so the password before it is still found (strayEnd)
const percentWholeHostEnd = `(?:\x252[fF]|\x253[fF]|\x2523|\x25[01][0-9a-fA-F]|\x252[027]|\x253[cCeE]|\x2560|\x257[fF]|` + strayEnd + `|[/?#&\s"'<>\x60]|$)`

// strayEnd matches a % that starts no escape, with what follows it, the end of the value, a character thats no hex digit, or one hex digit then one thats none
const strayEnd = `\x25(?:[^0-9a-fA-F]|[0-9a-fA-F](?:[^0-9a-fA-F]|$)|$)`

// percentURL is the pattern of scheme%3A%2F%2Fuser%3Apassword%40host, a URL encoded whole, its groups are the user and the password, an & ends it, encodeURIComponent writes a password's as %26
// the password is the last before a host, which holds no @ and ends the URL or goes on with a path, query, fragment or the next field, the collector and the gatekeeper match it alike
var percentURL = `[a-zA-Z][a-zA-Z0-9+.-]*\x253[aA]\x252[fF]\x252[fF]((?:` + withQuotes(percentUser, percentUserNear, encodedQuoteRun, "+") + `)?)\x253[aA](` + withQuotes(percentPasswordChar, percentPasswordNear, encodedQuoteRun, "+?") + `)\x2540` + percentHost + `+` + percentWholeHostEnd

// percentPasswordPattern finds a URL encoded whole with a password, as percentURL has it
var percentPasswordPattern = regexp.MustCompile(percentURL)

// twicePasswordPattern finds the same encoded twice, like https%253A%252F%252Fu%253A<password>%2540db.acme.io, each escape's % written %25
// its host also ends at an escape encoded once but %25, like the %26 after redis%253A%252F%252F%253A<password>%2540cache inside a query encoded once,
// or at a plain % that starts no escape, like the %Z of x%253A%252F%252Fu%253A<password>%2540cache,%Zfoo
var twicePasswordPattern = regexp.MustCompile(strings.ReplaceAll(strings.TrimSuffix(percentURL, percentWholeHostEnd), `\x25`, `%25`) + `(?:` + strings.ReplaceAll(percentWholeHostEnd, `\x25`, `%25`) + `|%(?:[013-9a-fA-F][0-9a-fA-F]|2[0-46-9a-fA-F])|` + strayEnd + `)`)

// partPasswordPattern finds a URL encoded in part, each of its scheme's colon, two slashes, userinfo's colon and @ plain or encoded, its groups are the user and the password, judged decoded
// a password holds no plain slash, ?, # or @, so a port before a path, like https%3A//git.acme.io:8443/acme/shop.git@v1.2.3, isnt one, the gatekeeper has it alike
// the forms the other patterns take, plain or encoded throughout, it takes too, they come first
var partPasswordPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*(?::|\x253[aA])(?:/|\x252[fF]){2}((?:` + withQuotes(`(?:`+percentUser+`|\x2540)`, percentUserNear, encodedQuoteRun, "+") + `)?)(?::|\x253[aA])(` + withQuotes(`(?:[^%\s"'<>\x60&/?#@]|`+percentPasswordEscape+`)`, percentPasswordNear, encodedQuoteRun, "+?") + `)(?:@|\x2540)` + percentHost + `+` + percentWholeHostEnd)

// partMixed takes a match of a URL encoded in part, its user and its password, and tells if its delimiters are mixed in a way no other URL pattern takes
// a plain colon after the scheme and plain colon and @ in the userinfo are a plain URL's, a plain :// with an encoded colon in the userinfo is one whose userinfo alone is encoded, every one encoded is a URL encoded whole
// so a URL those judge is judged once, as before, the gatekeeper has it alike
func partMixed(whole, user, password string) bool {
	i := 0
	for i < len(whole) && strings.IndexByte(schemeChars, whole[i]) >= 0 {
		i++
	}
	// enc takes a delimiter at a place, plain or encoded, and gives back its length and whether its encoded
	enc := func(k int) (int, bool) {
		if k < len(whole) && whole[k] == '%' {
			return 3, true
		}
		return 1, false
	}
	n, colon := enc(i)
	i += n
	n, first := enc(i)
	i += n
	n, second := enc(i)
	i += n + len(user)
	n, userColon := enc(i)
	_, at := enc(i + n + len(password))
	switch {
	case !colon && !userColon && !at:
		return false
	case !colon && !first && !second && userColon:
		return false
	case colon && first && second && userColon && at:
		return false
	}
	return true
}

// partShape tells if a value in lower case could hold a URL encoded in part, an encoded colon or @ and two slashes, plain or encoded
func partShape(lower string) bool {
	return (strings.Contains(lower, "%3a") || strings.Contains(lower, "%40")) && (strings.Contains(lower, "//") || strings.Contains(lower, "%2f"))
}

// userinfoPasswordPattern finds scheme://user%3Apassword%40host or scheme://user%3Apassword@host, a URL whose userinfo alone is encoded, its groups are the user and the password
// the password holds no plain slash, ?, # or @, so a path after a port, like the 8443/acme/shop.git@v1.2.3 of https://git.acme.io%3A8443/acme/shop.git@v1.2.3, isnt one
// the user can hold an encoded @, like the alice%40acme of https://alice%40acme%3A<password>@db, and the user and the password a ' plain or %27, as withQuotes has it
var userinfoPasswordPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://((?:` + withQuotes(`(?:`+percentUser+`|\x2540)`, percentUserNear, encodedQuoteRun, "+") + `)?)\x253[aA](` + withQuotes(`(?:[^%\s"'<>\x60&/?#@]|`+percentPasswordEscape+`)`, percentPasswordNear, encodedQuoteRun, "+?") + `)(?:@` + percentHostStart + percentHost + `*` + percentHostEnd + `|(?:\x2540|\x252540)(?:` + percentHostStart + percentHost + `*` + percentHostEnd + `)?)`)

// userinfoLastAt takes a value and the places of a match of userinfoPasswordPattern, and when the @ that ends its password is encoded, %40 or %2540, moves the password's end to the last @ before the URL ends (urlEnd)
// thats the real host, so a password holding an encoded @ then what ends a host, like the ab mK2 after the first %40 of app%3Az7%40ab mK2%40db, is judged whole, the gatekeeper has it alike, and replaced as userinfoSpanEnd tells
// a password thats the placeholder, in a URL scrubbed already with an email after it on the line, was replaced already, so it isnt moved and isnt judged again, unless the run after it is more of the password (hostRun)
func userinfoLastAt(v string, ix []int) {
	// checking if the @ is encoded
	if atLen(v[ix[5]:]) < 3 {
		return
	}
	// invoking lastAt to find the last @ before the URL ends, its defined below
	at, _ := lastAt(v, ix[5], false)
	// checking if the password is the placeholder and the run after it could be a host, invoking hostRun, its defined below, if so its replaced already
	if strings.HasPrefix(v[ix[4]:ix[5]], Placeholder) && hostRun(v[ix[5]:at]) {
		return
	}
	if at > ix[5] {
		ix[5] = at
		ix[1] = max(ix[1], at)
	}
}

// hostRun takes the run from a placeholder's encoded @ to its URL's last @ and tells if it could be a host, up to a plain slash, ? or #, it holds only a letter, digit, ., -, _, ~ or @, plain, %40 or %2540
// like the db.acme.io before /shop then an email, what scrub gives back, so its kept, but not the Pb2q Pc3q before a %40 then db.acme.io, which is more of the password
func hostRun(s string) bool {
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	// going through the run, each byte or @
	for k := 0; k < len(s); {
		if n := atLen(s[k:]); n > 0 {
			k += n
			continue
		}
		if c := s[k]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' || c == '~') {
			return false
		}
		k++
	}
	return true
}

// userinfoSpanEnd takes a value and the start and end of a password userinfoLastAt moved to the last @, and gives back where its replacement ends
// thats that end when the run after its first @ can only be more of the password, as passwordRun tells, like the ab'mK2 of app%3Az7%40ab'mK2%40db, else the first @
// a run that could be a host then text, like the db.acme.io'ops before an email after a URL, leaves the password before it, so the value is replaced whole (leftUserinfo in scrub.go), no host is made up
func userinfoSpanEnd(v string, start, end int) int {
	// going through the password to its first @, then invoking passwordRun to check the run after it, its defined below
	for k := start; k < end; k++ {
		if n := atLen(v[k:]); n > 0 {
			if passwordRun(v[k+n : end]) {
				return end
			}
			return k
		}
	}
	return end
}

// passwordRun tells if a run between a password's first @ and its last holds only what a password holds and no host does, a letter, digit, -, _, ~, ', or @, plain, %40 or %2540
// or an escape of a letter, digit, -, _, ~ or ', like %27, so an encoded slash, ?, #, space, comma, ;, & or |, a colon, a pipe or a byte beyond ASCII, like the no-break space, isnt
// a dot, plain or %2E, isnt either, a run with one reads as a host, like the db.acme.io of db.acme.io.ops or db.acme.io-ops before an email
func passwordRun(s string) bool {
	// going through the run, each byte or escape
	for k := 0; k < len(s); {
		if n := atLen(s[k:]); n > 0 {
			k += n
			continue
		}
		c := s[k]
		// checking if its an escape, if so its decoded
		if c == '%' {
			hi, ok1 := hexDigit(s, k+1)
			lo, ok2 := hexDigit(s, k+2)
			if !ok1 || !ok2 {
				return false
			}
			c = hi<<4 | lo
			k += 2
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '~' || c == '\'') {
			return false
		}
		k++
	}
	return true
}

// hexDigit takes a string and a place and gives back the value of the hex digit there, and whether one is there
func hexDigit(s string, k int) (byte, bool) {
	if k >= len(s) {
		return 0, false
	}
	switch c := s[k]; {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// lastAt takes a string, a place and whether a space ends the URL, and gives back the place of the last @ from there to where its URL ends, plain, %40 or %2540, -1 when theres none, and where the URL ends, in one pass
// a space or tab ends a URL encoded whole, which holds none
func lastAt(s string, from int, spaces bool) (at, end int) {
	at = -1
	// going through the URL, invoking urlEnd to check if it ends here, its defined below
	for k := from; k < len(s); k++ {
		if urlEnd(s, k) || spaces && (s[k] == ' ' || s[k] == '\t') {
			return at, k
		}
		if atLen(s[k:]) > 0 {
			at = k
		}
	}
	return at, len(s)
}

// urlEnd tells if a URL ends at a place of a string, at a line break, an = after a space and a name, a quote then a comma, a space before a #, or what starts another URL, ://, %3A%2F%2F or %253A%252F%252F in any case
// so the value after it, like the --git= flag, the ,"owner": field or the # owner comment after a URL, or another URL, like https://git.acme.io/acme/shop.git@v1.2.3, isnt read as its password
// a space, quote, slash, ? or # alone doesnt end it, a password can hold them, like the ' mK2 of app%3Az7%40ab' mK2%40db
func urlEnd(s string, k int) bool {
	switch c := s[k]; c {
	case '\n', '\r':
		return true
	case '=':
		// checking if a name after a space is before it, like the --git of --git=, an = inside a password isnt
		j := k
		for j > 0 && nameByte(s[j-1]) {
			j--
		}
		return j < k && j > 0 && (s[j-1] == ' ' || s[j-1] == '\t')
	case '"', '\'':
		return k+1 < len(s) && s[k+1] == ','
	case ' ', '\t':
		return k+1 < len(s) && s[k+1] == '#'
	case ':':
		return strings.HasPrefix(s[k:], "://")
	case '%':
		return len(s)-k >= 9 && strings.EqualFold(s[k:k+9], "%3A%2F%2F") || len(s)-k >= 15 && strings.EqualFold(s[k:k+15], "%253A%252F%252F")
	}
	return false
}

// nameByte tells if c can be in a name before an =, a letter, digit, _, . or -
func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-'
}

// percentPassword tells if a match of percentPasswordPattern or userinfoPasswordPattern holds a password, judged as urlPassword judges it once decoded
// so an encoded ${PW}, 8443%2Facme or Windows drive's path, like the C and %2Fx of file%3A%2F%2FC%3A%2Fx%40y, isnt one
func percentPassword(m []string) bool { return encodedPassword(m, 1) }

// partPassword tells if a match of partPasswordPattern holds a password, its delimiters mixed as partMixed tells and its password judged as percentPassword judges it
func partPassword(m []string) bool { return partMixed(m[0], m[1], m[2]) && percentPassword(m) }

// twicePassword tells if a match of twicePasswordPattern holds a password, judged as percentPassword judges it but decoded twice, so %2524%257BPW%257D isnt one
func twicePassword(m []string) bool { return encodedPassword(m, 2) }

// encodedPassword takes a match of a URL's encoded pattern, its user and password, and how many times its encoded, and tells if it holds a password once decoded that many times
func encodedPassword(m []string, times int) bool {
	d := []string{m[0], m[len(m)-2], m[len(m)-1]}
	// checking if its host ends at a %, if so that end is trimmed before decoding, so a drive's path after a stray %, like file%3A%2F%2FC%3A%2Fx%40y%Z, is still told
	if k := max(0, len(d[0])-maxStrayTail); strayTail.MatchString(d[0][k:]) {
		d[0] = d[0][:k+strayTail.FindStringIndex(d[0][k:])[0]]
	}
	// decoding each part as many times as its encoded, checking if it decodes, if not its judged as it is
	for range times {
		for i, s := range d {
			if u, err := url.PathUnescape(s); err == nil {
				d[i] = u
			}
		}
	}
	d[0] = fileScheme(d[0])
	return urlPassword(d)
}

// fileScheme takes a decoded URL and gives it back from its file scheme, when its scheme ends in one, else as it is
// an escape's last hex digit can run into the scheme, like the D of path%3Dfile%3A%2F%2FC%3A%2Fx%40y, so its still read as a file URL
func fileScheme(s string) string {
	// checking if the scheme ends in file
	if i := strings.IndexByte(s, ':'); i >= 4 && strings.EqualFold(s[i-4:i], "file") {
		return s[i-4:]
	}
	return s
}

// patternPrechecks are, for a URL's pattern and typedValuePattern, a quick check it could match, run in place of its kind's precheck, so a pattern for a rare form costs a value without it nothing
var patternPrechecks = map[*regexp.Regexp]func(string) bool{
	twicePasswordPattern:    func(lower string) bool { return strings.Contains(lower, "%253a%252f%252f") },
	userinfoPasswordPattern: func(lower string) bool { return strings.Contains(lower, "%3a") && strings.Contains(lower, "://") },
	quotedURLPattern:        quotedPrecheck,
	partPasswordPattern:     partShape,
	typedValuePattern:       quotedAssigned,
}

// slashSkips are, for a URL's pattern, how to tell a match that runs past the URL's host, and where its user starts
// with encoded slashes a user, which stops at a plain slash, runs on over the host and path to the next colon, like https:%2F%2Fghcr.io%2Facme%2Fshop:v1@sha256:0123
// so a match whose user holds the slash its scheme is written with, or for a token as the user whose password does, isnt one, invoking sameSlash, its defined below
// only that form, a slash inside userinfo is encoded one level deeper, like %252F in a %2F URL, so a password is never passed over for it
var slashSkips = map[*regexp.Regexp]func(v string, ix []int) (restart int, past bool){
	urlPasswordPattern:  func(v string, ix []int) (int, bool) { return ix[4], sameSlash(v[ix[2]:ix[3]], v[ix[4]:ix[5]]) },
	urlTokenUserPattern: func(v string, ix []int) (int, bool) { return ix[6], sameSlash(v[ix[4]:ix[5]], v[ix[6]:ix[1]]) },
	// a quoted URL never runs past its host, its search goes on from its userinfo when its check fails, invoking quotedUserStart, its defined in quoted.go
	quotedURLPattern: func(v string, ix []int) (int, bool) { return ix[0] + max(quotedUserStart(v[ix[0]:ix[1]]), 1), false },
}

// sameSlash takes a slash as a scheme writes it and a string, and tells if the string holds that slash, in any case, and for one escaped by backslashes, by just as many
// a plain slash, escaped or not, is never held, a user and a token's password stop at one
func sameSlash(form, s string) bool {
	// checking if its a plain slash
	if strings.HasSuffix(form, "/") {
		return false
	}
	form = asciiLower(form)
	s = asciiLower(s)
	n := len(form) - len(strings.TrimLeft(form, `\`))
	// going through each place the form is, one with a backslash before it is escaped once more and a different form
	for i := strings.Index(s, form); i >= 0; {
		if n == 0 || i == 0 || s[i-1] != '\\' {
			return true
		}
		next := strings.Index(s[i+1:], form)
		// checking if theres another
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

// asciiLower takes a string and gives it back with only its ASCII letters in lower case, so no other letter folds into one a slash's form is written with
func asciiLower(s string) string {
	b := []byte(s)
	// going through each byte
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// portPath matches what a URL's pattern takes for a password when its a port then a path, query or fragment, like 8443/acme/shop.git in https://git.acme.io:8443/acme/shop.git@v1.2.3
// the slash can be escaped or encoded, as schemeSlash lists, like 8443%2Facme
var portPath = regexp.MustCompile(`^\d{1,5}(?:` + schemeSlash + `|[?#])`)

// urlPassword tells if a URL's match holds a password, its last group, rather than a variable like ${GIT_TOKEN}, a port before a path or a Windows drive's path
// the password is judged without the ' that start or end it, invoking unquoted, its defined below, so 'postgres://app:'${PW}'@db' holds none
func urlPassword(m []string) bool {
	p, ok := unquoted(m[len(m)-2], m[len(m)-1])
	if !ok {
		return false
	}
	// checking if its user and password are a drive and its path, invoking drivePath, its defined below
	if len(m) >= 3 && driveURL.MatchString(m[0]) && drivePath(m[len(m)-2], p) {
		return false
	}
	return notReference(p) && !portPath.MatchString(p)
}

// unquoted takes a URL's user and password and gives back the password without the ' that start or end it, and whether it can be one
// a password that starts and ends in a ', like the 'x' of https%3A%2F%2Fapp.acme.io%3A'x'%40cache, isnt replaced by span, quotedURL replaces that URL whole, and a user that ends in one before a password that starts with one
// a quoted key and its value, like the 'redis://cache':'<address>' of a map, neither is a password, as the gatekeeper's detector has it
func unquoted(user, p string) (string, bool) {
	if strings.HasPrefix(p, "'") && (strings.HasSuffix(p, "'") || strings.HasSuffix(user, "'")) {
		return "", false
	}
	p = strings.Trim(p, "'")
	return p, p != ""
}

// driveSlash matches what a URL's pattern takes for a password when it starts with a slash, as schemeSlash lists them
var driveSlash = regexp.MustCompile(`^` + schemeSlash)

// driveURL matches a URL a drive can follow, a file URL, or one with three slashes or more after its scheme, like https:///C:/x, a one-letter user elsewhere, like the a of redis://a:/s3cret@db, has a password, as the gatekeeper's detector has it
var driveURL = regexp.MustCompile(`^(?:(?i:file):|[a-zA-Z][a-zA-Z0-9+.-]*:(?:` + schemeSlash + `){3})`)

// drivePath tells if a URL's user and password are a Windows drive and the path after it, a one-letter user then a password that starts with a slash,
// like the C and /app/node_modules/ of file:///C:/app/node_modules/@acme/ui/index.js, the gatekeeper's detector has them alike
func drivePath(user, password string) bool {
	return len(user) == 1 && ('a' <= user[0] && user[0] <= 'z' || 'A' <= user[0] && user[0] <= 'Z') && driveSlash.MatchString(password)
}

// containerSchemes are the schemes whose userinfo is an Azure Blob container's name, never a credential, as the gatekeeper's detector has them
var containerSchemes = map[string]bool{"abfs": true, "abfss": true, "wasb": true, "wasbs": true}

// urlTokenUser tells if a URL's match, its scheme and its user, has a user thats a token, invoking tokenUser, its defined below, a container's name under an Azure Blob scheme isnt one
func urlTokenUser(m []string) bool {
	return !containerSchemes[strings.ToLower(m[1])] && tokenUser(m[len(m)-1])
}

// labelUsers are the users a git host or registry takes in place of a person, the token is the password after them, like oauth2:<token>@gitlab.com
var labelUsers = map[string]bool{
	"git": true, "oauth": true, "oauth2": true, "x-access-token": true, "x-token-auth": true, "x-oauth-basic": true, "gitlab-ci-token": true,
	"aws": true, "_json_key": true, "_json_key_base64": true, "_token": true, "token": true, "pat": true, "anonymous": true,
}

// tokenUser tells if a URL's user is itself a token, like Azure DevOps' https://<PAT>@dev.azure.com, rather than an account name like git, deploy or oauth2
// its a token if the patterns know its shape, like ghp_ or glpat-, or its 20 characters or more of a token's characters and is
// hex of 16 bytes or more, or has a run of 16 or more between dots, dashes, underscores and tildes that holds a digit or both cases, with a random token's entropy and isnt a camel-case name or lower-case words run together
// an Azure DevOps PAT, 52 characters of lower-case base32, isnt read as words, and a base64url token, separators inside runs that change class often, is judged without its separators
// so deploy-bot-production, ServiceAccountForCiCd and svcacctk8sprdusw2shop are kept, a 52-character Azure DevOps PAT, a 40-character hex token and a random 32-character one arent
func tokenUser(u string) bool {
	// checking if its the placeholder, a variable, or a label user, if so its no token
	if u == Placeholder || !notReference(u) || labelUsers[strings.ToLower(u)] {
		return false
	}
	// invoking knownShape to check the patterns, a user holds no :// or @, so it isnt judged by these again
	if knownShape(u) != "" {
		return true
	}
	// checking if its too short or holds a character a token isnt made of, like the %40 of an email, invoking urlTokenChars, its defined below
	if len(u) < minRandomLength || !urlTokenChars(u) {
		return false
	}
	// checking if its hex of 16 bytes or more
	if len(u) >= 32 && strings.Trim(u, "0123456789abcdefABCDEF") == "" {
		return true
	}
	seg := longestSegment(u, userSeparators)
	all := userSeparators.ReplaceAllString(u, "")
	// whole tells if its a base64url token whose separators fall inside random runs, which change case or digit far more often than a name's words, invoking classChanges, its defined below
	whole := all != u && len(u) >= 32 && strings.ContainsAny(all, "0123456789") && strings.ToLower(all) != all && strings.ToUpper(all) != all && classChanges(u)*100 >= 35*len(all)
	// checking if its such a token with no long run, if so its judged without its separators
	if whole && len(seg) < minLongSegment {
		seg = all
	}
	mixed := strings.ToLower(seg) != seg && strings.ToUpper(seg) != seg
	// checking if its longest run is short, or holds neither a digit nor both cases, if so its words
	if len(seg) < minLongSegment || !(strings.ContainsAny(seg, "0123456789") || mixed) {
		return false
	}
	// invoking entropy and camelParts, theyre defined in entropy.go
	_, name := camelParts(seg)
	// checking if its lower case and words run together, like svcacctk8sprdusw2shop, which camelParts cant split, invoking runOnName, its defined in runon.go
	if !mixed && runOnName(seg) {
		// checking if a run beside it is random, if so its a token a name hides, invoking sideToken, its defined in runon.go
		// its checked even when camelParts read it as words, as the gatekeeper does, so the two judge a user alike
		if sideToken(u, seg) {
			return true
		}
		name = true
	}
	// checking if its an Azure DevOps PAT, 52 characters of lower-case base32, which camelParts can read as words, if so its no name
	if !mixed && len(seg) == 52 && strings.Trim(seg, "abcdefghijklmnopqrstuvwxyz234567") == "" && entropy(seg) >= 4 {
		name = false
	}
	// checking if its longest run is random and no name, one in both cases must also change class as often as a random token does, a camel-case name changes only at its words' edges
	if entropy(seg) >= minEntropy && !name && (!mixed || classChanges(seg)*100 >= mixedChangePct*len(seg)) {
		return true
	}
	// checking if its a base64url token whose longest run failed, if so its judged again whole
	if whole && seg != all {
		_, n := camelParts(all)
		return entropy(all) >= minEntropy && !n
	}
	return false
}

// mixedChangePct is the share in percent of a run in both cases that must change class for it to be a token
// random base62 changes at about three in five places, a camel-case name only at its words' edges, 35 misses about 0.4% of random 32-character tokens
const mixedChangePct = 35

// classChanges counts the places in s where a letter or digit follows one of another class, lower case, upper case or digit
func classChanges(s string) int {
	n := 0
	// going through each pair of bytes side by side
	for i := 1; i < len(s); i++ {
		if a, b := charClassOf(s[i-1]), charClassOf(s[i]); a != 0 && b != 0 && a != b {
			n++
		}
	}
	return n
}

// charClassOf gives back 1 for a lower-case letter, 2 for an upper-case one, 3 for a digit and 0 for anything else
func charClassOf(c byte) int {
	switch {
	case c >= 'a' && c <= 'z':
		return 1
	case c >= 'A' && c <= 'Z':
		return 2
	case c >= '0' && c <= '9':
		return 3
	}
	return 0
}

// knownShape is matchValue, set once the patterns are, which tokenUser is one of
var knownShape func(string) string

func init() { knownShape = matchValue }

// userSeparators split a URL's user into the runs tokenUser measures
var userSeparators = regexp.MustCompile(`[._~-]+`)

// lookup matches a value thats an index into a table, like parts[2]
var lookup = regexp.MustCompile(`^[a-z_][A-Za-z0-9_.]*\[[A-Za-z0-9_]+\]$`)

// notReference tells if a password caught in a URL or DSN is a value rather than a variable like ${DB_PASSWORD} or $(DB_PASSWORD)
func notReference(s string) bool {
	return !reference.MatchString(s) && !strings.HasPrefix(s, "${") && !strings.HasPrefix(s, "$(") && !strings.HasPrefix(s, "{{")
}

// plausibleAssigned tells if a value assigned in a config file could be the secret, a reference or template cut short at a space, like $(cat or {{, isnt
// nor is code, a script in a ConfigMap that reads its password with PASSWORD = os.environ.get("X") holds no password
// nor is a pattern, a Lua script that redacts tokens with token=ya29%.[a-zA-Z0-9._-]* holds the shape of one, not the token (patternText below)
func plausibleAssigned(s string) bool {
	return notReference(s) && !strings.HasPrefix(s, "<%") && !code.MatchString(s) && !patternText(s) && plausibleValue(s)
}

// charClass matches a character class, its group is what it holds, and classRange one range in it like a-z
var (
	charClass  = regexp.MustCompile(`\[\^?([^\]]*)\]`)
	classRange = regexp.MustCompile(`[A-Za-z0-9]-[A-Za-z0-9]`)
)

// quantifier matches a quantifier, *, +, ?, or a count like {2} or {2,8}, then the end of the value or a ", , or ) that closes the pattern
var quantifier = regexp.MustCompile(`^(?:[*+?]|\{\d+(?:,\d*)?\})(?:$|["),])`)

// quantifierEnds tells if rest, what follows a character class, is a quantifier that ends the pattern, like the * of [a-z]*, a password like Hunter2[a-z]+Shop goes on after it
func quantifierEnds(rest string) bool { return quantifier.MatchString(rest) }

// patternText tells if s is a regular expression or a Lua pattern rather than a value, a character class with a range and a quantifier right after it, like [a-zA-Z0-9._-]*
// a class alone isnt enough, a password like Hunter2[a-z0-9]Hunter, Summer[24]+Hunter or k9Qx[2]*Lr7 has one
func patternText(s string) bool {
	// going through the character classes
	for _, ix := range charClass.FindAllStringSubmatchIndex(s, 8) {
		// checking if it holds a range and a quantifier follows it, invoking quantifierEnds, its defined below
		if classRange.MatchString(s[ix[2]:ix[3]]) && quantifierEnds(s[ix[1]:]) {
			return true
		}
	}
	return false
}

// code matches a value thats a function call or a lookup in code, like os.environ.get(, getenv(, process.env.X or (USER, PASS), the way a script reads a value rather than holding it
var code = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*\(|\([A-Za-z_][A-Za-z0-9_]*\s*,|(?:os\.environ|process\.env|System\.getenv|ENV\[|env\.)|[A-Za-z_][A-Za-z0-9_]*\[["'])`)

// mixedToken tells if a word after Bearer, or the secret half of a bootstrap token, looks like a token rather than a plain word, it has a digit or a symbol
func mixedToken(s string) bool {
	// checking if its the placeholder, a token put in place of one isnt a token
	if s == Placeholder {
		return false
	}
	// going through the runes, looking for one thats not a letter
	for _, r := range s {
		// checking if its a digit or a symbol
		if !unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// inCluster tells if a webhook URL's host is in the cluster, a host ending in .svc or .svc.cluster.local is a Service, an admission webhook, whose path names what it checks
func inCluster(host string) bool {
	host = strings.TrimRight(strings.ToLower(host), ".")
	return strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local")
}

// hookSplits and hookMoreSplits are what split a part of a webhook URL's path into the pieces judged, like notify;retry=3, <token>&v=2, notify,<token> or a%<token>
// hookSplits split a part into the pieces judged first, the ones judged before the others split them, and hookMoreSplits split each of those further
const (
	hookSplits     = ";&,"
	hookMoreSplits = ":+!*$@%(|^{}"
)

// hookPath takes a webhook URL's match, its host and path, and gives back where in the path its token is, the first part hookToken takes for one
// a part can hold settings or more than one piece, split by hookSplits and hookMoreSplits, like notify;retry=3 or <token>&v=2, each piece is judged, and the values of one like id=<token>
// what names the next part is the part up to its first semicolon, like commit before a git object's ID, the other separators only split the pieces judged
// only the part's first piece is named by the part before, so a hex ID after commit; is judged, as a token could be put there
// a slash escaped as JSON text writes it, like \/, splits parts too, and a path can hold the next URL of a list, like ,https://hooks.shop.example/<token>, judged by that URL's host
// a host in the cluster gives no token, its path is judged only from the next URL's on, and once a host gives lower-case tokens the rest of the path is judged for them
// each part is judged split at a semicolon, ampersand or comma first, as before the other separators split it, so what was taken for a token still is
func hookPath(m []string) (start, end int, ok bool) {
	// invoking inCluster, defined above, and lowerTokenHost, defined below, to check the host
	host, path := m[1], m[len(m)-1]
	lower, skip := lowerTokenHost(host), inCluster(host)
	prev := ""
	// scheme is set after a part ending in a colon, like https:, and next after a part thats empty after it, so the part after that is a URL's host
	scheme, next := false, false
	// going through the parts between slashes, keeping where each starts
	for i := 0; i < len(path); {
		j := strings.IndexByte(path[i:], '/')
		if j < 0 {
			j = len(path) - i
		}
		// checking if the slash after the part is escaped, like \/, if so the backslash isnt part of the pieces judged
		raw := path[i : i+j]
		part := strings.TrimRight(raw, "\\")
		// checking if its the host of another URL in the path, if so its host decides from here on
		if next {
			h := part[strings.LastIndexByte(part, '@')+1:]
			h, _, _ = strings.Cut(h, ":")
			lower, skip = lower || lowerTokenHost(h), skip && inCluster(h)
		}
		next, scheme = scheme && part == "", strings.HasSuffix(part, ":")
		// checking if the part holds a host giving lower-case tokens, like x,hook.eu1.make.com or a=hook.eu1.make.com, if so the rest of the path is judged for them
		// invoking lowerHostIn, its defined below
		if !lower && lowerHostIn(part) {
			lower = true
		}
		// checking if the host is in the cluster, if not the part is judged split by a semicolon, ampersand or comma only, then by every separator
		// those are the pieces judged before the other separators split them and a comma ended the path, like <hex>.x:y.json, a file named by a token
		if !skip {
			// invoking hookPieces to judge the pieces, its defined below
			if st, en, found := hookPieces(prev, part, hookSplits, hookMoreSplits, lower); found {
				return i + st, i + en, true
			}
		}
		// checking what names the next part, the part up to its first semicolon, like commit, so commit&v=2, commit) and commit\ before an escaped slash name nothing
		// a git ID in JSON text, like commit\/<ID>, is judged, an over-redaction taken so nothing judged before is kept now
		name, _, _ := strings.Cut(raw, ";")
		prev = strings.ToLower(name)
		i += j + 1
	}
	return 0, 0, false
}

// urlPathToken takes a URL's match on any host, its host and path, and gives back where in the path its token is
// once a part names a hook, like webhooks in /api/webhooks/<id>/<token> or hooks in /hooks/<id>, the parts after it are judged as a webhook URL's are, lower-case tokens too (hookPieces)
// before that, a piece is a token only when it looks random by itself (pathTokenPiece), so a git ID, a UUID, a word or a file named by a build hash is kept
// a host in the cluster gives no token
func urlPathToken(m []string) (start, end int, ok bool) {
	host, path := m[1], m[len(m)-1]
	// invoking inCluster to check the host, its defined above
	if inCluster(host) {
		return 0, 0, false
	}
	prev, hooked := "", false
	// going through the parts between slashes, keeping where each starts
	for i := 0; i < len(path); {
		j := strings.IndexByte(path[i:], '/')
		if j < 0 {
			j = len(path) - i
		}
		raw := path[i : i+j]
		part := strings.TrimRight(raw, "\\")
		// checking if a part before named a hook, if so this one is judged as a webhook URL's, invoking hookPieces, its defined below
		if hooked {
			if st, en, found := hookPieces(prev, part, hookSplits, hookMoreSplits, true); found {
				return i + st, i + en, true
			}
		} else if st, en, found := randomPiece(part); found {
			// invoking randomPiece to find a piece that looks random by itself, its defined below
			return i + st, i + en, true
		}
		// invoking hookWord to check if the part names a hook, its defined below
		hooked = hooked || hookWord(part)
		name, _, _ := strings.Cut(raw, ";")
		prev = strings.ToLower(name)
		i += j + 1
	}
	return 0, 0, false
}

// hookWord tells if a part of a URL's path names a hook, letters only and holding hook, like hooks, webhooks, webhookb2 or IncomingWebhook
func hookWord(part string) bool {
	// checking each byte is a letter or a digit
	for i := range len(part) {
		if c := part[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return strings.Contains(strings.ToLower(part), "hook")
}

// randomPiece takes a part of a URL's path and gives back where in it a piece that looks random is, split at the separators a webhook URL's path is split at and at equals signs
// like the <token> of bot<id>:<token>
func randomPiece(part string) (start, end int, ok bool) {
	// going through the pieces between separators, keeping where each starts
	for k := 0; k <= len(part); {
		e := strings.IndexAny(part[k:], hookSplits+hookMoreSplits+"=")
		if e < 0 {
			e = len(part) - k
		}
		// invoking pathTokenPiece to judge the piece, its defined below
		if pathTokenPiece(strings.TrimRight(part[k:k+e], ")")) {
			return k, k + e, true
		}
		k += e + 1
	}
	return 0, 0, false
}

// namedChecks are set once the package is initialized, a name is judged by checks that themselves read the patterns, which Go wont initialize in a cycle
var (
	namedCheck    func(m []string) bool
	reversedCheck func(m []string) bool
)

func init() { namedCheck, reversedCheck = namedValue, reversedPair }

// checkReversed is a pattern's check by the name after the value, invoking reversedPair through reversedCheck
func checkReversed(m []string) bool { return reversedCheck(m) }

// checkNamed is a pattern's check by name, invoking namedValue through namedCheck
func checkNamed(m []string) bool { return namedCheck(m) }

// namedValue tells if a match's first group is a secret-like name and its second a value that could be the secret
func namedValue(m []string) bool {
	name, v := m[len(m)-2], m[len(m)-1]
	return namedSecret(name, v) && scriptPassword(v)
}

// valueThenName reads a JSON pair written value first
var valueThenName = regexp.MustCompile(`^"(?:value|default)"[ \t]*:[ \t]*"([^"]*)"[ \t]*,[ \t]*"(?:name|key)"[ \t]*:[ \t]*"([^"]*)"$`)

// reversedPair tells if the name after a value in a pair is secret-like and the value could be the secret
func reversedPair(m []string) bool {
	g := valueThenName.FindStringSubmatch(m[len(m)-1])
	return g != nil && namedValue([]string{g[2], g[1]})
}

// reference to a shell variable or a command's output, $VAR, ${VAR} or $(cmd), in one case only, a password like $Tr0ub4dor isnt one
var shellReference = regexp.MustCompile(`^\$(?:[A-Z_][A-Z0-9_]*|[a-z_][a-z0-9_]*|\{(?:[A-Z_][A-Z0-9_]*|[a-z_][a-z0-9_]*)\}|\([^()]*\))$`)

// readsShell tells if v only reads from the shell, whatever ends the command after it left off
func readsShell(v string) bool {
	return shellReference.MatchString(strings.TrimRight(v, ";&|`")) || shellReference.MatchString(strings.TrimRight(v, ");&|`"))
}

// scriptPassword is mysqlPassword that also takes any shell reference for no password, whatever the variable is called
func scriptPassword(v string) bool { return mysqlPassword(v) && !readsShell(v) }

// mysqlPassword tells if what follows a MySQL client's -p is a password, not a variable like $MYSQL_PASSWORD or ${PW}, invoking plausibleAssigned and shellVariable, theyre defined above and in assign.go
func mysqlPassword(v string) bool { return plausibleAssigned(v) && !shellVariable(v) }

// minPathToken is the fewest characters a piece of a URL's path on any host needs to be taken for a token
const minPathToken = 24

// pathTokenPiece tells if a piece of a URL's path on any host is a token, minPathToken or more characters a token is made of, with a digit, mixing case like a random one and not a name
// hex isnt one, its a git ID or a digest as often as a key, nor a UUID, a word, words in camel case or a file named by a build hash
func pathTokenPiece(p string) bool {
	p = strings.TrimRight(p, "=")
	// checking its length, its characters and that its not hex, invoking urlTokenChars, its defined below
	if len(p) < minPathToken || !urlTokenChars(p) || strings.Trim(p, "0123456789abcdefABCDEF-") == "" {
		return false
	}
	// checking if it names a file, invoking hookFileExt, its defined below
	if hookFileExt(p) >= 0 {
		return false
	}
	// invoking mixedCase, entropy and camelParts, theyre defined in entropy.go
	if !strings.ContainsAny(p, "0123456789") || !mixedCase(p) || entropy(p) < minEntropy {
		return false
	}
	_, name := camelParts(p)
	return !name
}

// hookPieces takes a part of a webhook URL's path, the part before it, the separators that split it, the ones that split each piece further and whether the host gives lower-case tokens, and gives back where in the part its token is
// each piece is judged whole, then, when it holds one of more, each piece of it, so a piece split no further is judged once
// only the first piece is named by the part before
func hookPieces(prev, part, seps, more string, lower bool) (start, end int, ok bool) {
	// going through the pieces between separators, keeping where each starts in the part
	for k, first := 0, true; k <= len(part); first = false {
		e := strings.IndexAny(part[k:], seps)
		if e < 0 {
			e = len(part) - k
		}
		raw := part[k : k+e]
		// checking if the piece ends a URL in markdown, like (https://hooks.shop.example/<token>), if so the token is before the bracket
		piece := strings.TrimRight(raw, ")")
		// checking if its the part's first piece, if not the part before doesnt name it, like commit names a git object's ID
		before := prev
		if !first {
			before = ""
		}
		// invoking hookPiece to check the piece and the values of a setting in it, its defined below
		if st, en, found := hookPiece(before, piece, lower); found {
			return k + st, k + en, true
		}
		// checking if it holds a separator that splits it further, if so its pieces are judged the same way
		if more != "" && strings.ContainsAny(raw, more) {
			if st, en, found := hookPieces(before, raw, more, "", lower); found {
				return k + st, k + en, true
			}
		}
		k += e + 1
	}
	return 0, 0, false
}

// lowerHostIn tells if a part of a webhook URL's path holds a host giving lower-case tokens where a URL without its scheme could start, like a,hook.eu1.make.com or a=hook.eu1.make.com
// thats at the part's start or after anything but a letter, digit, dot, underscore or dash, as the pattern for such a URL takes it, so a longer match holding it still judges its token
// each host is checked once, a cheap look at how it ends before lowerTokenHost, so a part of many hosts is quick
func lowerHostIn(part string) bool {
	// checking if it holds anything but ASCII, if so its matched without case as the pattern does, a Kelvin sign is a k and a long s an s
	for i := range len(part) {
		if part[i] >= 0x80 {
			return lowerHostAt.MatchString(part)
		}
	}
	// going through each h, the start of hook.
	for i := 0; i < len(part); i++ {
		c := part[i]
		// checking if its hook. where such a URL could start
		if (c != 'h' && c != 'H') || len(part)-i < 5 || !strings.EqualFold(part[i:i+5], "hook.") || (i > 0 && hostByte(part[i-1])) {
			continue
		}
		// finding where the host ends, it holds letters, digits, dots and dashes
		j := i + 5
		for j < len(part) && (hostByte(part[j]) && part[j] != '_') {
			j++
		}
		h := strings.ToLower(strings.TrimRight(part[i:j], "."))
		// checking how it ends, then invoking lowerTokenHost, its defined below
		if (strings.HasSuffix(h, ".make.com") || strings.HasSuffix(h, ".make.celonis.com") || h == "hook.integromat.com" || strings.HasSuffix(h, ".integromat.com")) && lowerTokenHost(h) {
			return true
		}
		i = j - 1
	}
	return false
}

// lowerHostAt matches a host giving lower-case tokens where a URL without its scheme could start, as lowerHostIn finds one, for a part thats not all ASCII
var lowerHostAt = regexp.MustCompile(`(?i)(?:^|[^a-z0-9._-])` + makeHosts + `\.?(?:$|[^a-z0-9.-])`)

// hostByte tells if c is a letter, digit, dot, underscore or dash, what can come before a host thats part of a longer name
func hostByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

// hookPiece takes a piece of a webhook URL's path, the part before it and whether its host gives lower-case tokens, and gives back where in the piece its token is
// the whole piece is judged, then what follows its first equals sign, then each value between equals signs, like the <token> of id=<token>, <token>=v2, a=b=<token> or a=<token>=b
// the part before names only the whole piece and its first value, so commit/id=<git ID> is judged, as a token could be put there
// a setting like retry=3 is too short to be one, and each value is judged once, which keeps a piece of many equals signs quick
func hookPiece(prev, piece string, lower bool) (start, end int, ok bool) {
	// invoking hookValue to check the whole piece, its defined below
	if hookValue(prev, piece, lower) {
		return 0, len(piece), true
	}
	k := strings.IndexByte(piece, '=')
	// checking if it holds an equals sign, if not theres nothing more to judge
	if k < 0 {
		return 0, 0, false
	}
	// checking what follows the first equals sign
	if hookValue("", piece[k+1:], lower) {
		return k + 1, len(piece), true
	}
	// going through the values before, between and after equals signs, only the first is named by the part before
	for st, named := 0, prev; st < len(piece); named = "" {
		e := strings.IndexByte(piece[st:], '=')
		if e < 0 {
			e = len(piece) - st
		}
		// checking if this value is the token, if so only it is its span, what follows it can name a host, like <token>=hook.eu1.make.com, whose token is judged next
		if hookValue(named, piece[st:st+e], lower) {
			return st, st + e, true
		}
		st += e + 1
	}
	return 0, 0, false
}

// hookValue takes a value in a webhook URL's path, the part before it and whether its host gives lower-case tokens, and tells if its the token
// one under minHookToken characters is none, which keeps a piece of many short values quick
func hookValue(prev, v string, lower bool) bool {
	// invoking hookToken and lowerToken to check it, theyre defined below
	return len(v) >= minHookToken && v != Placeholder && (hookToken(prev, v) || (lower && lowerToken(v)))
}

// minHookToken is the fewest characters hookToken or lowerToken takes for a token, a random run needs 20
const minHookToken = 20

// lowerTokenHosts are the hosts whose webhook tokens are lower-case letters and digits, which mixedCase cant tell from a word, like hook.eu1.make.com/<32 of them>
// Make, once Integromat, names its hosts hook.<zone>.make.com, and hook.<zone>.make.celonis.com for Celonis
var lowerTokenHosts = regexp.MustCompile(`(?i)^` + makeHosts + `$`)

// makeHosts matches the hosts of Make's webhooks
const makeHosts = `hook\.(?:[a-z0-9-]+\.)*(?:make\.com|make\.celonis\.com|integromat\.com)`

// lowerTokenHost tells if a webhook URL's host gives tokens of lower-case letters and digits
func lowerTokenHost(host string) bool {
	return lowerTokenHosts.MatchString(strings.TrimRight(strings.ToLower(host), "."))
}

// lowerToken takes a part of the path of a webhook URL whose host gives lower-case tokens, and tells if its the token, 24 lower-case letters and digits or more, with a letter
// a random run of them nearly always holds a digit, and one that doesnt still mixes its letters more than a word, like notificationsubscriptions, does
func lowerToken(part string) bool {
	// invoking entropy, its defined in entropy.go
	if len(part) < 24 || strings.Trim(part, "abcdefghijklmnopqrstuvwxyz0123456789") != "" || strings.Trim(part, "0123456789") == "" {
		return false
	}
	e := entropy(part)
	return e >= minLowerEntropy && (strings.ContainsAny(part, "0123456789") || e >= minEntropy)
}

// minLowerEntropy is the Shannon entropy per character a lower-case token needs, so a run like aaaaaaaaaaaaaaaaaaaaaaa1 isnt one, a random one of 24 almost never has under 3
const minLowerEntropy = 2.5

// hookIDs are, for a part of a webhook URL's path, the lengths of a hex ID it holds after it, which names something rather than grants access
// a commit, tree or blob holds a git object of SHA-1 or SHA-256, a trace an OpenTelemetry trace ID
// a ref isnt one, 40 hex is the shape of an old GitHub token, and an OpenTelemetry span ID is 16 hex, too short to be judged
var hookIDs = map[string][]int{
	"commit": {40, 64}, "commits": {40, 64}, "tree": {40, 64}, "blob": {40, 64},
	"trace": {32}, "traces": {32},
}

// hookFile matches the extension of a part of a webhook URL's path that names a file, like main.3Fa9KxQ2bZ7Lm.chunk.js
var hookFile = regexp.MustCompile(`(?i)\.(?:js|mjs|css|map|json|html?|xml|txt|md|ya?ml|svg|png|jpe?g|gif|ico|webp|woff2?|ttf|wasm)$`)

// hookToken takes a part of a webhook URL's path and the part before it, and tells if its the token, hex of 16 bytes or more, or a random run of letters and digits
// a word like order-notifications-v2, a name in camel case like K8sClusterHealthV2Alerts, a UUID, a file named by a build hash, and an ID after commit or trace arent one
// an ID with a prefix, like evt_ then letters and digits, is taken for one, a credential can have the same shape, like whsec_ then letters and digits
func hookToken(prev, part string) bool {
	part = strings.TrimRight(part, "=")
	// checking if its too short to be a token, minHookToken is the fewest a random run has, a hex one has 32, and each part of a file's name is shorter
	if len(part) < minHookToken {
		return false
	}
	// checking if it names a file, if so each part of its name between dots is judged, a hash like 3Fa9KxQ2bZ7Lm names a build, a token like <token>.json is still one
	// the parts that arent plain words are judged joined too, a token can hold dots, like app.<token part>.<token part>.js
	// invoking hookFileExt to find where the extension starts, its defined below
	if dot := hookFileExt(part); dot >= 0 {
		var rest []string
		// going through the parts of the name
		for _, p := range strings.Split(part[:dot], ".") {
			// checking if this part is the token
			if hookToken(prev, p) {
				return true
			}
			// checking if this part isnt a plain word, like main, chunk or min, if so its kept to be joined
			if p == "" || strings.Trim(p, "abcdefghijklmnopqrstuvwxyz") != "" {
				rest = append(rest, p)
			}
		}
		return len(rest) > 1 && hookToken(prev, strings.Join(rest, ""))
	}
	// checking if its hex of 16 bytes or more, if so its the token unless the part before says its an ID of its length
	if len(part) >= 32 && strings.Trim(part, "0123456789abcdefABCDEF") == "" {
		return !slices.Contains(hookIDs[prev], len(part))
	}
	// checking if its long and of the characters a token is made of, if not its no token
	if !urlTokenChars(part) {
		return false
	}
	// invoking camelParts, mixedCase and entropy, theyre defined in entropy.go
	// its the token if it mixes characters like a random one and isnt a name, or its words in camel case with a digit that arent a name, like MaxRetriesExceededToken9
	// camelParts is the slow check, so its skipped when neither could hold
	random, digit := mixedCase(part) && entropy(part) >= minEntropy, strings.ContainsAny(part, "0123456789")
	if !random && !digit {
		return false
	}
	words, name := camelParts(part)
	return !name && (random || (words && digit))
}

// hookFileExt takes a part of a webhook URL's path and gives back where the extension hookFile matches starts, its dot, or -1 when it has none
// the extension follows the last dot and is short, so hookFile runs only on that, which keeps a long part quick
func hookFileExt(part string) int {
	dot := strings.LastIndexByte(part, '.')
	// checking if theres a dot with a short enough extension after it, an extension is 5 letters at most, each up to 3 bytes when matched without case
	if dot < 0 || len(part)-dot > 16 {
		return -1
	}
	// checking if hookFile matches from the dot on
	if !hookFile.MatchString(part[dot:]) {
		return -1
	}
	return dot
}

// urlTokenChars tells if s is made of the characters a token in a URL's path is, base64url, a dot and a tilde
func urlTokenChars(s string) bool {
	// checking each byte
	for i := range len(s) {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '~' || c == '-') {
			return false
		}
	}
	return s != ""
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

// atLen gives back the length of the @ a string starts with, plain, %40 or %2540 in any case, or 0 when it starts with none
func atLen(s string) int {
	switch {
	case strings.HasPrefix(s, "@"):
		return 1
	case len(s) >= 3 && s[0] == '%' && s[1:3] == "40":
		return 3
	case len(s) >= 5 && strings.EqualFold(s[:5], "%2540"):
		return 5
	}
	return 0
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
