// keeps the agent's signing key, certificate and snapshot chain in the Secret setdrift-agent-key, which the agent creates itself so GitOps tools leave it alone

package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	keyPending   = "pending.key"
)

// State is what the agent keeps between runs
type State struct {
	// the signing key, which is also the client certificate's key
	Key ed25519.PrivateKey
	// a new key during rotation, saved before ingest certifies it and the signing key once it has
	PendingKey ed25519.PrivateKey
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
	// the data of each save tried since last whose outcome is unknown, so a write that landed but whose reply was lost is known as the agent's own
	tried []map[string][]byte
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
		if s.last, err = s.create(ctx, encodeState(st)); err != nil {
			return nil, fmt.Errorf("creating Secret %s: %w", s.Name, err)
		}
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", s.Name, err)
	}
	st, err := decodeState(sec.Data)
	if err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", s.Name, err)
	}
	s.last = sec
	return st, nil
}

// Save writes the state into the Secret
// after a conflict it reads the Secret again and retries when the data is still the agent's own, only labels or annotations changed or an earlier write landed
// data changed by anyone else, like a second agent, is never written over, and a deleted Secret is made again
func (s *SecretStore) Save(ctx context.Context, st *State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return errors.New("state was saved before it was loaded")
	}
	data := encodeState(st)
	s.tried = append(s.tried, data)
	sec := s.last.DeepCopy()
	sec.Data = data
	out, err := s.Secrets.Update(ctx, sec, metav1.UpdateOptions{})
	// checking if the Secret changed or went since it was last seen, if so its read again
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		out, err = s.retry(ctx, data)
	}
	if err != nil {
		return fmt.Errorf("updating Secret %s: %w", s.Name, err)
	}
	s.last, s.tried = out, nil
	return nil
}

// retry reads the Secret again and writes data over it when it still holds the agent's own data, or makes it again when it was deleted, the caller holds the lock
func (s *SecretStore) retry(ctx context.Context, data map[string][]byte) (*corev1.Secret, error) {
	cur, err := s.Secrets.Get(ctx, s.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return s.create(ctx, data)
	}
	if err != nil {
		return nil, err
	}
	// checking if the data is the agent's own, as last saved or as a save whose reply was lost
	own := maps.EqualFunc(cur.Data, s.last.Data, bytes.Equal) || slices.ContainsFunc(s.tried, func(d map[string][]byte) bool { return maps.EqualFunc(cur.Data, d, bytes.Equal) })
	if !own {
		return nil, errors.New("its data was changed by something other than this agent, like a second agent with the same key Secret, so it was not written over")
	}
	sec := cur.DeepCopy()
	sec.Data = data
	return s.Secrets.Update(ctx, sec, metav1.UpdateOptions{})
}

// create makes the Secret with the given data and the agent's labels
func (s *SecretStore) create(ctx context.Context, data map[string][]byte) (*corev1.Secret, error) {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: s.Name, Labels: map[string]string{"app.kubernetes.io/name": "setdrift-agent", "app.kubernetes.io/managed-by": "setdrift-agent"}},
		Type:       corev1.SecretTypeOpaque,
		Data:       data,
	}
	return s.Secrets.Create(ctx, sec, metav1.CreateOptions{})
}

// encodeState takes the state and gives back the Secret's data
func encodeState(st *State) map[string][]byte {
	d := map[string][]byte{
		keyPrivate:  encodeKey(st.Key),
		keyCreated:  []byte(st.KeyCreated.UTC().Format(time.RFC3339)),
		keySequence: []byte(strconv.FormatUint(st.Sequence, 10)),
		keyPrevious: []byte(st.Previous),
	}
	if st.PendingKey != nil {
		d[keyPending] = encodeKey(st.PendingKey)
	}
	// the enrollment values exist only after enrollment
	for k, v := range map[string][]byte{keyCert: st.Cert, keyCA: st.CA, keyClusterID: []byte(st.ClusterID), keyOrgID: []byte(st.OrgID)} {
		if len(v) > 0 {
			d[k] = v
		}
	}
	return d
}

// encodeKey takes an Ed25519 key and gives back its PKCS #8 PEM
func encodeKey(k ed25519.PrivateKey) []byte {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// decodeKey takes the PEM under name and gives back its Ed25519 key, the error never quotes a value
func decodeKey(name string, b []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("%s is not a PEM private key", name)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s is not a PKCS #8 private key", name)
	}
	key, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s is not an Ed25519 key", name)
	}
	return key, nil
}

// decodeState takes the Secret's data and gives back the state, the error never quotes a value
func decodeState(d map[string][]byte) (*State, error) {
	key, err := decodeKey(keyPrivate, d[keyPrivate])
	if err != nil {
		return nil, err
	}
	st := &State{Key: key, Cert: d[keyCert], CA: d[keyCA], ClusterID: string(d[keyClusterID]), OrgID: string(d[keyOrgID]), Previous: string(d[keyPrevious])}
	// a missing or unreadable time or sequence starts over rather than stopping the agent, ingest records the gap
	st.KeyCreated, _ = time.Parse(time.RFC3339, string(d[keyCreated]))
	st.Sequence, _ = strconv.ParseUint(string(d[keySequence]), 10, 64)
	// a pending key that cant be read is left out, rotation then starts again with a new one
	if b, ok := d[keyPending]; ok {
		st.PendingKey, _ = decodeKey(keyPending, b)
	}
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
