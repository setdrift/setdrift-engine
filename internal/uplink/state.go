// keeps the agent's signing key, certificate and snapshot chain in a file on its volume, since the agent has no permission on any Secret

package uplink

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// the keys of the state file, none of their values is ever logged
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

// FileStore keeps the state in one file on the agent's volume, written whole each time so a crash leaves the old state or the new one, never half
// the agent has no permission on any Secret, so its key lives here: on a PersistentVolumeClaim it outlasts the pod, on an emptyDir only the pod's restarts
type FileStore struct {
	// the file's path, like /var/lib/setdrift-agent/state/state.json, its directory is made when missing
	Path string

	mu sync.Mutex
}

// Load reads the file, writing it with a new key when it isnt there
func (s *FileStore) Load(_ context.Context, now time.Time) (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.Path)
	// checking if theres no file, if so this is the agent's first run on this volume and it makes its key
	if errors.Is(err, fs.ErrNotExist) {
		key, err := NewKey()
		if err != nil {
			return nil, err
		}
		st := &State{Key: key, KeyCreated: now}
		if err := s.write(encodeState(st)); err != nil {
			return nil, fmt.Errorf("writing the state file: %w", err)
		}
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the state file: %w", err)
	}
	var data map[string][]byte
	// the error never quotes the file, it holds the key
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, errors.New("the state file is not the agent's JSON")
	}
	st, err := decodeState(data)
	if err != nil {
		return nil, fmt.Errorf("reading the state file: %w", err)
	}
	return st, nil
}

// Save writes the state into the file
func (s *FileStore) Save(_ context.Context, st *State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.write(encodeState(st)); err != nil {
		return fmt.Errorf("writing the state file: %w", err)
	}
	return nil
}

// write puts data in a new file beside the state file, syncs it and renames it over the old one, the caller holds the lock
func (s *FileStore) write(data map[string][]byte) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	// removing the new file if it never took the old one's place
	defer func() { _ = os.Remove(tmp) }()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		return err
	}
	// syncing the directory, so the rename outlasts a crash too
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// encodeState takes the state and gives back the file's data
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

// decodeState takes the file's data and gives back the state, the error never quotes a value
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
