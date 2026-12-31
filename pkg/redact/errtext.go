// gives an error an API server, a webhook or the network gave as structure alone, never the free-form text it came with
// an API server's error keeps its HTTP status code, its metav1.Status reason, the kind, group and name its details give and the field paths of its causes, never a cause's message
// a transport error keeps its class, like dial, TLS, timeout or DNS, and the host, never a URL's query, its userinfo or a body
// each name kept still goes through Message, the second layer, and one that isnt a plain name is dropped

package redact

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/aws/smithy-go"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"setdrift.io/setdrift-engine/internal/errclass"
)

// ErrorClasses are the words ErrorText starts with, the class of the failure, finding.Reason reads them back
var ErrorClasses = []string{
	"forbidden", "unauthorized", "not found", "already exists", "conflict", "expired", "invalid", "bad request",
	"not allowed", "not acceptable", "unsupported media type", "too large", "throttled", "timeout", "internal error",
	"unavailable", "webhook failed", "webhook denied", "conversion failed", "refused", "connection reset", "connection closed",
	"dial", "dns", "tls", "canceled", "other",
}

// ErrorDescriber is an error SetDrift makes that wraps another and says what it is itself, by ErrorText's rules, ErrorText asks it first
type ErrorDescriber interface {
	DescribeError() string
}

// ErrorText takes an error an API server, a webhook or the network gave and gives back its class and structure, never its text
// like forbidden (HTTP 403 Forbidden; secrets db), webhook failed (HTTP 500 InternalError) or timeout (host api.shop.example:443)
// an error it knows nothing of is other, so text it cant vouch for never shows
func ErrorText(err error) string {
	// checking if theres an error at all
	if err == nil {
		return ""
	}
	// checking if its chain ends, errors.As walks it for good otherwise, invoking errclass.Bounded, its defined in internal/errclass/errclass.go
	if !errclass.Bounded(err) {
		return "other"
	}
	var d ErrorDescriber
	// checking if its an error of SetDrift's own that says what it is, if so its own words are used
	if errors.As(err, &d) {
		return d.DescribeError()
	}
	var st apierrors.APIStatus
	// checking if its an API server's answer, if so statusText gives its structure, its defined below
	if errors.As(err, &st) {
		return statusText(st.Status())
	}
	// checking if its an AWS SDK error, if so awsText gives its operation, status and code, its defined in cloudtext.go
	var op *smithy.OperationError
	var api smithy.APIError
	if errors.As(err, &op) {
		text, _ := awsText(op)
		return text
	}
	if errors.As(err, &api) {
		text, _ := awsText(api)
		return text
	}
	// invoking transportText for a Go error from the network, its defined below
	return transportText(err)
}

// Described takes an error and gives back one whose text is ErrorText's, unwrapping to the error itself, so errors.Is and apierrors.IsForbidden still see it
// nil stays nil
func Described(err error) error {
	if err == nil {
		return nil
	}
	return &describedError{err: err}
}

// describedError is what Described gives back
type describedError struct{ err error }

// Error gives ErrorText's text for the error
func (e *describedError) Error() string { return ErrorText(e.err) }

// Unwrap gives back the error itself
func (e *describedError) Unwrap() error { return e.err }

// the plain shapes a kept name must have, anything else is dropped as text from outside
var (
	// a status reason, like Forbidden or InternalError
	plainReason = regexp.MustCompile(`^[A-Za-z]{1,64}$`)
	// a kind, a resource or a group, like secrets or shop.acme.io
	plainKind = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	// an object's name, like db or system:serviceaccount:shop:web
	plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,252}$`)
	// a cause's field path, like spec.containers[0].image
	plainField = regexp.MustCompile(`^[A-Za-z0-9_$.\[\]-]{1,128}$`)
	// a host, a name or an address with its port
	plainHost = regexp.MustCompile(`^\[?[A-Za-z0-9.:-]{1,253}\]?(?::[0-9]{1,5})?$`)
)

// maxCauses caps the causes' field paths ErrorText names
const maxCauses = 5

// keep takes a name from outside and its shape, and gives it back through Message when it has the shape, empty otherwise
func keep(s string, shape *regexp.Regexp) string {
	// checking if it has the shape, if not its dropped
	if !shape.MatchString(s) {
		return ""
	}
	return Message(s)
}

// statusText gives an API server's answer as its class, then its status code, reason, the details' kind, group and name, and the causes' field paths
func statusText(s metav1.Status) string {
	var parts []string
	head := ""
	// checking if theres a status code
	if s.Code != 0 {
		head = "HTTP " + strconv.Itoa(int(s.Code))
	}
	// checking if the reason is a plain word, if so its kept after the code
	if r := keep(string(s.Reason), plainReason); r != "" {
		head = strings.TrimSpace(head + " " + r)
	}
	if head != "" {
		parts = append(parts, head)
	}
	// checking if the details name what it was about, if so its kind, group and name are kept, each only when its a plain name
	if dt := s.Details; dt != nil {
		var what []string
		kind := keep(dt.Kind, plainKind)
		// checking if theres a group, if so its kind.group, as kubectl writes it
		if g := keep(dt.Group, plainKind); g != "" && kind != "" {
			kind += "." + g
		}
		if kind != "" {
			what = append(what, kind)
		}
		if n := keep(dt.Name, plainName); n != "" {
			what = append(what, n)
		}
		if len(what) > 0 {
			parts = append(parts, strings.Join(what, " "))
		}
		var fields []string
		// going through the causes for their field paths, never their messages
		for _, c := range dt.Causes {
			if f := keep(c.Field, plainField); f != "" && !slices.Contains(fields, f) && len(fields) < maxCauses {
				fields = append(fields, f)
			}
		}
		if len(fields) > 0 {
			parts = append(parts, "fields "+strings.Join(fields, ", "))
		}
	}
	// invoking refusedBy for what refused it, a webhook, a policy or the verb and resource RBAC refused, its defined below
	if by := refusedBy(s.Message); by != "" {
		parts = append(parts, by)
	}
	// invoking statusClass for the class, its defined below
	out := statusClass(s)
	if len(parts) > 0 {
		out += " (" + strings.Join(parts, "; ") + ")"
	}
	return out
}

// the API server's own sentences that name what refused a request, each matched only at the start of the message, where the API server puts it, so a webhook's or a policy's free-text reason after it cant pass for one
// each name in them is kept only when its a plain one with no credential's shape, by name
var (
	// a webhook the API server couldnt call, Internal error occurred: failed calling webhook "policy.acme.io": ...
	webhookFailed = regexp.MustCompile(`^(?:Internal error occurred: )?failed calling webhook "([^"]{1,253})":`)
	// a webhook that denied it, admission webhook "policy.acme.io" denied the request: ..., after the forbidden prefix when theres one
	webhookDenied = regexp.MustCompile(`^(?:[^\s"]{1,253} (?:"[^"]{0,253}" )?is forbidden: )?admission webhook "([^"]{1,253})" denied the request`)
	// an admission policy that denied it, deployments.apps "web" is forbidden: ValidatingAdmissionPolicy 'require-labels' with binding 'require-labels-shop' denied request: ...
	policyDenied = regexp.MustCompile(`^[^\s"]{1,253} (?:"[^"]{0,253}" )?is forbidden: (?:Validating|Mutating)AdmissionPolicy '([^']{1,253})' with binding '([^']{1,253})' denied request`)
	// what RBAC refused, secrets "db" is forbidden: User "..." cannot list resource "secrets" in API group "" in the namespace "shop", or at the cluster scope
	rbacRefused = regexp.MustCompile(`^[^\s"]{1,253} (?:"[^"]{0,253}" )?is forbidden: User "[^"]{0,1000}" cannot ([a-z]{1,32}) resource "([^"]{1,253})" in API group "([^"]{0,253})"( in the namespace "([^"]{1,253})"| at the cluster scope)?`)
	// a resource RBAC names, with its subresource, like pods/exec
	plainResource = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,252}(/[a-z0-9][a-z0-9.-]{0,62})?$`)
)

// longRun is the shape of a credential in a name from outside, beyond the value patterns and entropy, a long run of hex or of letters and digits, like a 40 character token
var longRun = regexp.MustCompile(`[0-9a-fA-F]{32,}|[A-Za-z0-9]{32,}`)

// Name takes a name from outside, like an RBAC resource, a role's or a binding's name or an admission policy's, and its shape, and gives it back when it has the shape and no credential's shape, empty otherwise
// a name the API server shows anyone who can read RBAC or the object is an identifier, never a secret value, so a word in it like token, secret or password, as in serviceaccounts/token, system:controller:token-cleaner or vault-token-reviewer, doesnt drop it
// only a value shaped like a credential does, one a value pattern knows by HasCredential, a long run of hex or of letters and digits, or a random-looking token by its entropy
func Name(s string, shape *regexp.Regexp) string {
	if !shape.MatchString(s) || HasCredential(s) || longRun.MatchString(s) || randomLooking(s) {
		return ""
	}
	return s
}

// rbacShape is the shape of a name in an RBAC rule or binding, a verb, a group, a resource with its subresource, a namespace or a binding's name, or the wildcard
var rbacShape = regexp.MustCompile(`^(?:\*|[A-Za-z0-9][A-Za-z0-9._:/-]{0,252})$`)

// NameLeftOut is what RBACName gives for a name it leaves out, so what prints the name can say how to find it instead
const NameLeftOut = "(a name, left out)"

// RBACName takes a name an RBAC review gave back, which a role's author picked, and gives it back when its a plain one with no credential's shape, by Name, or NameLeftOut
func RBACName(s string) string {
	if s == "" {
		return s
	}
	if n := Name(s, rbacShape); n != "" {
		return n
	}
	return NameLeftOut
}

// refusal is one of the API server's own sentences that names what refused a request, and how its names are given back
type refusal struct {
	re *regexp.Regexp
	// say gives what refused it from the sentence's groups, empty when a name in it isnt a plain one
	say func(g []string) string
}

// refusals are the API server's sentences refusedBy reads, in order, a webhook first, as its reason can quote any sentence after it
var refusals = []refusal{
	{webhookFailed, sayWebhook},
	{webhookDenied, sayWebhook},
	{policyDenied, sayPolicy},
	{rbacRefused, sayRBAC},
}

// refusedBy takes an API server's message and gives back what refused the request, by the API server's own sentences for it at the start of the message, so a person sees which webhook or policy to look at or which permission is missing
// like webhook policy.acme.io, policy require-labels binding require-labels-shop, or cannot list secrets in namespace shop
// each name through Name, the rest of the message is never kept
func refusedBy(m string) string { return firstRefusal(m, refusals) }

// firstRefusal gives what the first sentence of rs that matches m says, the first one decides even when a name in it isnt kept, so a later sentence can never read the free text a webhook or a policy put after its own
func firstRefusal(m string, rs []refusal) string {
	// going through the sentences in order
	for _, r := range rs {
		if g := r.re.FindStringSubmatch(m); g != nil {
			return r.say(g)
		}
	}
	return ""
}

// sayWebhook gives a webhook's name
func sayWebhook(g []string) string {
	if name := Name(g[1], plainKind); name != "" {
		return "webhook " + name
	}
	return ""
}

// sayPolicy gives a policy's name and its binding's
func sayPolicy(g []string) string {
	name := Name(g[1], plainName)
	if name == "" {
		return ""
	}
	out := "policy " + name
	if b := Name(g[2], plainName); b != "" {
		out += " binding " + b
	}
	return out
}

// sayRBAC gives the verb and resource RBAC refused, with its group and where
func sayRBAC(g []string) string {
	verb, res := Name(g[1], plainReason), Name(g[2], plainResource)
	if verb == "" || res == "" {
		return ""
	}
	// checking if theres a group, if so its resource.group, as kubectl writes it
	if g[3] != "" {
		grp := Name(g[3], plainKind)
		if grp == "" {
			return ""
		}
		res += "." + grp
	}
	out := "cannot " + verb + " " + res
	// checking where, a namespace or across the cluster
	switch {
	case g[5] != "":
		if ns := Name(g[5], plainName); ns != "" {
			out += " in namespace " + ns
		}
	case g[4] != "":
		out += " at the cluster scope"
	}
	return out
}

// webhookPhrases are the API server's own fixed words that start the message of a webhook's failure, with the class each means
// each has a space in it, which no object's name can, so a name like webhook-certs never reads as one
var webhookPhrases = []struct{ phrase, class string }{
	{"conversion webhook for", "conversion failed"},
	{"failed calling webhook", "webhook failed"},
	{"admission webhook \"", "webhook denied"},
	{"denied the request", "webhook denied"},
}

// statusClass gives the class of an API server's answer, a webhook's failure by the API server's own words for it, which come first, then by its reason, then by its code
// the message is only searched for those fixed words, never kept
func statusClass(s metav1.Status) string {
	m := strings.ToLower(s.Message)
	best, at := "", -1
	// going through the API server's words for a webhook's failure, the first in the message decides
	for _, w := range webhookPhrases {
		if i := strings.Index(m, w.phrase); i >= 0 && (at < 0 || i < at) {
			best, at = w.class, i
		}
	}
	if best != "" {
		return best
	}
	// checking the reason, then the code
	switch s.Reason {
	case metav1.StatusReasonForbidden:
		return "forbidden"
	case metav1.StatusReasonUnauthorized:
		return "unauthorized"
	case metav1.StatusReasonNotFound:
		return "not found"
	case metav1.StatusReasonAlreadyExists:
		return "already exists"
	case metav1.StatusReasonConflict:
		return "conflict"
	case metav1.StatusReasonGone, metav1.StatusReasonExpired:
		return "expired"
	case metav1.StatusReasonInvalid:
		return "invalid"
	case metav1.StatusReasonBadRequest:
		return "bad request"
	case metav1.StatusReasonMethodNotAllowed:
		return "not allowed"
	case metav1.StatusReasonNotAcceptable:
		return "not acceptable"
	case metav1.StatusReasonUnsupportedMediaType:
		return "unsupported media type"
	case metav1.StatusReasonRequestEntityTooLarge:
		return "too large"
	case metav1.StatusReasonTooManyRequests:
		return "throttled"
	case metav1.StatusReasonTimeout, metav1.StatusReasonServerTimeout:
		return "timeout"
	case metav1.StatusReasonServiceUnavailable:
		return "unavailable"
	case metav1.StatusReasonInternalError:
		return "internal error"
	}
	switch s.Code {
	case 401:
		return "unauthorized"
	case 403:
		return "forbidden"
	case 404:
		return "not found"
	case 408, 504:
		return "timeout"
	case 409:
		return "conflict"
	case 410:
		return "expired"
	case 422:
		return "invalid"
	case 429:
		return "throttled"
	case 500:
		return "internal error"
	case 502, 503:
		return "unavailable"
	}
	return "other"
}

// transportText gives a Go error from the network as its class, and the host when theres one, never a URL's path, query or userinfo, nor a body
// invoking errclass.Transport for both, its defined in internal/errclass/errclass.go, the host then goes through Message as every name kept does
func transportText(err error) string {
	class, h := errclass.Transport(err)
	// checking if theres a host, and its a plain one
	if h = keep(h, plainHost); h != "" {
		return class + " (host " + h + ")"
	}
	return class
}

// outside tells if err is one ErrorText puts in its own form, an API server's answer, a Go error from the network, or one of SetDrift's own that wraps one
func outside(err error) (string, bool) {
	switch e := err.(type) {
	case ErrorDescriber, *describedError:
		return ErrorText(err), true
	case apierrors.APIStatus:
		// an API server's answer, its own error and not one wrapping it, as the chain is walked one error at a time
		return statusText(e.Status()), true
	}
	// checking if its an AWS SDK error, if so awsText gives its operation, status and code, its defined in cloudtext.go
	if text, ok := awsText(err); ok {
		return text, true
	}
	// checking if its a request's error, if so errclass.URL names its method and host and what it wraps, its defined in internal/errclass/errclass.go
	if ue, ok := err.(*url.Error); ok {
		return errclass.URLKept(ue, outside, keptWords), true
	}
	// invoking errclass.IsTransport, its defined in internal/errclass/errclass.go
	if errclass.IsTransport(err) {
		return transportText(err), true
	}
	return "", false
}

// Scrub takes any error and gives back its text with each error in it an API server, a webhook or the network gave in ErrorText's form, SetDrift's own wording around them kept
// the words kept go through keptWords, its defined in keptwords.go
// its what the terminal and the logs print, invoking errclass.Replace, its defined in internal/errclass/errclass.go, an error whose text isnt found in the whole is given in ErrorText's form alone
// a UUID in the text is kept only where errorUUIDs allows one, its defined in identifier.go
func Scrub(err error) string {
	// invoking errorPayloads for a word that decodes to a secret or a token cut into pieces, its defined in payload.go
	return errorUUIDs(errorPayloads(rawText(err), scrubKeys(err)))
}

// rawText is the error's text with nothing made safe, as errclass.ReplaceKept gives it, so an Error method that panics or a chain without end is named by its type alone
// its only read for the pieces of a token cut into pieces, to hide them in the text made safe, never printed
func rawText(err error) string {
	return errclass.ReplaceKept(err, func(error) (string, bool) { return "", false }, func(s string) string { return s })
}

// scrubKeys is Scrub before errorUUIDs, the words judged as every key judge judges them, so the judges can be held to agree
func scrubKeys(err error) string {
	return errclass.ReplaceKept(err, outside, keptWords)
}

// ScrubHiding is Scrub with hide run on the words kept before they're made safe, like a KeyHider's Hide, so a key in them comes out as its stand-in rather than cut by the shapes keptWords takes out
// what describe gives, an API server's answer or a network error, isnt run through hide, so the caller hides the whole after too
func ScrubHiding(err error, hide func(string) string) string {
	return errorUUIDs(errorPayloads(rawText(err), errclass.ReplaceKept(err, outside, func(s string) string { return keptWords(hide(s)) })))
}

// Hides tells if hide changes an error's own text, which Scrub may have changed already, the text is only compared, never given back
func Hides(err error, hide func(string) string) bool {
	raw := rawText(err)
	return hide(raw) != raw
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
