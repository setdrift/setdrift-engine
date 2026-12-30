// reads an embedded file once with yaml.UnmarshalStrict and keeps its value as JSON, so the next Load decodes JSON instead of parsing YAML again

package capability

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sync"

	"sigs.k8s.io/yaml"
)

// decodedKey is an embedded file and the type it was read into
type decodedKey struct {
	name string
	to   reflect.Type
}

// decoded holds each embedded file's JSON, by its file and the type it's read into, the embedded files never change so the JSON made once serves every read
// every command reads the map when it's built, so a run, and a test building a command tree, reads it many times
var decoded sync.Map

// strict reads the embedded file name, whose bytes are b, into v, strictly, so a misspelled key fails instead of being ignored
// the first read parses the YAML and makes its JSON, later ones decode that JSON into a fresh value, so no two reads share one
// the JSON is kept only when it decodes to exactly the value the YAML gave, so keeping it never changes what a read gives
func strict(name string, b []byte, v any) error {
	key := decodedKey{name, reflect.TypeOf(v)}
	// checking if the file's JSON was kept, if so its decoded
	if j, ok := decoded.Load(key); ok {
		return decodeJSON(j.([]byte), v)
	}
	if err := yaml.UnmarshalStrict(b, v); err != nil {
		return err
	}
	j, err := yaml.YAMLToJSONStrict(b)
	if err != nil {
		return nil
	}
	// checking if the JSON gives the same value as the YAML, a type's own way of reading a scalar or an empty list can differ, if not its never kept
	again := reflect.New(key.to.Elem())
	if decodeJSON(j, again.Interface()) == nil && reflect.DeepEqual(again.Elem().Interface(), reflect.ValueOf(v).Elem().Interface()) {
		decoded.Store(key, j)
	}
	return nil
}

// decodeJSON decodes j into v as yaml.UnmarshalStrict does after it turns YAML into JSON, an unknown field fails
func decodeJSON(j []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(j))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
