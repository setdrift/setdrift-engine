// keeps the answers of the last live cloud read, so a snapshot taken between reads, like one after a change, applies the same read again without calling the cloud
// it keeps only what the inventory packages read: AWS's answers with an add-on's configuration values replaced, and for ARM and Google the fields Collect decodes
// it lives in memory for one read's life and is replaced by the next, nothing is written anywhere

package cloudread

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
)

// ErrNotCached is a call the last live read didnt make, like one for a ServiceAccount added since, the next live read makes it
var ErrNotCached = errors.New("not read yet, the next cloud read reads it")

// maxCached is the most answers a cache keeps, past it the rest of the read isnt kept and a replay says so call by call
const maxCached = 20000

// Cache is the answers of one live read, keyed by call and input
type Cache struct {
	mu sync.Mutex
	m  map[string]cached
}

// cached is one answer, the value for AWS, the decoded fields for ARM and Google, and the error the call gave back
type cached struct {
	out any
	raw []byte
	err error
}

// put keeps an answer, nothing for a nil cache or a full one
func (c *Cache) put(key string, v cached) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]cached{}
	}
	if len(c.m) < maxCached {
		c.m[key] = v
	}
}

// get gives back an answer and whether there was one
func (c *Cache) get(key string) (cached, bool) {
	if c == nil {
		return cached{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	return v, ok
}

// Len gives back how many answers the cache keeps
func (c *Cache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// wrap is how a wrapped client counts and keeps its calls, or answers them from the cache in a replay
type wrap struct {
	// counts each live call, nil in a replay
	r *Recorder
	// keeps each live answer, or gives it back in a replay, nil keeps nothing
	cache *Cache
	// answers from the cache alone
	replay bool
}

// do takes the wrap, an AWS call's IAM action, its input and the live call, and makes the call, counting and keeping it, or answers it from the cache in a replay
func do[I any, O any](w wrap, action string, in I, live func() (O, error)) (O, error) {
	// the input as JSON keys the answer, the SDK's inputs marshal their exported fields only
	b, _ := json.Marshal(in)
	key := action + "\x00" + string(b)
	// checking if the answer is cached, if so its the answer: in a replay always, in a live read when an earlier step made the same call, so each call is made once a read
	v, ok := w.cache.get(key)
	if o, _ := v.out.(O); ok || w.replay {
		if !ok {
			return o, ErrNotCached
		}
		return o, v.err
	}
	out, err := live()
	w.r.Record(action, err)
	// invoking keepable for the answer with any value the read drops already dropped, its defined below
	w.cache.put(key, cached{out: keepable(out), err: err})
	return out, err
}

// keepable takes an AWS answer and gives back what the cache may keep, an add-on's configuration values replaced by a placeholder, so only whether it has some is kept
// every other answer the read uses is metadata kept whole
func keepable(out any) any {
	// checking if its the one answer that carries values, an add-on's
	if d, ok := out.(*eks.DescribeAddonOutput); ok && d != nil && d.Addon != nil {
		cp := *d
		a := *d.Addon
		// checking if it has configuration, if so a placeholder stands in for it
		if strings.TrimSpace(aws.ToString(a.ConfigurationValues)) != "" {
			a.ConfigurationValues = aws.String("(dropped)")
		}
		cp.Addon = &a
		return &cp
	}
	return out
}

// json takes a permission, the key, where the answer goes and the live call, for ARM and Google, which decode into out
// a live call is counted and its decoded fields kept, a replay decodes the kept fields into out
func (w wrap) json(permission, key string, out any, live func() error) error {
	// checking if the answer is cached, if so its the answer: in a replay always, in a live read when an earlier step made the same call
	if v, ok := w.cache.get(key); ok || w.replay {
		if !ok {
			return ErrNotCached
		}
		if v.err != nil {
			return v.err
		}
		return json.Unmarshal(v.raw, out)
	}
	err := live()
	w.r.Record(permission, err)
	// checking if theres a cache, if so the fields decoded are kept, not the raw answer, so a field Collect leaves out is never kept
	if w.cache != nil {
		b, _ := json.Marshal(out)
		w.cache.put(key, cached{raw: b, err: err})
	}
	return err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
