// gives a cloud's API error as structure alone, the HTTP status, the service's error code and the operation, never the message the service sent
// the code says what to fix, like AuthorizationFailed or AccessDenied, without carrying the service's free text

package redact

import (
	"errors"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strconv"

	"github.com/aws/smithy-go"
)

// plainCode is the shape of a service's error code kept, like AuthorizationFailed, PERMISSION_DENIED or AccessDenied
var plainCode = workcount.MustCompile(`^[A-Za-z][A-Za-z0-9_.]{0,63}$`)

// CloudText takes a cloud's name, an HTTP status and the service's error code, and gives back what a cloud's error keeps, like Azure returned HTTP 403 AuthorizationFailed
// the code is kept only when its a plain one, a status of 0 is left out
func CloudText(cloud string, status int, code string) string {
	out := cloud + " returned"
	if status != 0 {
		out += " HTTP " + strconv.Itoa(status)
	}
	// checking if the code has a plain shape, if so its kept, through Message as every name kept is
	if c := keep(code, plainCode.Std()); c != "" {
		out += " " + c
	}
	if out == cloud+" returned" {
		return cloud + " returned an error"
	}
	return out
}

// awsText gives an AWS SDK error as its service and operation, then its HTTP status and error code, never its message
// like AWS S3 PutObject returned HTTP 403 AccessDenied, and an operation's error that wraps no answer, like a dial that failed, keeps what it wraps in Scrub's form
func awsText(err error) (string, bool) {
	switch e := err.(type) {
	case *smithy.OperationError:
		op := "AWS"
		// checking if the service and operation are plain names, if so they say what was asked
		if s, o := keep(e.ServiceID, plainCode.Std()), keep(e.OperationName, plainCode.Std()); s != "" && o != "" {
			op = "AWS " + s + " " + o
		}
		// invoking awsAnswer for the status and code, its defined below
		if st, code, ok := awsAnswer(e.Err); ok {
			return CloudText(op, st, code), true
		}
		return op + ": " + Scrub(e.Err), true
	case smithy.APIError:
		st, code, _ := awsAnswer(err)
		return CloudText("AWS", st, code), true
	}
	return "", false
}

// awsAnswer gives the HTTP status and the service's error code in an AWS SDK error's chain, and whether the service answered at all
func awsAnswer(err error) (int, string, bool) {
	var status interface{ HTTPStatusCode() int }
	var api smithy.APIError
	st, code := 0, ""
	// checking if theres an HTTP answer in the chain, if so its status is kept
	if errors.As(err, &status) {
		st = status.HTTPStatusCode()
	}
	// checking if the service answered with an error code
	if errors.As(err, &api) {
		code = api.ErrorCode()
	}
	return st, code, st != 0 || code != ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
