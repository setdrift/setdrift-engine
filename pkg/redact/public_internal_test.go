// checks the object identifiers hidesPrivateKey matches an encrypted key's algorithm by, against what asn1 writes for them

package redact

import (
	"bytes"
	"encoding/asn1"
	"testing"
)

// check that oidPKCS5 and oidPKCS12 are the DER bytes of PKCS#5's and PKCS#12's password-based encryption
func TestEncryptedKeyOIDs(t *testing.T) {
	for want, oid := range map[string]asn1.ObjectIdentifier{string(oidPKCS5): {1, 2, 840, 113549, 1, 5}, string(oidPKCS12): {1, 2, 840, 113549, 1, 12, 1}} {
		b, err := asn1.Marshal(oid)
		if err != nil {
			t.Fatal(err)
		}
		// the bytes after the tag and length
		if !bytes.Equal(b[2:], []byte(want)) {
			t.Errorf("%v is % x in DER, the table has % x", oid, b[2:], want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
