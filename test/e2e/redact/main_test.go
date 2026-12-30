// tests that the e2e redactor takes out credentials, AWS access keys and cloud accounts and keeps the rest of an error readable,
// in a stream, on a signal and in place, where a file it cant redact goes

package main

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// the fake values, the key built in two parts so secret scanners dont flag this file
const (
	fakeSecret = "sd-fake-secret-7d3a"
	fakeKey    = "AKIA" + "QZ7XW2LM4N5P6R8T"
	said       = "An error occurred (AccessDenied) when calling the ListClusters operation: client_secret=" + fakeSecret + "\n" +
		"access key " + fakeKey + " of arn:aws:iam::123456789012:role/shop in /subscriptions/1111-2222/resourceGroups/shop\n"
)

// TestMain runs main itself when the test binary is started as the redactor, for the signal test
func TestMain(m *testing.M) {
	if os.Getenv("SD_E2E_REDACT_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// leaks fails the test when any fake value is in s
func leaks(t *testing.T, s string) {
	t.Helper()
	for _, v := range []string{fakeSecret, fakeKey, "123456789012", "1111-2222"} {
		if strings.Contains(s, v) {
			t.Errorf("%q is still in %q", v, s)
		}
	}
}

// check that every fake value goes and the error's words stay
func TestRedact(t *testing.T) {
	got := Redact(said)
	leaks(t, got)
	for _, keep := range []string{"An error occurred (AccessDenied) when calling the ListClusters operation", "arn:aws:iam::<account>:role/shop", "/subscriptions/<subscription>/resourceGroups/shop"} {
		if !strings.Contains(got, keep) {
			t.Errorf("%q lost %q", got, keep)
		}
	}
}

// the parts of a fake PEM private key and a fake AWS secret key with slashes, built in parts so secret scanners dont flag this file
const (
	pemBody = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7sdFakeKeyBody"
	pemKey  = "-----BEGIN " + "PRIVATE KEY-----\n" + pemBody + "\nTmV2ZXIgYSByZWFsIGtleSwgb25seSBhIHRlc3Q0Zm9yU2V0RHJpZnQ=\n-----END " + "PRIVATE KEY-----"
	slashed = "q8Zr/Lm3" + "Vx9Tb2Np" + "/Ws7Kd4H" + "f6Jg1Yc5" + "Ue0Ri8Ao"
)

// check that a value that reads as a credential goes whatever key it is under, or with none, a PEM on stderr, under a plain key, inside JSON, and an AWS secret key with slashes
func TestValues(t *testing.T) {
	jsonPEM := strings.ReplaceAll(pemKey, "\n", `\n`)
	for name, c := range map[string]struct{ in, gone, keep string }{
		"a PEM on stderr":              {"error: could not load the key\n" + pemKey + "\nexit status 1\n", pemBody, "error: could not load the key"},
		"a PEM under a plain key":      {"cert.pem: |\n  " + strings.ReplaceAll(pemKey, "\n", "\n  ") + "\nname: shop\n", pemBody, "name: shop"},
		"a PEM inside JSON":            {`{"kind":"ConfigMap","data":{"cert.pem":"` + jsonPEM + `"}}` + "\n", pemBody, `"kind":"ConfigMap"`},
		"a PEM in JSON of one line":    {`{"cert.pem":"` + jsonPEM + `"}`, pemBody, `{"cert.pem":"`},
		"an AWS key with slashes":      {"creating the stack failed with " + slashed + " as the key\n", slashed, "creating the stack failed"},
		"an AWS key in JSON":           {`{"AccessKeyId":"` + fakeKey + `","SecretAccessKey":"` + slashed + `"}` + "\n", slashed, ""},
		"an AWS key under a plain key": {"value: " + slashed + "\n", slashed, "value: "},
	} {
		got := Redact(c.in)
		if strings.Contains(got, c.gone) || strings.Contains(got, "Fakekey") || strings.Contains(got, fakeKey) {
			t.Errorf("%s: kept the credential: %q", name, got)
		}
		if !strings.Contains(got, c.keep) {
			t.Errorf("%s: lost %q: %q", name, c.keep, got)
		}
	}
}

// check that the stream is written redacted once its input ends
func TestStream(t *testing.T) {
	r := &redactor{}
	var b strings.Builder
	r.out = bufio.NewWriter(&b)
	if err := r.copy(strings.NewReader(said)); err != nil {
		t.Fatal(err)
	}
	r.flush()
	leaks(t, b.String())
	if !strings.Contains(b.String(), "AccessDenied") {
		t.Errorf("the error is gone: %q", b.String())
	}
}

// check that a signal writes what was read so far, redacted, while the input is still open
func TestSignal(t *testing.T) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SD_E2E_REDACT_MAIN=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(in, said); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	_ = cmd.Wait()
	in.Close()
	leaks(t, out.String())
	if !strings.Contains(out.String(), "AccessDenied") {
		t.Errorf("a signal lost what was read: %q", out.String())
	}
}

// check that a file is redacted in place at 0600, a file with a NUL byte is replaced by the note, a clean one is left, and a file in a folder it cant write to is redacted as it is
func TestFiles(t *testing.T) {
	d := t.TempDir()
	text, bin, clean := filepath.Join(d, "stderr.log"), filepath.Join(d, "dump.bin"), filepath.Join(d, "clean.txt")
	for p, s := range map[string]string{text: said, bin: "\x00" + said, clean: "no values here\n"} {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if rc := files([]string{text, bin, clean}); rc != 0 {
		t.Fatalf("files gave %d", rc)
	}
	b, _ := os.ReadFile(text)
	leaks(t, string(b))
	if fi, _ := os.Stat(text); fi.Mode().Perm() != 0o600 {
		t.Errorf("the redacted file is %v, not 0600", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(bin); string(b) != binaryNote {
		t.Errorf("a file with a NUL byte wasnt replaced by the note: %q", b)
	}
	if fi, _ := os.Stat(bin); fi.Mode().Perm() != 0o600 {
		t.Errorf("the file with a NUL byte is %v, not 0600", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(clean); fi.Mode().Perm() != 0o644 {
		t.Error("a file with nothing to redact was rewritten")
	}
	// a folder that cant be written to, so the redacted copy cant be made beside the file
	ro := filepath.Join(d, "ro")
	if err := os.Mkdir(ro, 0o700); err != nil {
		t.Fatal(err)
	}
	stuck := filepath.Join(ro, "stuck.log")
	if err := os.WriteFile(stuck, []byte(said), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root writes to any folder")
	}
	files([]string{stuck})
	b, _ = os.ReadFile(stuck)
	leaks(t, string(b))
	if !strings.Contains(string(b), "AccessDenied") {
		t.Errorf("the error is gone: %q", b)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
