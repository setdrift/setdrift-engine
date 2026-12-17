// keeps the agent's signing key, certificate and snapshot chain in the Secret setdrift-agent-key, which the agent creates itself so GitOps tools leave it alone

package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

// the keys of the Secret's data, none of them is ever logged
const (
	keyPrivate   = "ed25519.key"
	keyCreated   = "key-created"
	keyCert      = "tls.crt"
	keyCA        = "ca.crt"
	keyClusterID = "cluster-id"
	keyOrgID     = "org-id"
	keySequence  = "sequence"
	keyPrevious  = "previous-sha256"
)

// State is what the agent keeps between runs
type State struct {
	// the signing key, which is also the client certificate's key
	Key ed25519.PrivateKey
	// when the key was made, for rotation
	KeyCreated time.Time
	// the client certificate and the ingest CA, PEM, empty before enrollment
	Cert, CA []byte
	// what ingest enrolled the agent as
	ClusterID, OrgID string
	// the last snapshot's sequence number and hex SHA-256
	Sequence uint64
	Previous string
}

// Store loads and saves the agent's state
type Store interface {
	// Load gives back the saved state, with a new key when there was none
	Load(ctx context.Context, now time.Time) (*State, error)
	// Save keeps the state
	Save(ctx context.Context, s *State) error
}

// NewKey gives back a new Ed25519 signing key
func NewKey() (ed25519.PrivateKey, error) {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	return k, err
}

// SecretStore keeps the state in one Secret in the agent's namespace, the chart's Role allows get, create and update on it only
type SecretStore struct {
	// the Secrets client for the agent's namespace
	Secrets corev1client.SecretInterface
	// the Secret's name, setdrift-agent-key
	Name string

	mu sync.Mutex
	// the Secret as last read or written, its resourceVersion guards against two agents writing at once
	last *corev1.Secret
}

// Load reads the Secret, creating it with a new key when it isnt there
func (s *SecretStore) Load(ctx context.Context, now time.Time) (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.Secrets.Get(ctx, s.Name, metav1.GetOptions{})
	// checking if the Secret doesnt exist, if so this is the agent's first run and it makes its key
	if apierrors.IsNotFound(err) {
		key, err := NewKey()
		if err != nil {
			return nil, err
		}
		st := &State{Key: key, KeyCreated: now}
		sec = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: s.Name, Labels: map[string]string{"app.kubernetes.io/name": "setdrift-agent", "app.kubernetes.io/managed-by": "setdrift-agent"}},
			Type:       corev1.SecretTypeOpaque,
			Data:       encodeState(st),
		}
		if s.last, err = s.Secrets.Create(ctx, sec, metav1.CreateOptions{}); err != nil {
			return nil, fmt.Errorf("creating Secret %s: %w", s.Name, err)
		}
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", s.Name, err)
	}
	st, err := decodeState(sec.Data)
	if err != nil {
		return nil, fmt.Errorf("Secret %s: %w", s.Name, err)
	}
	s.last = sec
	return st, nil
}

// Save writes the state into the Secret, failing if someone else changed it since it was read
func (s *SecretStore) Save(ctx context.Context, st *State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return errors.New("state was saved before it was loaded")
	}
	sec := s.last.DeepCopy()
	sec.Data = encodeState(st)
	out, err := s.Secrets.Update(ctx, sec, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("updating Secret %s: %w", s.Name, err)
	}
	s.last = out
	return nil
}

// encodeState takes the state and gives back the Secret's data
func encodeState(st *State) map[string][]byte {
	der, _ := x509.MarshalPKCS8PrivateKey(st.Key)
	d := map[string][]byte{
		keyPrivate:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
		keyCreated:  []byte(st.KeyCreated.UTC().Format(time.RFC3339)),
		keySequence: []byte(strconv.FormatUint(st.Sequence, 10)),
		keyPrevious: []byte(st.Previous),
	}
	// the enrollment values exist only after enrollment
	for k, v := range map[string][]byte{keyCert: st.Cert, keyCA: st.CA, keyClusterID: []byte(st.ClusterID), keyOrgID: []byte(st.OrgID)} {
		if len(v) > 0 {
			d[k] = v
		}
	}
	return d
}

// decodeState takes the Secret's data and gives back the state, the error never quotes a value
func decodeState(d map[string][]byte) (*State, error) {
	block, _ := pem.Decode(d[keyPrivate])
	if block == nil {
		return nil, fmt.Errorf("%s is not a PEM private key", keyPrivate)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s is not a PKCS #8 private key", keyPrivate)
	}
	key, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s is not an Ed25519 key", keyPrivate)
	}
	st := &State{Key: key, Cert: d[keyCert], CA: d[keyCA], ClusterID: string(d[keyClusterID]), OrgID: string(d[keyOrgID]), Previous: string(d[keyPrevious])}
	// a missing or unreadable time or sequence starts over rather than stopping the agent, ingest records the gap
	st.KeyCreated, _ = time.Parse(time.RFC3339, string(d[keyCreated]))
	st.Sequence, _ = strconv.ParseUint(string(d[keySequence]), 10, 64)
	return st, nil
}

// MemoryStore keeps the state in memory, for tests and for running the agent outside a cluster
type MemoryStore struct {
	mu sync.Mutex
	st *State
}

// Load gives back the state, with a new key on the first call
func (m *MemoryStore) Load(_ context.Context, now time.Time) (*State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.st == nil {
		key, err := NewKey()
		if err != nil {
			return nil, err
		}
		m.st = &State{Key: key, KeyCreated: now}
	}
	c := *m.st
	return &c, nil
}

// Save keeps a copy of the state
func (m *MemoryStore) Save(_ context.Context, st *State) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *st
	m.st = &c
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
