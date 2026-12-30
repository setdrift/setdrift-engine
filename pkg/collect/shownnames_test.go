// tests that a namespace or user name holding a credential is never recorded or shown where no object of its own is, with fake values only

package collect_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// fakeToken is a fake GitLab token, a valid namespace name, built here so no scanner reads it in the source
var fakeToken = "glpat" + "-" + "acmeshopfakefake0123"

// check that an unreadable namespace and a user named by a credential stay out of the scope, the findings and the access error
func TestCredentialNamesNotShown(t *testing.T) {
	disc, dyn := fakeCluster([]apiType{namespaceType, configMapType},
		owned("v1", "Namespace", "shop", "n1", nil), owned("v1", "Namespace", fakeToken, "n2", nil),
		owned("v1", "ConfigMap", "in-shop", "c1", nil), inNamespace(owned("v1", "ConfigMap", "in-other", "c2", nil), fakeToken))
	grant(dyn, "user-"+fakeToken, "shop")
	snap, err := pipeline.New(&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Run(context.Background(), raceMeta())
	if err != nil {
		t.Fatal(err)
	}
	b, err := protojson.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), fakeToken) {
		t.Errorf("the snapshot holds the credential-shaped name")
	}
	sc := snap.GetScope()
	if strings.Join(sc.GetUnreadable(), ",") != redact.Placeholder || sc.GetIdentity() != "" {
		t.Errorf("scope unreadable %v, identity set %v", sc.GetUnreadable(), sc.GetIdentity() != "")
	}

	err = collect.CheckNamespaces(context.Background(), dyn, []string{"shop", fakeToken}, false, true)
	var nsErr *collect.NamespaceError
	if !errors.As(err, &nsErr) {
		t.Fatalf("want a NamespaceError, got %T", err)
	}
	if strings.Contains(err.Error(), fakeToken) || !strings.Contains(err.Error(), redact.Placeholder) {
		t.Errorf("the access error shows the credential-shaped name")
	}
	err = collect.CheckNamespaces(context.Background(), dyn, []string{"missing"}, false, true)
	if err == nil || strings.Contains(err.Error(), fakeToken) || !strings.Contains(err.Error(), "shop") {
		t.Errorf("the namespaces listed for a typo show the credential-shaped name, or none")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
