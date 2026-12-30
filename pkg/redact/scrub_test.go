package redact

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
)

// leakyType is an error of a type Scrub doesnt know, its text is what was sent
type leakyType struct{ sent string }

func (e *leakyType) Error() string { return "answer: " + e.sent }

// check Scrub keeps SetDrift's words and each outside error in its form, through Kubernetes' aggregate, both halves of a join, an unknown type and an AWS error, a made-up value planted in each never showing
func TestScrubShapes(t *testing.T) {
	webhook := status(500, metav1.StatusReasonInternalError, `failed calling webhook "audit.acme.io": token=made-up-s1`, nil)
	aws := &smithy.OperationError{ServiceID: "S3", OperationName: "PutObject", Err: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 403}},
		Err:      &smithy.GenericAPIError{Code: "AccessDenied", Message: "token=made-up-s2"},
	}}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"aggregate":    {fmt.Errorf("applying: %w", utilerrors.NewAggregate([]error{webhook, &leakyType{"token=made-up-s3"}})), "applying: [webhook failed (HTTP 500 InternalError; webhook audit.acme.io), error (redact.leakyType)]"},
		"join":         {errors.Join(webhook, fmt.Errorf("second: %w", &leakyType{"token=made-up-s4"})), "webhook failed (HTTP 500 InternalError; webhook audit.acme.io)\nsecond: error (redact.leakyType)"},
		"unknown":      {fmt.Errorf("reading: %w", &leakyType{"token=made-up-s5"}), "reading: error (redact.leakyType)"},
		"aws":          {fmt.Errorf("uploading: %w", aws), "uploading: AWS S3 PutObject returned HTTP 403 AccessDenied"},
		"aws no reply": {&smithy.OperationError{ServiceID: "S3", OperationName: "PutObject", Err: &leakyType{"token=made-up-s6"}}, "AWS S3 PutObject: error (redact.leakyType)"},
		"url":          {fmt.Errorf("sending: %w", &url.Error{Op: "Post", URL: "https://ingest.acme.test/v1?token=made-up-s9", Err: &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 443}, Err: errors.New("made-up-s10")}}), "sending: Post ingest.acme.test: dial"},
		"aws odd code": {&smithy.GenericAPIError{Code: "token=made-up-s7", Message: "token=made-up-s8"}, "AWS returned an error"},
	} {
		got := Scrub(c.err)
		if got != c.want {
			t.Errorf("%s: Scrub = %q, want %q", name, got, c.want)
		}
		// checking ErrorText gives an AWS error the same form, as the snapshot keeps it
		if strings.HasPrefix(name, "aws") {
			if et := ErrorText(c.err); !strings.HasSuffix(c.want, et) {
				t.Errorf("%s: ErrorText = %q, want the end of %q", name, et, c.want)
			}
		}
		if strings.Contains(got, "made-up") {
			t.Errorf("%s: a made-up value kept: %q", name, got)
		}
	}
}

// check CloudText keeps a plain code and drops one that isnt
func TestCloudText(t *testing.T) {
	for _, c := range []struct {
		status     int
		code, want string
	}{
		{403, "AuthorizationFailed", "Azure returned HTTP 403 AuthorizationFailed"},
		{403, "Authorization failed: token=made-up-c1", "Azure returned HTTP 403"},
		{0, "", "Azure returned an error"},
	} {
		if got := CloudText("Azure", c.status, c.code); got != c.want {
			t.Errorf("CloudText(%d, %q) = %q, want %q", c.status, c.code, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
