// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
// checks each cloud provider's documented key form against the pattern table, so a narrowed pattern fails here
// every key is made up and built at run time, so none is written whole in this file

package redact

import (
	"strings"
	"testing"
)

// check that each documented form is found as its own kind and a wrong length isnt
// a short shared access key is still found by its name, as a password in a config file
func TestCloudKeyShapes(t *testing.T) {
	// invoking strings.Repeat to build a made up body of n characters
	body := func(n int) string { return strings.Repeat("Q7ZK2XVW9M", 10)[:n] }
	// AWS access key IDs start AKIA, or ASIA for temporary ones, and its examples are 20 characters
	// https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_identifiers.html#identifiers-unique-ids
	// https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_access-keys.html
	aws := "an AWS access key"
	// Google API keys start AIza, its sample keys are 39 characters
	// https://firebase.google.com/docs/projects/api-keys
	google := "a Google API key"
	// Azure storage account keys are 512 bits, 86 base64 characters and ==
	// https://learn.microsoft.com/en-us/azure/storage/common/storage-account-keys-manage
	storage := "an Azure storage account key"
	// Azure shared access keys are 256 bits, 43 base64 characters and =
	// https://learn.microsoft.com/en-us/azure/service-bus-messaging/service-bus-sas
	// the SDKs read a connection string's key names in any case, strings.EqualFold in Go and OrdinalIgnoreCase in .NET
	// https://github.com/Azure/azure-sdk-for-go/blob/main/sdk/messaging/azservicebus/internal/conn/conn.go
	// https://github.com/Azure/azure-sdk-for-net/blob/main/sdk/servicebus/Azure.Messaging.ServiceBus/src/Primitives/ServiceBusConnectionStringProperties.cs
	shared := "an Azure shared access key"
	sas := body(43) + "="
	// HTTP authentication scheme names are read in any case
	// https://www.rfc-editor.org/rfc/rfc9110#section-11.1
	bearer, basic := "a bearer token", "a basic auth credential"
	// made up user and password pair, base64 encoded
	pair := "c2hvcDpRN3pLMnhWdzlt"
	// a connection string's password keyword, in the cases its written in
	dsn := "a connection string with a password"
	for name, c := range map[string]struct{ value, want string }{
		"AWS long term":        {"AKIA" + body(16), aws},
		"AWS temporary":        {"ASIA" + body(16), aws},
		"AWS one short":        {"AKIA" + body(15), ""},
		"AWS one long":         {"AKIA" + body(17), ""},
		"Google":               {"AIza" + body(35), google},
		"Google one short":     {"AIza" + body(34), ""},
		"storage":              {"AccountKey=" + body(86) + "==", storage},
		"storage one short":    {"AccountKey=" + body(85) + "==", ""},
		"storage one long":     {"AccountKey=" + body(87) + "==", ""},
		"shared":               {"SharedAccessKey=" + sas, shared},
		"shared lower":         {"sharedaccesskey=" + sas, shared},
		"shared upper":         {"SHAREDACCESSKEY=" + sas, shared},
		"shared camel":         {"sharedAccessKey=" + sas, shared},
		"shared too short":     {"SharedAccessKey=" + body(39), "a password in a config file"},
		"bearer":               {"Bearer " + body(32), bearer},
		"bearer lower":         {"bearer " + body(32), bearer},
		"basic":                {"Basic " + pair, basic},
		"basic lower":          {"basic " + pair, basic},
		"password keyword":     {"Server=db;Password=" + body(12), dsn},
		"password lower":       {"server=db;password=" + body(12), dsn},
		"password short upper": {"Server=db;PWD=" + body(12), dsn},
	} {
		t.Run(name, func(t *testing.T) {
			// invoking matchValue, which reads the pattern table
			if got := matchValue(c.value); got != c.want {
				t.Errorf("found %q, want %q", got, c.want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
