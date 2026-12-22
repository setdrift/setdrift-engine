// keeps the gatekeeper's signing key, certificate and snapshot chain in one file on its volume, the gatekeeper has no permission on anything in the cluster, a Secret included

package gatekeeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/internal/agent"
)

// FileStore keeps the state in one file, written whole each time so a crash leaves the old state or the new one, never half
// on a PersistentVolumeClaim it outlasts the pod, on an emptyDir only the pod's restarts
type FileStore struct {
	// the file's path, its directory is made when missing
	Path string

	mu sync.Mutex
}

// Load reads the file, writing it with a new key when it isnt there
func (s *FileStore) Load(_ context.Context, now time.Time) (*agent.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.Path)
	// checking if theres no file, if so this is the first run on this volume and the key is made
	if errors.Is(err, fs.ErrNotExist) {
		key, err := agent.NewKey()
		if err != nil {
			return nil, err
		}
		st := &agent.State{Key: key, KeyCreated: now.UTC()}
		if err := s.write(st); err != nil {
			return nil, fmt.Errorf("writing the state file: %w", err)
		}
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the state file: %w", err)
	}
	st := &agent.State{}
	// the error never quotes the file, it holds the key
	if err := json.Unmarshal(b, st); err != nil || len(st.Key) == 0 {
		return nil, errors.New("the state file is not the gatekeeper's")
	}
	return st, nil
}

// Save writes the state into the file
func (s *FileStore) Save(_ context.Context, st *agent.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.write(st); err != nil {
		return fmt.Errorf("writing the state file: %w", err)
	}
	return nil
}

// write puts the state in the file, readable by the gatekeeper's user only, the caller holds the lock
func (s *FileStore) write(st *agent.State) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	return writeFile(s.Path, b)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
