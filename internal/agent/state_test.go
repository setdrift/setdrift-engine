// tests that the state survives its trip through the Secret's data, and the watch filter that keeps status updates from counting as changes

package agent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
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

// rvClientset gives back a fake clientset whose Secret updates check the resourceVersion as the API server does, and a switch that makes the next update land but lose its reply
func rvClientset(t *testing.T) (*fake.Clientset, *bool) {
	t.Helper()
	cs := fake.NewClientset()
	gvr := corev1.SchemeGroupVersion.WithResource("secrets")
	rv := 0
	loseReply := false
	cs.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		u := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
		cur, err := cs.Tracker().Get(gvr, u.Namespace, u.Name)
		if err != nil {
			return true, nil, err
		}
		if cur.(*corev1.Secret).ResourceVersion != u.ResourceVersion {
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), u.Name, errors.New("the object has been modified"))
		}
		n := u.DeepCopy()
		rv++
		n.ResourceVersion = strconv.Itoa(rv)
		if err := cs.Tracker().Update(gvr, n, u.Namespace); err != nil {
			return true, nil, err
		}
		if loseReply {
			loseReply = false
			return true, nil, apierrors.NewTimeoutError("the reply was lost", 1)
		}
		return true, n, nil
	})
	return cs, &loseReply
}

// check that a save goes through after someone labels the Secret, after a write whose reply was lost, and after the Secret was deleted
// and that data changed by another writer is never written over
func TestSecretStoreRecovers(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1765900000, 0).UTC()
	cs, loseReply := rvClientset(t)
	secrets := cs.CoreV1().Secrets("setdrift-agent")
	s := &SecretStore{Secrets: secrets, Name: "setdrift-agent-key"}
	st, err := s.Load(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	save := func(seq uint64) error {
		st.Sequence, st.Previous = seq, fmt.Sprintf("hash-%d", seq)
		return s.Save(ctx, st)
	}
	if err := save(1); err != nil {
		t.Fatal(err)
	}
	// someone labels the Secret
	sec, _ := secrets.Get(ctx, "setdrift-agent-key", metav1.GetOptions{})
	sec.Labels["team"] = "shop"
	if _, err := secrets.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := save(2); err != nil {
		t.Fatalf("save after a label: %v", err)
	}
	// a write lands but its reply is lost, then the next one must go through
	*loseReply = true
	if err := save(3); err == nil {
		t.Fatal("a lost reply was not reported")
	}
	if err := save(4); err != nil {
		t.Fatalf("save after a lost reply: %v", err)
	}
	// the Secret is deleted while the agent runs
	if err := secrets.Delete(ctx, "setdrift-agent-key", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := save(5); err != nil {
		t.Fatalf("save after a delete: %v", err)
	}
	back, err := (&SecretStore{Secrets: secrets, Name: "setdrift-agent-key"}).Load(ctx, now)
	if err != nil || back.Sequence != 5 || !back.Key.Equal(st.Key) {
		t.Fatalf("state after recovery: %v %+v", err, back)
	}
	if sec, _ := secrets.Get(ctx, "setdrift-agent-key", metav1.GetOptions{}); sec.Labels["app.kubernetes.io/managed-by"] != "setdrift-agent" {
		t.Fatalf("labels after a delete %v", sec.Labels)
	}
	// a second agent writes its own sequence, which must not be written over
	other := &SecretStore{Secrets: secrets, Name: "setdrift-agent-key"}
	ost, err := other.Load(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	ost.Sequence, ost.Previous = 6, "hash-other"
	if err := other.Save(ctx, ost); err != nil {
		t.Fatal(err)
	}
	if err := save(6); err == nil || !strings.Contains(err.Error(), "not written over") {
		t.Fatalf("a second writer's data was written over: %v", err)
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
