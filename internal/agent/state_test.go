// tests that the state survives its trip through the Secret's data, and the watch filter that keeps status updates from counting as changes

package agent

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// check that the Secret store creates the Secret with a key on first load and keeps the chain on save
func TestSecretStore(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1765900000, 0).UTC()
	cs := fake.NewClientset()
	s := &SecretStore{Secrets: cs.CoreV1().Secrets("setdrift-agent"), Name: "setdrift-agent-key"}
	st, err := s.Load(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	st.Sequence, st.Previous, st.ClusterID, st.OrgID, st.Cert = 3, "abc", "cl-acme", "org-acme", []byte("cert")
	if err := s.Save(ctx, st); err != nil {
		t.Fatal(err)
	}
	s2 := &SecretStore{Secrets: cs.CoreV1().Secrets("setdrift-agent"), Name: "setdrift-agent-key"}
	back, err := s2.Load(ctx, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !back.Key.Equal(st.Key) || back.Sequence != 3 || back.Previous != "abc" || back.ClusterID != "cl-acme" || back.OrgID != "org-acme" ||
		string(back.Cert) != "cert" || !back.KeyCreated.Equal(now) {
		t.Fatalf("state changed on the way through the Secret")
	}
	sec, _ := cs.CoreV1().Secrets("setdrift-agent").Get(ctx, "setdrift-agent-key", metav1.GetOptions{})
	if sec.Labels["app.kubernetes.io/managed-by"] != "setdrift-agent" {
		t.Fatalf("labels %v", sec.Labels)
	}
}

// check which updates count as changes
func TestChanged(t *testing.T) {
	meta := func(gen int64, rv string, labels map[string]string) *metav1.PartialObjectMetadata {
		return &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Generation: gen, ResourceVersion: rv, Labels: labels}}
	}
	cases := []struct {
		name     string
		old, cur any
		want     bool
	}{
		{"status only", meta(2, "1", nil), meta(2, "2", nil), false},
		{"spec", meta(2, "1", nil), meta(3, "2", nil), true},
		{"labels", meta(2, "1", nil), meta(2, "2", map[string]string{"app": "web"}), true},
		{"no generation, like a ConfigMap", meta(0, "1", nil), meta(0, "2", nil), true},
		{"resync", meta(0, "1", nil), meta(0, "1", nil), false},
	}
	for _, c := range cases {
		if got := changed(c.old, c.cur); got != c.want {
			t.Errorf("%s: changed %v, want %v", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
