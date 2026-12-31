package redactor

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// the redactor of a run is one process, Serve, that holds the run's Run in memory for the whole run, so every read of the run is judged with what
// every earlier one taught it, and no raw read is ever written: a capture pipes each read straight into Send, which streams it over a unix socket,
// and only the server writes, only what it redacted, into a new file beside the one named, renamed into place, so no file is ever half written
//
// a request is a header line of JSON, {"op": ..., "path": ...}, then its body in chunks, each a 4-byte big-endian length and its bytes,
// and a chunk of length 0 at its end, so a body cut short, its sender killed, is never taken as whole, and the server answers a line of JSON,
// {"rc": 0 | 1 | 3, "why": ...}, 3 when the body couldnt be judged and Unjudged stands in its place, 1 when nothing could be done
//
//	write   the body, a read, redacted to path, which must be inside the run folder
//	learn   the body, a manifest the run applies, its Secrets' values learned
//	values  the body, values the run planted, one a line in base64, learned
//	stop    every file written hidden again with all the run saw, then the server ends
//
// the server ends too when its lifeline, the run's pipe to its stdin, closes, so a run killed by SIGKILL never leaves it behind,
// and it hides every file it wrote again first, with every value the run saw, so a value seen late is hidden in files written before it too

// maxBody is the most one read may be, a larger one is kept only as Unjudged
const maxBody = 512 << 20

// request is a request's header line
type request struct {
	Op   string `json:"op"`
	Path string `json:"path,omitempty"`
}

// reply is the server's answer
type reply struct {
	RC  int    `json:"rc"`
	Why string `json:"why,omitempty"`
}

// Server is a run's redactor, its Run and the files it wrote, by path
type Server struct {
	run  *Run
	root string

	mu    sync.Mutex
	wrote map[string]bool
	ln    net.Listener
	once  sync.Once
	done  chan struct{}
}

// Serve takes a socket's path, the run folder every write must be inside, the run and its lifeline, and answers requests until a stop
// request or the lifeline's end, then hides every file it wrote again
func Serve(sock, root string, run *Run, lifeline io.Reader) error {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		ln.Close()
		return err
	}
	s := &Server{run: run, root: real, wrote: map[string]bool{}, ln: ln, done: make(chan struct{})}
	if lifeline != nil {
		go func() {
			_, _ = io.Copy(io.Discard, lifeline)
			s.end()
		}()
	}
	// wg counts the requests in flight, all every handler, a stop's too, which answers once the files are hidden again
	var wg, all sync.WaitGroup
	for {
		c, err := ln.Accept()
		if err != nil {
			break
		}
		wg.Add(1)
		all.Add(1)
		go func() {
			defer all.Done()
			var once sync.Once
			release := func() { once.Do(wg.Done) }
			defer release()
			s.handle(c, release)
		}()
	}
	wg.Wait()
	s.rehide()
	_ = os.Remove(sock)
	close(s.done)
	all.Wait()
	return nil
}

// end stops taking requests
func (s *Server) end() {
	s.once.Do(func() { s.ln.Close() })
}

// rehide hides every file the server wrote again, with every value the run saw
func (s *Server) rehide() {
	s.mu.Lock()
	paths := make([]string, 0, len(s.wrote))
	for p := range s.wrote {
		paths = append(paths, p)
	}
	s.mu.Unlock()
	sort.Strings(paths)
	for _, p := range paths {
		b, err := os.ReadFile(p) //#nosec G304 -- a file this server wrote
		if err != nil || strings.HasPrefix(string(b), Unjudged) {
			continue
		}
		if h := s.run.Hide(string(b)); h != string(b) {
			if err := writeOver(p, []byte(h)); err != nil {
				_ = os.Remove(p)
			}
		}
	}
}

// handle answers one request, a stop only once every file is hidden again, release says it no longer counts as a request in flight
func (s *Server) handle(c net.Conn, release func()) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Hour))
	br := bufio.NewReader(c)
	answer := func(rc int, why string) {
		b, _ := json.Marshal(reply{RC: rc, Why: why})
		_, _ = c.Write(append(b, '\n'))
	}
	hl, err := br.ReadString('\n')
	if err != nil {
		return
	}
	var req request
	if json.Unmarshal([]byte(hl), &req) != nil {
		answer(1, "the request didnt parse")
		return
	}
	if req.Op == "stop" {
		s.end()
		release()
		<-s.done
		answer(0, "")
		return
	}
	body, whole, big := readBody(br)
	if !whole {
		// its sender ended before the body did, so nothing of it is kept
		return
	}
	switch req.Op {
	case "write":
		p, err := s.inside(req.Path)
		if err != nil {
			answer(1, redact.Scrub(err))
			return
		}
		rc := 0
		var out []byte
		if big {
			out, rc = Stand(fmt.Errorf("%w: it is over %d bytes", ErrUnjudged, maxBody)), 3
		} else if out, err = s.run.Redact(p, body); errors.Is(err, ErrUnjudged) {
			out, rc = Stand(err), 3
		} else if err != nil {
			answer(1, "it couldnt be redacted")
			return
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			answer(1, "its folder couldnt be made")
			return
		}
		if err := writeOver(p, out); err != nil {
			_ = os.Remove(p)
			answer(1, "it couldnt be written")
			return
		}
		s.mu.Lock()
		s.wrote[p] = true
		s.mu.Unlock()
		answer(rc, "")
	case "learn":
		if big || s.run.LearnManifest(body) != nil {
			answer(1, "the manifest didnt parse, so its Secrets arent known")
			return
		}
		answer(0, "")
	case "values":
		if _, err := s.run.LearnValues(strings.NewReader(string(body))); big || err != nil {
			answer(1, "the values couldnt be read")
			return
		}
		answer(0, "")
	default:
		answer(1, "no such request")
	}
}

// inside gives a write's path, made absolute and clean, when it and its folder, links resolved, are inside the run folder, and not a link itself
func (s *Server) inside(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", errors.New("the path isnt absolute")
	}
	p = filepath.Clean(p)
	dir := filepath.Dir(p)
	// the nearest folder that is there, links resolved, must be inside the run folder
	d := dir
	for {
		if _, err := os.Lstat(d); err == nil {
			break
		}
		d = filepath.Dir(d)
	}
	real, err := filepath.EvalSymlinks(d)
	if err != nil {
		return "", err
	}
	if real != s.root && !strings.HasPrefix(real, s.root+string(os.PathSeparator)) {
		return "", errors.New("the path isnt inside the run folder")
	}
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("the path is a link")
	}
	return filepath.Join(real, strings.TrimPrefix(dir, d), filepath.Base(p)), nil
}

// readBody reads a body's chunks, and tells if its end came, and if it was larger than maxBody, whose rest is read and dropped
func readBody(br *bufio.Reader) (body []byte, whole, big bool) {
	var n [4]byte
	for {
		if _, err := io.ReadFull(br, n[:]); err != nil {
			return nil, false, false
		}
		l := int(binary.BigEndian.Uint32(n[:]))
		if l == 0 {
			if big {
				body = nil
			}
			return body, true, big
		}
		if big || len(body)+l > maxBody {
			big = true
			body = nil
			if _, err := io.CopyN(io.Discard, br, int64(l)); err != nil {
				return nil, false, false
			}
			continue
		}
		at := len(body)
		body = append(body, make([]byte, l)...)
		if _, err := io.ReadFull(br, body[at:]); err != nil {
			return nil, false, false
		}
	}
}

// Send takes a socket's path, a request and its body, streams the body to the server in chunks, and gives back its answer's code and why,
// waiting up to 30 seconds for the server to listen, an error when it couldnt be reached or ended before it answered
func Send(sock, op, path string, body io.Reader) (int, string, error) {
	var c net.Conn
	var err error
	for wait := time.Now().Add(30 * time.Second); ; {
		if c, err = net.Dial("unix", sock); err == nil || time.Now().After(wait) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return 1, "", err
	}
	defer c.Close()
	h, _ := json.Marshal(request{Op: op, Path: path})
	w := bufio.NewWriterSize(c, 64<<10)
	if _, err := w.Write(append(h, '\n')); err != nil {
		return 1, "", err
	}
	if op != "stop" {
		buf := make([]byte, 64<<10)
		var n [4]byte
		for body != nil {
			k, rerr := body.Read(buf)
			if k > 0 {
				binary.BigEndian.PutUint32(n[:], uint32(k))
				if _, err := w.Write(n[:]); err != nil {
					return 1, "", err
				}
				if _, err := w.Write(buf[:k]); err != nil {
					return 1, "", err
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				// a body that couldnt be read whole is never sent as whole, no end chunk follows it
				return 1, "", rerr
			}
		}
		binary.BigEndian.PutUint32(n[:], 0)
		if _, err := w.Write(n[:]); err != nil {
			return 1, "", err
		}
	}
	if err := w.Flush(); err != nil {
		return 1, "", err
	}
	l, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return 1, "", fmt.Errorf("the redactor ended before it answered")
	}
	var r reply
	if json.Unmarshal([]byte(l), &r) != nil {
		return 1, "", fmt.Errorf("the redactor's answer didnt parse")
	}
	return r.RC, r.Why, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
