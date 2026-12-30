// Command splittest is the test double for test/e2e/split.sh, one binary with two jobs
//
//	splittest ingest   a stand-in SetDrift ingest: it enrolls a gatekeeper, checks each snapshot's signature and keeps what it was sent, for the script to ask about
//	splittest post     a collector gone wrong: it posts one crafted snapshot straight to the gatekeeper, the way a taken-over collector would, with the token in TOKEN_FILE when there is one
//	splittest load     posts one of the largest snapshots the contract takes, of the shape named, and prints its size, for test/e2e/split-load.sh
//	splittest generate writes the large-enterprise reference snapshot to a file and prints what it holds, and manifests prints its objects for kubectl
//	splittest probe    dials addresses from inside the collector's NetworkPolicy and says which connect
//
// it runs only in the test's kind cluster
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "splittest ingest | post <clean|extra-field|oversized|credential> | probe <address>...")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "ingest":
		ingest()
	case "post":
		post(os.Args[2])
	case "load":
		load(os.Args[2])
	case "generate":
		generate(os.Args[2])
	case "manifests":
		k, ok := scaleOf(os.Args[2])
		if !ok {
			os.Exit(2)
		}
		manifests(k)
	case "probe":
		probe(os.Args[2:])
	default:
		os.Exit(2)
	}
}

// stored is what the stand-in keeps of one snapshot
type stored struct {
	ID       string `json:"id"`
	Sequence uint64 `json:"sequence"`
	Previous string `json:"previous"`
	SHA256   string `json:"sha256"`
	Objects  int    `json:"objects"`
	Secrets  int    `json:"secrets"`
	Producer string `json:"producer"`
	KeyID    string `json:"key_id"`
}

// fake is the stand-in ingest's state
type fake struct {
	mu        sync.Mutex
	token     string
	caKey     ed25519.PrivateKey
	caCert    *x509.Certificate
	caPEM     []byte
	serial    int64
	clusterID string
	Enrolls   int            `json:"enrolls"`
	Snapshots []stored       `json:"snapshots"`
	Health    map[string]any `json:"health"`
	bodies    [][]byte
	seen      map[string]bool
}

// ingest serves the agent protocol on :8443 over TLS, and the script's questions on :8081 over HTTP
func ingest() {
	f := &fake{token: strings.TrimSpace(os.Getenv("ENROLLMENT_TOKEN")), serial: 10, seen: map[string]bool{}, clusterID: uuid.NewString()}
	_, f.caKey, _ = ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "acme test ingest CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, f.caKey.Public(), f.caKey)
	if err != nil {
		panic(redact.Scrub(err))
	}
	f.caCert, _ = x509.ParseCertificate(der)
	f.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	_, sk, _ := ed25519.GenerateKey(rand.Reader)
	stmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "ingest"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: strings.Split(os.Getenv("INGEST_HOSTS"), ",")}
	sder, err := x509.CreateCertificate(rand.Reader, stmpl, f.caCert, sk.Public(), f.caKey)
	if err != nil {
		panic(redact.Scrub(err))
	}
	pool := x509.NewCertPool()
	pool.AddCert(f.caCert)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+agentprotocol.PathEnroll, f.enroll)
	mux.HandleFunc("POST "+agentprotocol.PathRenew, f.renew)
	mux.HandleFunc("POST "+agentprotocol.PathSnapshots, f.snapshots)
	mux.HandleFunc("POST "+agentprotocol.PathHealth, f.health)
	admin := http.NewServeMux()
	admin.HandleFunc("GET /ca", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(f.caPEM) })
	admin.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f)
	})
	// tells if anything the stand-in was sent holds the posted text, which never appears in the answer
	admin.HandleFunc("POST /contains", func(w http.ResponseWriter, r *http.Request) {
		needle, _ := io.ReadAll(io.LimitReader(r.Body, 1<<10))
		f.mu.Lock()
		defer f.mu.Unlock()
		found := false
		for _, b := range f.bodies {
			found = found || bytes.Contains(b, needle)
		}
		h, _ := json.Marshal(f.Health)
		found = found || bytes.Contains(h, needle)
		_, _ = fmt.Fprintf(w, "%v\n", found)
	})
	go func() { panic(redact.Scrub(http.ListenAndServe(":8081", admin))) }()
	srv := &http.Server{Addr: ":8443", Handler: mux, ReadHeaderTimeout: 10 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13,
		ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven, Certificates: []tls.Certificate{{Certificate: [][]byte{sder}, PrivateKey: sk}}}}
	panic(redact.Scrub(srv.ListenAndServeTLS("", "")))
}

// issue gives back a client certificate for a public key
func (f *fake) issue(pub ed25519.PublicKey) string {
	f.serial++
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(f.serial), Subject: pkix.Name{CommonName: f.clusterID}, NotBefore: time.Now().Add(-time.Minute),
		NotAfter: time.Now().Add(12 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, f.caCert, pub, f.caKey)
	if err != nil {
		return ""
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func pubKey(s string) (ed25519.PublicKey, bool) {
	b, err := base64.StdEncoding.DecodeString(s)
	return ed25519.PublicKey(b), err == nil && len(b) == ed25519.PublicKeySize
}

func peer(r *http.Request) ed25519.PublicKey {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return nil
	}
	pub, _ := r.TLS.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	return pub
}

func (f *fake) enroll(w http.ResponseWriter, r *http.Request) {
	var req agentprotocol.EnrollRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	pub, ok := pubKey(req.PublicKey)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !ok || f.token == "" || subtle.ConstantTimeCompare([]byte(req.Token), []byte(f.token)) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.Enrolls++
	_ = json.NewEncoder(w).Encode(agentprotocol.Enrolled{ClusterID: f.clusterID, OrgID: "acme", Certificate: f.issue(pub), CA: string(f.caPEM)})
}

func (f *fake) renew(w http.ResponseWriter, r *http.Request) {
	var req agentprotocol.RenewRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	pub, ok := pubKey(req.PublicKey)
	if peer(r) == nil || !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(agentprotocol.Renewed{Certificate: f.issue(pub)})
}

// snapshots stores a snapshot whose signature is the client certificate's key's over its bytes, and refuses any other
func (f *fake) snapshots(w http.ResponseWriter, r *http.Request) {
	pub := peer(r)
	if pub == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	z, _ := io.ReadAll(r.Body)
	raw, err := snapshot.Decompress(z)
	if err != nil || r.Header.Get("Content-Type") != agentprotocol.ContentType {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	sig, _ := base64.StdEncoding.DecodeString(r.Header.Get(agentprotocol.HeaderSignature))
	sum := sha256.Sum256(raw)
	if !ed25519.Verify(pub, sum[:], sig) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	s, err := snapshot.Unmarshal(raw)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seen[s.GetId()] {
		w.WriteHeader(http.StatusOK)
		return
	}
	f.seen[s.GetId()] = true
	st := stored{ID: s.GetId(), Sequence: s.GetSequence(), Previous: s.GetPreviousSnapshotSha256(), SHA256: snapshot.SHA256(raw),
		Objects: len(s.GetResources()), Producer: s.GetProducer().GetName() + " " + s.GetProducer().GetVersion(),
		KeyID: base64.StdEncoding.EncodeToString(pub)[:12]}
	for _, res := range s.GetResources() {
		if res.GetKind() == "Secret" && res.GetApiVersion() == "v1" {
			st.Secrets++
		}
	}
	f.Snapshots = append(f.Snapshots, st)
	f.bodies = append(f.bodies, raw)
	w.WriteHeader(http.StatusCreated)
}

func (f *fake) health(w http.ResponseWriter, r *http.Request) {
	var h map[string]any
	_ = json.NewDecoder(r.Body).Decode(&h)
	if peer(r) == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Health = h
	w.WriteHeader(http.StatusNoContent)
}

// post sends one crafted snapshot to GATE_ADDRESS and prints the gatekeeper's status code and lockdown id
// CLUSTER_FINGERPRINT is the cluster's, so only the crafted part differs from what the real collector sends
func post(mode string) {
	s := &snapshotv1alpha1.Snapshot{
		Id: uuid.Must(uuid.NewV7()).String(), CapturedAt: timestamppb.Now(),
		Cluster:  &snapshotv1alpha1.Cluster{Name: "acme"},
		Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.0.0-crafted"},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web",
			ManifestJson: `{"apiVersion":"v1","data":{"color":"teal"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`}},
	}
	switch mode {
	case "extra-field":
		s.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, 99, protowire.BytesType), "smuggled"))
	case "oversized":
		s.Resources[0].ManifestJson = `{"apiVersion":"v1","data":{"blob":"` + strings.Repeat("a", 2<<20) + `"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`
	case "credential":
		// PLANTED is the fake credential, given by the script so no file holds it
		s.Resources[0].ManifestJson = `{"apiVersion":"v1","data":{"notes":"` + os.Getenv("PLANTED") + `"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`
	}
	send(s, time.Minute)
}

// send seals s as the collector does, posts it to GATE_ADDRESS and prints the answer, giving it as long as timeout
func send(s *snapshotv1alpha1.Snapshot, timeout time.Duration) {
	raw, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: os.Getenv("CLUSTER_FINGERPRINT"), Sequence: 1})
	if err != nil {
		panic(redact.Scrub(err))
	}
	z, _ := snapshot.Compress(raw)
	fmt.Println("SIZE", len(raw), len(z), len(s.GetResources()))
	c := &http.Client{Timeout: timeout}
	start := time.Now()
	defer func() { fmt.Printf("TOOK %.1f\n", time.Since(start).Seconds()) }()
	req, err := http.NewRequest(http.MethodPost, "http://"+os.Getenv("GATE_ADDRESS")+"/v1/snapshots", bytes.NewReader(z))
	if err != nil {
		panic(redact.Scrub(err))
	}
	req.Header.Set("Content-Type", agentprotocol.ContentType)
	// TOKEN_FILE is the pod's token for the gatekeeper when it has one, a pod that only wears the collector's labels has none, or another ServiceAccount's
	if token, err := os.ReadFile(os.Getenv("TOKEN_FILE")); err == nil {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	}
	res, err := c.Do(req)
	if err != nil {
		fmt.Println("RESULT error", redact.Scrub(err))
		return
	}
	defer func() { _ = res.Body.Close() }()
	fmt.Println("RESULT", res.StatusCode, res.Header.Get("X-SetDrift-Lockdown"))
}

// probe dials each address and prints whether it connects
func probe(addrs []string) {
	for _, a := range addrs {
		c, err := net.DialTimeout("tcp", a, 3*time.Second)
		if err != nil {
			fmt.Println("PROBE", a, "blocked")
			continue
		}
		_ = c.Close()
		fmt.Println("PROBE", a, "connects")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
