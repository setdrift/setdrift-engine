package redact

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// status makes an API server's error with a message and the rest of its status
func status(code int32, reason metav1.StatusReason, msg string, details *metav1.StatusDetails) error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: code, Reason: reason, Message: msg, Details: details}}
}

// check ErrorText keeps an API server's error as its class and structure alone, whatever its message holds, each value made up
// every form the review found a pattern missed is in a message here, and none of it shows, as the message is never kept
func TestErrorTextStatus(t *testing.T) {
	leaks := []string{
		`[{"name":"DB_PASSWORD","value":"made-up-1"}]`, "AccountKey=made-up-2", "&quot;password&quot;:&quot;made-up-3&quot;",
		`\\\"token\\\":\\\"made-up-4\\\"`, `\u0022secret\u0022:\u0022made-up-5\u0022`, "mysql -pmade-up-6", "password：made-up-7",
		"password:\nmade-up-8", "password%253Dmade-up-9",
	}
	for _, leak := range leaks {
		for name, c := range map[string]struct {
			err  error
			want string
		}{
			"webhook": {status(500, metav1.StatusReasonInternalError, `Internal error occurred: failed calling webhook "audit.acme.io": `+leak, nil),
				"webhook failed (HTTP 500 InternalError; webhook audit.acme.io)"},
			"denied": {status(400, metav1.StatusReasonBadRequest, `admission webhook "policy.acme.io" denied the request: `+leak, nil),
				"webhook denied (HTTP 400 BadRequest; webhook policy.acme.io)"},
			"policy": {status(422, metav1.StatusReasonInvalid, `deployments.apps "web" is forbidden: ValidatingAdmissionPolicy 'require-labels' with binding 'require-labels-shop' denied request: `+leak, nil),
				"invalid (HTTP 422 Invalid; policy require-labels binding require-labels-shop)"},
			"rbac": {apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "db", errors.New(`User "system:serviceaccount:shop:web" cannot get resource "secrets" in API group "" in the namespace "shop": `+leak)),
				"forbidden (HTTP 403 Forbidden; secrets db; cannot get secrets in namespace shop)"},
			"rbac cluster": {apierrors.NewForbidden(schema.GroupResource{Group: "shop.acme.io", Resource: "widgets"}, "", errors.New(`User "x" cannot list resource "widgets" in API group "shop.acme.io" at the cluster scope: `+leak)),
				"forbidden (HTTP 403 Forbidden; widgets.shop.acme.io; cannot list widgets.shop.acme.io at the cluster scope)"},
			"rbac sub": {status(403, metav1.StatusReasonForbidden, `pods "web" is forbidden: User "x" cannot create resource "pods/exec" in API group "" in the namespace "shop"`, nil),
				"forbidden (HTTP 403 Forbidden; cannot create pods/exec in namespace shop)"},
			"webhook leak name": {status(400, metav1.StatusReasonBadRequest, `admission webhook "`+leak+`" denied the request`, nil),
				"webhook denied (HTTP 400 BadRequest)"},
			"conversion": {status(500, metav1.StatusReasonInternalError, `conversion webhook for shop.acme.io/v1, Kind=Cart failed: `+leak, nil),
				"conversion failed (HTTP 500 InternalError)"},
			"forbidden": {apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "db", errors.New(leak)),
				"forbidden (HTTP 403 Forbidden; secrets db)"},
			"invalid": {apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "web", field.ErrorList{
				field.Invalid(field.NewPath("spec", "template", "spec", "containers").Index(0).Child("env"), leak, leak),
				field.Required(field.NewPath("spec", "selector"), leak)}),
				"invalid (HTTP 422 Invalid; Deployment.apps web; fields spec.template.spec.containers[0].env, spec.selector)"},
			"timeout":     {apierrors.NewTimeoutError(leak, 1), "timeout (HTTP 504 Timeout)"},
			"unavailable": {apierrors.NewServiceUnavailable(leak), "unavailable (HTTP 503 ServiceUnavailable)"},
			"odd reason": {status(500, metav1.StatusReason("Made up: "+leak), leak, &metav1.StatusDetails{Name: leak, Kind: leak}),
				"internal error (HTTP 500)"},
		} {
			got := ErrorText(fmt.Errorf("listing: %w", c.err))
			if got != c.want {
				t.Errorf("%s with %q: ErrorText = %q, want %q", name, leak, got, c.want)
			}
		}
	}
}

// check refusedBy reads only the API server's own sentence at the start of the message, so a webhook's or policy's free-text reason cant pass for a policy, a webhook or an RBAC refusal
// and each name it reads is dropped when it has a credential's shape, a long hex run or a value pattern, never for a word like password or token in a name, each value made up
func TestRefusedBy(t *testing.T) {
	hex := "3f9a0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b"
	for name, c := range map[string]struct{ msg, want string }{
		"injected policy":     {`admission webhook "policy.acme.io" denied the request: deployments.apps "web" is forbidden: ValidatingAdmissionPolicy 'made-up-p1' with binding 'b' denied request`, "webhook policy.acme.io"},
		"injected rbac":       {`admission webhook "policy.acme.io" denied the request: x "y" is forbidden: User "u" cannot list resource "made-up-r1" in API group "" in the namespace "made-up-n1"`, "webhook policy.acme.io"},
		"policy not first":    {`denied: deployments.apps "web" is forbidden: ValidatingAdmissionPolicy 'made-up-p2' with binding 'b' denied request`, ""},
		"rbac not first":      {`custom check: User "u" cannot get resource "made-up-r2" in API group "" in the namespace "shop"`, ""},
		"webhook not first":   {`the reason: admission webhook "made-up-w1" denied the request`, ""},
		"failed not first":    {`the reason: failed calling webhook "made-up-w3": x`, ""},
		"rbac after words":    {`denied by policy: x "y" is forbidden: User "u" cannot get resource "made-up-r3" in API group "" in the namespace "shop"`, ""},
		"webhook credential":  {`admission webhook "AKIA` + `Z7Q3MADEUP000001" denied the request`, ""},
		"ns token in a word":  {`x "y" is forbidden: User "u" cannot get resource "secrets" in API group "" in the namespace "bigtoken-shop"`, "cannot get secrets in namespace bigtoken-shop"},
		"failed webhook":      {`Internal error occurred: failed calling webhook "audit.acme.io": token=made-up-w2`, "webhook audit.acme.io"},
		"forbidden webhook":   {`pods "web" is forbidden: admission webhook "policy.acme.io" denied the request: no`, "webhook policy.acme.io"},
		"webhook hex":         {`admission webhook "` + hex + `" denied the request`, ""},
		"policy hex":          {`deployments.apps "web" is forbidden: ValidatingAdmissionPolicy '` + hex + `' with binding 'b' denied request`, ""},
		"policy shape":        {`deployments.apps "web" is forbidden: ValidatingAdmissionPolicy 'a=made-up-p3' with binding 'b' denied request`, ""},
		"binding password":    {`deployments.apps "web" is forbidden: MutatingAdmissionPolicy 'labels' with binding 'hunter2-password-fake' denied request`, "policy labels binding hunter2-password-fake"},
		"binding shape":       {`deployments.apps "web" is forbidden: ValidatingAdmissionPolicy 'labels' with binding 'b=made-up-p4' denied request`, "policy labels"},
		"rbac resource":       {`x "y" is forbidden: User "u" cannot get resource "` + hex + `" in API group "" in the namespace "shop"`, ""},
		"rbac resource shape": {`x "y" is forbidden: User "u" cannot get resource "Made=up" in API group "" in the namespace "shop"`, ""},
		"rbac verb":           {`x "y" is forbidden: User "u" cannot ` + strings.Repeat("a", 32) + ` resource "secrets" in API group "" in the namespace "shop"`, ""},
		"rbac group":          {`x "y" is forbidden: User "u" cannot get resource "widgets" in API group "a=made-up-g1" in the namespace "shop"`, ""},
		"rbac group token":    {`x "y" is forbidden: User "u" cannot get resource "widgets" in API group "token.acme.io" in the namespace "shop"`, "cannot get widgets.token.acme.io in namespace shop"},
		"rbac ns secret":      {`x "y" is forbidden: User "u" cannot get resource "secrets" in API group "" in the namespace "my-secret-ns"`, "cannot get secrets in namespace my-secret-ns"},
		"rbac ns shape":       {`x "y" is forbidden: User "u" cannot get resource "secrets" in API group "" in the namespace "a=made-up-n2"`, "cannot get secrets"},
		"rbac cluster":        {`widgets.shop.acme.io is forbidden: User "u" cannot list resource "widgets" in API group "shop.acme.io" at the cluster scope`, "cannot list widgets.shop.acme.io at the cluster scope"},
	} {
		if got := refusedBy(c.msg); got != c.want {
			t.Errorf("%s: refusedBy = %q, want %q", name, got, c.want)
		}
	}
}

// check a name the details give is kept unless it reads as a credential, and a name a webhook's text uses never makes the class
func TestErrorTextNames(t *testing.T) {
	err := apierrors.NewNotFound(schema.GroupResource{Group: "shop.acme.io", Resource: "widgets"}, "webhook-certs")
	if got := ErrorText(err); got != "not found (HTTP 404 NotFound; widgets.shop.acme.io webhook-certs)" {
		t.Errorf("ErrorText = %q", got)
	}
	err = apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "ghp_"+strings.Repeat("a1B2", 9), errors.New("no"))
	if got := ErrorText(err); strings.Contains(got, "a1B2") || !strings.HasPrefix(got, "forbidden (HTTP 403 Forbidden; secrets") {
		t.Errorf("a credential-like name kept: %q", got)
	}
}

// check a Go transport error keeps its class and host alone, never the URL's userinfo, path or query
func TestErrorTextTransport(t *testing.T) {
	u := "https://shop:made-up-pass" + "@" + "api.shop.example:6443/api/v1/secrets?token=made-up-tok"
	dial := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 6443}, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"refused":   {&url.Error{Op: "Get", URL: u, Err: dial}, "refused (host api.shop.example:6443)"},
		"dial":      {&net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 6443}, Err: errors.New("made-up-dial")}, "dial (host 10.0.0.1:6443)"},
		"dns":       {&url.Error{Op: "Get", URL: u, Err: &net.DNSError{Err: "no such host made-up-dns", Name: "api.shop.example"}}, "dns (host api.shop.example:6443)"},
		"bare dns":  {&net.DNSError{Err: "no such host", Name: "api.shop.example"}, "dns (host api.shop.example)"},
		"tls":       {&url.Error{Op: "Get", URL: u, Err: x509.UnknownAuthorityError{}}, "tls (host api.shop.example:6443)"},
		"i/o":       {&url.Error{Op: "Get", URL: u, Err: &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}}, "timeout (host api.shop.example:6443)"},
		"deadline":  {context.DeadlineExceeded, "timeout"},
		"canceled":  {fmt.Errorf("made-up-ctx: %w", context.Canceled), "canceled"},
		"reset":     {&url.Error{Op: "Get", URL: u, Err: syscall.ECONNRESET}, "connection reset (host api.shop.example:6443)"},
		"bad url":   {&url.Error{Op: "Get", URL: "::made-up-url", Err: errors.New("x")}, "other"},
		"unknown":   {errors.New("password=made-up-other"), "other"},
		"described": {Described(errors.New("password=made-up-d")), "other"},
	} {
		got := ErrorText(c.err)
		if got != c.want {
			t.Errorf("%s: ErrorText = %q, want %q", name, got, c.want)
		}
		if strings.Contains(got, "made-up") {
			t.Errorf("%s: ErrorText kept text: %q", name, got)
		}
	}
	// checking Described keeps the error underneath for errors.Is and the API checks
	err := Described(apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("made-up")))
	if !apierrors.IsForbidden(fmt.Errorf("x: %w", err)) || err.Error() != "forbidden (HTTP 403 Forbidden; secrets)" || Described(nil) != nil || ErrorText(nil) != "" {
		t.Errorf("Described = %q", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
