package redactor_test

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/test/e2e/redactor"
)

// short is a known value no rule tells from a word, round 3 found it kept in many shapes
const short = "hunter2"

// knownForms gives each form of v no output may hold
func knownForms(v string) []string {
	b := base64.StdEncoding.EncodeToString([]byte(v))
	return []string{v, b, strings.TrimRight(b, "="), base64.StdEncoding.EncodeToString([]byte(b)), hex.EncodeToString([]byte(v)), url.QueryEscape(v)}
}

// check that a known value is found in every shape a capture holds one: with punctuation or markdown at its edges, ANSI-colored, in hex,
// base64 twice, split across lines with a backslash and with none, under kubectl's --timestamps prefixes, in later YAML documents and
// JSON lines, JSON-escaped twice, URL-escaped, and that each half of a split one goes, round 3's probes among them
func TestKnownShapes(t *testing.T) {
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	ts := "2026-12-30T10:11:12.123456789Z "
	for name, in := range map[string]string{
		"dot.log":        "login with " + short + ".\n",
		"markdown.md":    "the password is **" + short + "**\n",
		"ansi.log":       "motd \x1b[1;31m" + short + "\x1b[0m ok\n",
		"ansi-mid.log":   "motd hun\x1b[0mter2 ok\n",
		"hex.log":        "dump " + hex.EncodeToString([]byte(short)) + "\n",
		"hex-upper.log":  "dump " + strings.ToUpper(hex.EncodeToString([]byte(short))) + "\n",
		"b64x2.log":      "token " + enc(enc(short)) + "\n",
		"b64x3.log":      "token " + enc(enc(enc(short))) + "\n",
		"inside.log":     "token " + enc("user:"+short+"@shop") + "\n",
		"split.log":      "greeting \"hunt\\\n  er2\"\n",
		"split-ts.log":   ts + "greeting \"hunt\\\n" + ts + "  er2\"\n",
		"split-bare.log": ts + "motd hunt\n" + ts + "er2 today\n",
		"split3.log":     ts + "motd hu\n" + ts + "nt\n" + ts + "er2\n",
		"multi.yaml":     "note: ok\n---\nmotd: " + short + "\n---\nnotes: " + short + "\n",
		"lines.jsonl":    `{"note":"ok"}` + "\n" + `{"motd":"` + short + `"}` + "\n",
		"escaped.json":   `{"msg":"{\"a\":\"{\\\"b\\\":\\\"` + short + `\\\"}\"}"}`,
		"unicode.json":   `{"msg":"hunt\u0065r2"}`,
		"url.log":        "GET /login?pass=hunt%65r2 200\n",
		"crlf.log":       "motd hunt\\\r\n  er2\r\n",
	} {
		run := redactor.NewRun()
		run.Learn(short)
		out, err := run.Redact(name, []byte(in))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		o := string(out)
		for _, f := range append(knownForms(short), "hunt", "er2", "68756e7465") {
			if strings.Contains(o, f) {
				t.Errorf("%s kept %q:\n%s", name, f, o)
			}
		}
		if o == in {
			t.Errorf("%s wasnt changed", name)
		}
	}
}

// check that a value of any length is learned, one under 6 characters hidden only as a whole word, and ordinary words stay
func TestKnownLengths(t *testing.T) {
	run := redactor.NewRun()
	run.Learn("q7")
	run.Learn("blue5")
	out, err := run.Redact("x.log", []byte("q7 and blue5 here, but q7x, blue55 and bluebird stay\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := redactor.Placeholder + " and " + redactor.Placeholder + " here, but q7x, blue55 and bluebird stay\n"
	if string(out) != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
}

// check that a value a rule takes out once is hidden in every other place of the run: an earlier and a later YAML document, JSON line or
// text line of the same file, a later file, and, by the server's last pass, a file written before it was seen
func TestSeenEverywhere(t *testing.T) {
	const v = "bluebird99"
	for name, in := range map[string]string{
		"docs.yaml":   "notes: " + v + "\n---\npassword: " + v + "\n---\nmotd: " + v + " today\n",
		"lines.jsonl": `{"note":"` + v + `"}` + "\n" + `{"password":"` + v + `"}` + "\n" + `{"motd":"` + v + ` today"}` + "\n",
		"text.log":    "first " + v + "\npassword: " + v + "\nthen " + v + ".\n",
		"env.log":     "MOTD=" + v + "\nDB_PASSWORD=" + v + "\n",
	} {
		run := redactor.NewRun()
		out, err := run.Redact(name, []byte(in))
		if err != nil || strings.Contains(string(out), v) {
			t.Errorf("%s kept %s: %v\n%s", name, v, err, out)
		}
		later, err := run.Redact("later.log", []byte("later "+v+"\n"))
		if err != nil || strings.Contains(string(later), v) {
			t.Errorf("after %s, a later file kept %s: %v\n%s", name, v, err, later)
		}
	}
	if _, seen := redactor.NewRun().Sizes(); seen != 0 {
		t.Errorf("a new run has seen %d values", seen)
	}
}

// serve starts a server on a run folder and gives its socket, the folder and a function that stops it and waits for it to end
func serve(t *testing.T, run *redactor.Run) (string, string, func()) {
	t.Helper()
	root := t.TempDir()
	dir, err := os.MkdirTemp("/tmp", "gtr-test.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- redactor.Serve(sock, root, run, r) }()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return sock, root, func() {
		w.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the server didnt end when its lifeline closed")
		}
	}
}

// check the server: a write lands redacted with what an earlier manifest and values taught it, a path outside the run folder or through a link
// is refused, a body cut short writes nothing, and once its lifeline closes it hides a value seen late in a file written before it
func TestServer(t *testing.T) {
	sock, root, stop := serve(t, redactor.NewRun())
	send := func(op, path, body string) int {
		rc, _, err := redactor.Send(sock, op, path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("%s %s: %v", op, path, err)
		}
		return rc
	}
	manifest := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: shop\nstringData:\n  motd: qwertyuiopasdfgh\n---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: shop2\ndata:\n  k: " +
		base64.StdEncoding.EncodeToString([]byte("zxcvbnmlkjhgfdsa")) + "\n"
	if rc := send("learn", "", manifest); rc != 0 {
		t.Fatalf("learn: %d", rc)
	}
	if rc := send("values", "", base64.StdEncoding.EncodeToString([]byte("plantedQ7v9Lm2xZ"))+"\n"); rc != 0 {
		t.Fatalf("values: %d", rc)
	}
	early := filepath.Join(root, "a", "early.log")
	if rc := send("write", early, "first bluebird99\n"); rc != 0 {
		t.Fatalf("write: %d", rc)
	}
	if rc := send("write", filepath.Join(root, "b.log"), "qwertyuiopasdfgh zxcvbnmlkjhgfdsa plantedQ7v9Lm2xZ\npassword: bluebird99\n"); rc != 0 {
		t.Fatalf("write: %d", rc)
	}
	b, _ := os.ReadFile(filepath.Join(root, "b.log"))
	for _, w := range []string{"qwertyuiopasdfgh", "zxcvbnmlkjhgfdsa", "plantedQ7v9Lm2xZ", "bluebird99"} {
		if strings.Contains(string(b), w) {
			t.Errorf("b.log kept %s:\n%s", w, b)
		}
	}
	if rc := send("write", filepath.Join(t.TempDir(), "out.log"), "x\n"); rc != 1 {
		t.Errorf("a write outside the run folder gave %d", rc)
	}
	if rc := send("write", root+"/../escape.log", "x\n"); rc != 1 {
		t.Errorf("a write up out of the run folder gave %d", rc)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if rc := send("write", filepath.Join(root, "link", "x.log"), "x\n"); rc != 1 {
		t.Errorf("a write through a link gave %d", rc)
	}
	if rc := send("write", "relative.log", "x\n"); rc != 1 {
		t.Errorf("a relative write gave %d", rc)
	}
	// a body cut short, its sender gone before its end, writes nothing
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := json.Marshal(map[string]string{"op": "write", "path": filepath.Join(root, "cut.log")})
	bw := bufio.NewWriter(c)
	bw.Write(append(h, '\n'))
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], 5)
	bw.Write(n[:])
	bw.Write([]byte("rawre"))
	bw.Flush()
	// the sender's half closes, so the server reads the body's end, then its close of the connection says it handled it, with no answer
	if err := c.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if got, err := io.ReadAll(c); err != nil || len(got) != 0 {
		t.Errorf("a body cut short: the server answered %q, %v, want it to close with no answer", got, err)
	}
	c.Close()
	stop()
	if _, err := os.Stat(filepath.Join(root, "cut.log")); err == nil {
		t.Error("a body cut short was written")
	}
	e, _ := os.ReadFile(early)
	if strings.Contains(string(e), "bluebird99") || !strings.Contains(string(e), "first "+redactor.Placeholder) {
		t.Errorf("the last pass didnt hide a value seen after early.log was written:\n%s", e)
	}
	if fi, err := os.Stat(early); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("early.log isnt 0600: %v %v", fi, err)
	}
	if _, err := os.Stat(sock); err == nil {
		t.Error("the socket is still there")
	}
	ents, _ := os.ReadDir(root)
	for _, en := range ents {
		if strings.HasPrefix(en.Name(), ".redact-") {
			t.Errorf("a temporary file is left: %s", en.Name())
		}
	}
}

// check that a stop request answers only once the last pass is done, so the run's checks after it read every file as it ends
func TestServerStop(t *testing.T) {
	sock, root, stop := serve(t, redactor.NewRun())
	p := filepath.Join(root, "early.log")
	if rc, _, err := redactor.Send(sock, "write", p, strings.NewReader("first bluebird99\n")); rc != 0 || err != nil {
		t.Fatal(rc, err)
	}
	if rc, _, err := redactor.Send(sock, "write", filepath.Join(root, "late.log"), strings.NewReader("password=bluebird99\n")); rc != 0 || err != nil {
		t.Fatal(rc, err)
	}
	if rc, _, err := redactor.Send(sock, "stop", "", nil); rc != 0 || err != nil {
		t.Fatal(rc, err)
	}
	if b, _ := os.ReadFile(p); strings.Contains(string(b), "bluebird99") {
		t.Errorf("stop answered before the last pass:\n%s", b)
	}
	stop()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
