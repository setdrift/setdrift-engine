// cuts what a server sent out of the error text net/http, textproto and http2 give for an answer they couldnt parse

package uplink

import "strings"

// quotingPrefixes start the errors in net/http, net/textproto and net/http's http2 that quote bytes the server or a proxy sent, a header line, a status line, a header name or value, or GOAWAY debug data
// Go 1.27: textproto reader.go, http response.go, transfer.go and client.go through badStringError and fmt, http2 errors.go and transport.go
var quotingPrefixes = []string{
	// textproto
	"malformed MIME header line: ",
	"malformed MIME header initial line: ",
	"malformed MIME header: missing colon: ",
	"short response: ",
	"invalid response code: ",
	"unexpected multi-line response: ",
	// http
	"malformed HTTP response ",
	"malformed HTTP status code ",
	"malformed HTTP version ",
	"invalid empty Content-Length ",
	"bad Content-Length ",
	"multiple Content-Length headers; got ",
	"bad trailer key ",
	"invalid Trailer key ",
	"too many transfer encodings: ",
	"unsupported transfer encoding: ",
	"failed to parse Location header ",
	// http2
	"invalid pseudo-header ",
	"duplicate pseudo-header ",
	"invalid header field name ",
	"invalid header field value for ",
	"debug=",
}

// CutQuoted gives back an error's text with everything after the first of quotingPrefixes left out, so a token in what the server sent never reaches a log or health, whatever its shape
func CutQuoted(text string) string {
	cut := -1
	for _, p := range quotingPrefixes {
		if i := strings.Index(text, p); i >= 0 && (cut < 0 || i+len(p) < cut) {
			cut = i + len(p)
		}
	}
	if cut < 0 {
		return text
	}
	return text[:cut] + "(what the server sent, left out)"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
