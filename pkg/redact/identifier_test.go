// tests the identifier rule, which ranges of a name are a UUID or a cloud resource's ID every judge keeps, and which credentials shaped like one are still judged

package redact

import (
	"strings"
	"testing"
)

// check that identifierSpans finds each UUID, AWS resource ID and digest of an exact length, and no credential written as one
func TestIdentifierSpans(t *testing.T) {
	const uid = "0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	sha := strings.Repeat("9f86d081884c7d65", 4)
	md5 := strings.Repeat("9f86d081", 4)
	for _, c := range []struct {
		name, in string
		// ids are the identifiers it holds, in order
		ids []string
	}{
		{"bare uuid", uid, []string{uid}},
		{"upper-case uuid", strings.ToUpper(uid), []string{strings.ToUpper(uid)}},
		{"claim", "pvc-" + uid, []string{uid}},
		{"statefulset claim", "data-" + uid, []string{uid}},
		{"disk", "disk-" + uid, []string{uid}},
		{"snapshot", "snapshot-" + uid, []string{uid}},
		{"arm id", "/subscriptions/" + uid + "/resourceGroups/shop/providers/Microsoft.Compute/disks/pvc-" + uid, []string{uid, uid}},
		{"aws instance", "i-0123456789abcdef0", []string{"i-0123456789abcdef0"}},
		{"aws eni", "eni-0123456789abcdef0", []string{"eni-0123456789abcdef0"}},
		{"aws security group, short", "sg-0a1b2c3d", []string{"sg-0a1b2c3d"}},
		{"aws subnet", "subnet-0123456789abcdef0", []string{"subnet-0123456789abcdef0"}},
		{"aws volume under a domain", "ebs.csi.aws.com/vol-0123456789abcdef0", []string{"vol-0123456789abcdef0"}},
		{"two aws ids", "efs.csi.aws.com/fs-0123abcd/fsap-0123456789abcdef0", []string{"fs-0123abcd", "fsap-0123456789abcdef0"}},
		{"sha256 name", "sha256-" + sha, []string{"sha256-" + sha}},
		{"image digest", "shop@sha256:" + sha, []string{sha}},
		{"md5", "md5:" + md5, []string{md5}},
		{"checksum of md5", "checksum=" + md5, []string{md5}},
		{"digest of sha1", "digest=" + sha[:40], []string{sha[:40]}},
		{"uuid assigned to a client id", "client_id=" + uid, []string{uid}},
		{"uuid assigned to a subscription", "subscriptionId: " + uid, []string{uid}},
		// none of these is an identifier, each is judged
		{"uuid assigned to an unknown name", "x=" + uid, nil},
		{"uuid assigned to a vault secret id", "secret_id=" + uid, nil},
		{"uuid joined to a token by a dot", "token." + uid, nil},
		{"uuid assigned to a token", "token=" + uid, nil},
		{"uuid assigned to a client secret", `"client_secret": "` + uid, nil},
		{"uuid joined to a password", "password-" + uid, nil},
		{"uuid glued to hex", uid + "abcd", nil},
		{"uuid glued after a letter", "x" + uid, nil},
		{"aws id glued", "xvol-0123456789abcdef0", nil},
		{"aws id of the wrong length", "vol-0123456789abcdef", nil},
		{"aws id in capitals", "vol-0123456789ABCDEF0", nil},
		{"sha256 name of the wrong length", "sha256-" + sha[:40], nil},
		{"md5 after a digest field", "digest=" + md5, nil},
		{"md5 after a field glued to a word", "api_digest=" + md5, nil},
		{"checksum glued with a dash", "x-checksum=" + md5, nil},
		{"hex after a field that isnt a digest", "token=" + sha, nil},
		{"bare hex", sha, nil},
	} {
		var got []string
		for _, sp := range identifierSpans(c.in) {
			got = append(got, c.in[sp[0]:sp[1]])
		}
		if strings.Join(got, " ") != strings.Join(c.ids, " ") {
			t.Errorf("%s: identifierSpans(%q) = %q, want %q", c.name, c.in, got, c.ids)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
