// Package main writes pkg/redact/wordmodel.go, the letter pairs of words that tell a random token from words run together
// run it from the engine's root, go run ./scripts/wordmodel /usr/share/dict/web2 "$(go list -m -f '{{.Dir}}' k8s.io/api)"
// web2 is Webster's Second International word list, public domain, at /usr/share/dict/web2 on macOS and FreeBSD
// k8s.io/api is the module version go.mod pins, its Go names and comments add the words Kubernetes values are made of, like kubelet, etcd and grpc
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"go/format"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// kubeWeight is how many times a word from k8s.io/api counts against one from web2, web2 has every word once and Kubernetes' words are what values hold
const kubeWeight = 20

// smoothing is added to every pair's count, so a pair no word holds still has a cost
const smoothing = 0.5

var (
	// letters matches a run of letters in a Go file
	letters = regexp.MustCompile(`[A-Za-z]+`)
)

// main reads the word list and the Go files and writes the table, any error is a terminal error
func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/wordmodel <web2> <k8s.io/api dir>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "wordmodel:", redact.Scrub(err))
		os.Exit(1)
	}
}

// run counts the letter pairs of every word and writes their costs
func run(web2, kube string) error {
	// counts[a][b] is how often letter b follows a, a=26 is a word's start and b=26 its end
	var counts [27][27]float64
	add := func(w string, weight float64) {
		prev := 26
		for i := 0; i < len(w); i++ {
			c := int(w[i] - 'a')
			counts[prev][c] += weight
			prev = c
		}
		counts[prev][26] += weight
	}
	f, err := os.Open(web2)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	// adding each word of the list, once each
	for sc.Scan() {
		if w := strings.TrimSpace(sc.Text()); w != "" && letters.FindString(w) == w {
			add(strings.ToLower(w), 1)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(kube, "*", "*", "types.go"))
	if err != nil || len(files) == 0 {
		return fmt.Errorf("no types.go under %s", kube)
	}
	// adding each word of the Go names and comments, a name split at its camel-case words
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, run := range letters.FindAllString(string(b), -1) {
			for _, w := range camelWords(run) {
				if len(w) >= 2 {
					add(strings.ToLower(w), kubeWeight)
				}
			}
		}
	}
	var out bytes.Buffer
	fmt.Fprintln(&out, "// the letter pairs of words, what wordBits in drawn.go measures a token by, written by go run ./scripts/wordmodel, dont edit it")
	fmt.Fprintln(&out, "// the words are web2's, Webster's Second International, and the names and comments of k8s.io/api at the version go.mod pins, weighted", kubeWeight, "times")
	fmt.Fprintln(&out)
	fmt.Fprintln(&out, "package redact")
	fmt.Fprintln(&out)
	fmt.Fprintln(&out, "// pairCost[a][b] is the cost in tenths of a bit of letter b after letter a in a word, a=26 is the word's start and b=26 its end")
	fmt.Fprintln(&out, "var pairCost = [27][27]uint8{")
	// writing each row, the cost is -log2 of the share of a's pairs that go to b
	for a := 0; a < 27; a++ {
		total := 0.0
		for b := 0; b < 27; b++ {
			total += counts[a][b] + smoothing
		}
		fmt.Fprint(&out, "{")
		for b := 0; b < 27; b++ {
			cost := math.Round(-10 * math.Log2((counts[a][b]+smoothing)/total))
			if cost > 255 {
				cost = 255
			}
			fmt.Fprintf(&out, "%d,", int(cost))
		}
		fmt.Fprintln(&out, "},")
	}
	fmt.Fprintln(&out, "}")
	fmt.Fprintln(&out)
	fmt.Fprintln(&out, "// Copyright The SetDrift Authors")
	fmt.Fprintln(&out, "// SPDX-License-Identifier: Apache-2.0")
	src, err := format.Source(out.Bytes())
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join("pkg", "redact", "wordmodel.go"), src, 0o644)
}

// camelWords takes a run of letters and splits it at its camel-case words, an acronym ends before the capital that starts the next word, like EKS and Worker of EKSWorker
func camelWords(run string) []string {
	var out []string
	start := 0
	// going through the letters, starting a word at a capital after a lower-case letter, or at the last capital of an acronym before a lower-case letter
	for i := 1; i < len(run); i++ {
		upper, prevUpper := run[i] >= 'A' && run[i] <= 'Z', run[i-1] >= 'A' && run[i-1] <= 'Z'
		nextLower := i+1 < len(run) && run[i+1] >= 'a' && run[i+1] <= 'z'
		if upper && (!prevUpper || nextLower) {
			out = append(out, run[start:i])
			start = i
		}
	}
	return append(out, run[start:])
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
