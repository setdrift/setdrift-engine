// the generated secret grid, every credential name, separator, value shape and wrapper in every place a value sits, judged by every reader SetDrift has
// a cell is one value in one place read by one reader, it must be hidden unless gridAccepted names it with why
// the values are made from a fixed seed when the test runs, so no literal sits in the repository and two runs give the same grid

package redact_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// gridValue is one value shape, the value written in a place and the part of it that must not survive
type gridValue struct {
	shape, value, leak string
}

// gridValues makes each value shape from a fixed seed, a password a person picks, 40 hex digits, 24 base36 characters, 40 base64 characters, a JSON web token and a URL with a password
func gridValues() []gridValue {
	rng := rand.New(rand.NewPCG(18, 594))
	run := func(alphabet string, n int) string {
		b := make([]byte, n)
		// picking each character from the alphabet
		for i := range b {
			b[i] = alphabet[rng.IntN(len(alphabet))]
		}
		return string(b)
	}
	const lower, upper, digits = "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "0123456789"
	mixed := "Tr0ub4dor" + "Horse9"
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"shop","iat":1767139200}`))
	jwt := header + "." + payload + "." + run(upper+lower+digits+"-_", 43)
	url := "postgres://shop:" + mixed + "@db.shop.svc:5432/shop"
	return []gridValue{
		{"mixed", mixed, mixed},
		{"hex", run("0123456789abcdef", 40), ""},
		{"base36", run(lower+digits, 24), ""},
		{"base64", run(upper+lower+digits+"+/", 39) + "=", ""},
		{"jwt", jwt, ""},
		{"url", url, mixed},
	}
}

// gridNames are the credential names, as each kind of file writes them
var gridNames = []string{"password", "token", "api_key", "DB_PASSWORD", "clientSecret", "x-auth-token"}

// gridWraps are the quotes a value can be written in, none, double, single or backticks
var gridWraps = []string{"", `"`, "'", "`"}

// gridPlace is one container and separator, a text form where {N} is the name and {X} the value, or args, a list of container args split by ||
type gridPlace struct {
	container, separator, form string
	// args says the form is a container's args, not a ConfigMap file
	args bool
	// quoted says the form quotes the value itself, so the wraps arent added
	quoted bool
	// named says the form holds no name, a tool's flag or a header says what the value is
	unnamed bool
}

// gridPlaces are the places a credential sits in, each container with the separators it writes
var gridPlaces = []gridPlace{
	{container: "yaml", separator: "colon", form: "log_level: info\n{N}: {X}\nport: 8080"},
	{container: "yaml", separator: "colon comment", form: "db:\n  {N}: {X} # rotated weekly\n  port: 5432"},
	{container: "yaml", separator: "folded block", form: "db:\n  {N}: >-\n    {X}\n  port: 5432"},
	{container: "yaml", separator: "literal block", form: "db:\n  {N}: |\n    {X}\n  port: 5432"},
	{container: "json", separator: "colon", form: `{"log_level": "info", "{N}": "{X}", "port": 8080}`, quoted: true},
	{container: "shell", separator: "equals", form: "set -e\nexport {N}={X}\nexec /app/shop"},
	{container: "shell", separator: "space flag", form: "exec /app/shop --user shop --{N} {X} --port 8080"},
	{container: "shell", separator: "equals flag", form: "exec /app/shop --user shop --{N}={X} --port 8080"},
	{container: "shell", separator: "export space", form: "export LOG_LEVEL=info\nexport {N} {X}"},
	{container: "dockerfile", separator: "env equals", form: "FROM ghcr.io/acme/shop:1.0\nENV {N}={X}\nCMD [\"/app/shop\"]"},
	{container: "dockerfile", separator: "env space", form: "FROM ghcr.io/acme/shop:1.0\nENV {N} {X}\nCMD [\"/app/shop\"]"},
	{container: "env file", separator: "equals", form: "LOG_LEVEL=info\n{N}={X}\nPORT=8080"},
	{container: "env file", separator: "equals comment", form: "LOG_LEVEL=info\n{N}={X}  # rotated weekly\nPORT=8080"},
	{container: "ini", separator: "spaced equals", form: "[server]\nport = 8080\n\n[database]\nhost = db\n{N} = {X}"},
	{container: "conf", separator: "space", form: "log_level info\n{N} {X}\nport 8080"},
	{container: "conf", separator: "tab", form: "log_level\tinfo\n{N}\t{X}\nport\t8080"},
	{container: "log", separator: "equals", form: "2026-12-30T10:00:00Z level=info msg=login user=shop {N}={X} took=12ms"},
	{container: "connection string", separator: "equals", form: "Server=db;Database=shop;User Id=shop;{N}={X};Encrypt=true", quoted: true},
	{container: "connection string", separator: "libpq", form: "host=db port=5432 dbname=shop user=shop {N}={X} sslmode=require"},
	{container: "args", separator: "space flag", form: "--user||shop||--{N}||{X}", args: true, quoted: true},
	{container: "args", separator: "equals flag", form: "--user=shop||--{N}={X}", args: true, quoted: true},
	{container: "args", separator: "sh -c", form: "-c||exec /app/shop --{N} {X} --port 8080", args: true},
	{container: "annotation", separator: "colon", form: "annotation:{N}: {X}"},
	{container: "annotation", separator: "equals", form: "annotation:{N}={X}"},
	{container: "sql", separator: "identified by", form: "CREATE USER 'shop'@'%' IDENTIFIED BY '{X}';", quoted: true, unnamed: true},
	{container: "sql", separator: "password", form: "CREATE USER shop WITH PASSWORD '{X}';", quoted: true, unnamed: true},
	{container: "http header", separator: "bearer", form: "Accept: application/json\nAuthorization: Bearer {X}", unnamed: true},
	{container: "http header", separator: "named header", form: "Accept: application/json\nX-Api-Key: {X}", unnamed: true},
	{container: "shell", separator: "docker login", form: "docker login -u shop -p {X} registry.shop.example", unnamed: true},
	{container: "shell", separator: "redis-cli", form: "redis-cli -h redis -a {X} ping", unnamed: true},
	{container: "shell", separator: "mysql -p", form: "mysql -uroot -p{X} shop", unnamed: true},
	{container: "shell", separator: "sshpass", form: "sshpass -p {X} ssh shop@backup", unnamed: true},
	{container: "args", separator: "docker login", form: "docker||login||-u||shop||-p||{X}||registry.shop.example", args: true, quoted: true, unnamed: true},
	{container: "args", separator: "redis-cli", form: "redis-cli||-h||redis||-a||{X}||ping", args: true, quoted: true, unnamed: true},
}

// gridReaders are the readers, each gives back whether the value survived it, by what it outputs
// export is a live export and --from-dir, both run the redactor stage, scan is snapshot scan on an export an older version wrote, which must find it,
// field is how verify, translate and diff show one live field, values is verify's dry run, error is the error text the terminal and target profile print, message is a warning's text
var gridReaders = []string{"export", "scan", "field", "values", "error", "message"}

// gridCell is one value in one place, built once, and read by each reader
type gridCell struct {
	place gridPlace
	name  string
	value gridValue
	wrap  string
	// obj is the object, text the file or args joined, and leak what must not survive
	obj  map[string]any
	text string
	leak string
}

// key names the cell in the test's output, never its value
func (c gridCell) key(reader string) string {
	name := c.name
	if c.place.unnamed {
		name = "-"
	}
	return fmt.Sprintf("%s | %s | %s | %s | wrap %q | %s", c.place.container, c.place.separator, name, c.value.shape, c.wrap, reader)
}

// gridCellOf builds the cell of one value in one place
func gridCellOf(p gridPlace, name string, v gridValue, w string) gridCell {
	written := w + v.value + w
	form := strings.ReplaceAll(p.form, "{N}", name)
	text := strings.ReplaceAll(form, "{X}", written)
	leak := v.leak
	if leak == "" {
		leak = v.value
	}
	c := gridCell{place: p, name: name, value: v, wrap: w, text: text, leak: leak}
	meta := map[string]any{"name": "shop", "namespace": "shop"}
	switch {
	case p.args:
		var args []any
		// adding each item of the args
		for _, a := range strings.Split(text, "||") {
			args = append(args, a)
		}
		c.text = strings.ReplaceAll(text, "||", " ")
		c.obj = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta, "spec": map[string]any{"template": map[string]any{
			"metadata": map[string]any{}, "spec": map[string]any{"containers": []any{map[string]any{"name": "api", "image": "ghcr.io/acme/shop:1.0", "args": args}}}}}}
	case strings.HasPrefix(text, "annotation:"):
		c.text = strings.TrimPrefix(text, "annotation:")
		meta["annotations"] = map[string]any{"shop.example.com/notes": c.text}
		c.obj = map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]any{"mode": "debug"}}
	default:
		c.obj = map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]any{"app.conf": text}}
	}
	return c
}

// gridCells builds every cell, a value whose shape a form cant hold, like a URL as a flag in args with a wrap, is left out
func gridCells() []gridCell {
	var out []gridCell
	for _, p := range gridPlaces {
		names := gridNames
		if p.unnamed {
			names = []string{""}
		}
		for _, name := range names {
			for _, v := range gridValues() {
				wraps := gridWraps
				if p.quoted {
					wraps = []string{""}
				}
				for _, w := range wraps {
					out = append(out, gridCellOf(p, name, v, w))
				}
			}
		}
	}
	return out
}

// gridKept takes a cell and a reader and tells if the value survived the reader, for scan if it found nothing
func gridKept(t *testing.T, c gridCell, reader string) bool {
	t.Helper()
	switch reader {
	case "export":
		b, err := json.Marshal(c.obj)
		if err != nil {
			t.Fatal(err)
		}
		// invoking process to run the redactor stage, its defined in embedded_test.go
		return holdsText(process(t, string(b)).Object, c.leak)
	case "scan":
		var m map[string]any
		b, _ := json.Marshal(c.obj)
		_ = json.Unmarshal(b, &m)
		return len(redact.Scan(m)) == 0
	case "field":
		path := `data["app.conf"]`
		// checking where the value sits, args and annotations are read by the field's own path
		switch {
		case c.place.args:
			return holdsText(redact.FieldValue("spec.template.spec.containers[api].args", c.obj["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["args"]), c.leak)
		case c.obj["data"].(map[string]any)["app.conf"] == nil:
			path = `metadata.annotations["shop.example.com/notes"]`
		}
		return holdsText(redact.FieldValue(path, c.text), c.leak)
	case "values":
		v, _ := redact.Values(map[string]any{"config": c.text})
		return holdsText(v, c.leak)
	case "error":
		return strings.Contains(redact.Scrub(errors.New("reading shop/app.conf: "+c.text)), c.leak)
	case "message":
		return strings.Contains(redact.Message("shop/app.conf holds "+c.text), c.leak)
	}
	t.Fatalf("unknown reader %q", reader)
	return false
}

// gridAccept is a set of cells kept on purpose, by container, separators, shapes and wraps, empty for any, each with why
type gridAccept struct {
	container         string
	separators, wraps []string
	shapes            []string
	why               string
}

// gridAccepted are the cells kept on purpose, invented forms no tool writes, by any reader
var gridAccepted = []gridAccept{
	{"yaml", []string{"folded block", "literal block"}, []string{"`"}, nil, "a backtick opens no YAML scalar, a block whose value starts with one is an invented form"},
	{"shell", []string{"docker login", "redis-cli", "mysql -p", "sshpass"}, []string{"`"}, nil, "in a shell line `x` is a command, the password is what it prints, not x"},
	{"http header", []string{"bearer"}, []string{`"`, "'", "`"}, nil, "a client writes a header's value without quotes, Bearer \"x\" is an invented form"},
	{"http header", []string{"bearer"}, []string{""}, []string{"mixed"}, "a bearer token is 16 characters or more, a 15-character password after Bearer is no token a server issues"},
}

// accepted tells why a cell is kept on purpose, or empty when it must be hidden
func (c gridCell) accepted() string {
	any := func(list []string, v string) bool { return list == nil || slices.Contains(list, v) }
	for _, a := range gridAccepted {
		if a.container == c.place.container && any(a.separators, c.place.separator) && any(a.wraps, c.wrap) && any(a.shapes, c.value.shape) {
			return a.why
		}
	}
	return ""
}

// check that every cell of the grid is hidden by every reader, but the cells gridAccepted names
// SETDRIFT_GRID_MISSES names a file to write every kept cell to, accepted or not, for the miss table
func TestSecretGrid(t *testing.T) {
	cells := gridCells()
	var misses []string
	failed, accepted := 0, 0
	for _, c := range cells {
		for _, r := range gridReaders {
			if !gridKept(t, c, r) {
				continue
			}
			why := c.accepted()
			misses = append(misses, c.key(r)+" | "+why)
			if why != "" {
				accepted++
				continue
			}
			failed++
			t.Errorf("kept %s", c.key(r))
		}
	}
	sort.Strings(misses)
	if p := os.Getenv("SETDRIFT_GRID_MISSES"); p != "" {
		if err := os.WriteFile(p, []byte(strings.Join(misses, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("secret grid: %d cells x %d readers = %d, %d kept on purpose, %d kept that must be hidden", len(cells), len(gridReaders), len(cells)*len(gridReaders), accepted, failed)
}

// gridVariables are the ways a command reads a shell variable, none holds a secret
var gridVariables = []string{"$PASS", "$AUTH", "$pass", "$DbPass", "${PASS}", "${REDIS_AUTH}", "${PASS:-}", `"$PASS"`, `"${AUTH}"`}

// gridReads are the places a variable must be kept in, a tool's flag, a SQL statement and a YAML block
var gridReads = []string{"docker login", "redis-cli", "mysql -p", "sshpass", "identified by", "folded block", "literal block"}

// gridDrops tells if the cell is one main already hides in a line of text, after a credential's key, a short flag or a resource's name, so only the other readers must keep it
func gridDrops(c gridCell, reader string) bool {
	return (reader == "error" || reader == "message") && c.value.value != "email"
}

// gridIDs are lines naming a resource or a field, not a credential, each with the word that must be kept
var gridIDs = [][2]string{
	{"imagePullSecret {X} not found", ""}, {"shop-token {X} not found", ""}, {"secret shop-token {X} is missing", ""},
	{"image-pull-secret {X} not found", ""}, {"users are identified by '{X}'", "email"}, {"each user is identified by '{X}'", "email"},
}

// check that no reader hides a shell variable after a tool's flag, in SQL or in a block, or a resource's ID or a field's name in a line of text
// SETDRIFT_GRID_HIDDEN names a file to write every hidden cell to, over every place, to compare with another branch
func TestSecretGridKeeps(t *testing.T) {
	var cells []gridCell
	rng := rand.New(rand.NewPCG(599, 2))
	id := make([]byte, 24)
	// making a random ID from the seed
	for i := range id {
		id[i] = "abcdefghijklmnopqrstuvwxyz0123456789"[rng.IntN(36)]
	}
	// going through the places, names and variables
	for _, p := range gridPlaces {
		names := gridNames
		if p.unnamed {
			names = []string{""}
		}
		for _, name := range names {
			for _, v := range gridVariables {
				cells = append(cells, gridCellOf(p, name, gridValue{v, v, strings.Trim(v, `"`)}, ""))
			}
		}
	}
	for _, line := range gridIDs {
		v := line[1]
		if v == "" {
			v = string(id)
		}
		p := gridPlace{container: "resource", separator: line[0], form: line[0], unnamed: true}
		cells = append(cells, gridCellOf(p, "", gridValue{"id", v, v}, ""))
	}
	var hidden []string
	// going through the cells and readers, scan finding nothing is kept
	for _, c := range cells {
		for _, r := range gridReaders {
			if gridKept(t, c, r) {
				continue
			}
			hidden = append(hidden, c.key(r))
			if (c.place.container == "resource" || slices.Contains(gridReads, c.place.separator)) && !gridDrops(c, r) {
				t.Errorf("hidden %s", c.key(r))
			}
		}
	}
	sort.Strings(hidden)
	if p := os.Getenv("SETDRIFT_GRID_HIDDEN"); p != "" {
		if err := os.WriteFile(p, []byte(strings.Join(hidden, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
