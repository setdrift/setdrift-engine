// tells if a run of lower-case letters and digits is words run together, like svcacctk8sprdusw2shop, rather than a random token
// it measures how much shorter a model of words writes the run than a random token would need, a run of random characters almost never comes out shorter
// so the share of random tokens it can take for words is bounded, at most 2 to the minus runOnBits

package redact

import (
	"math"
	"strings"
)

// runOnBits is how many bits shorter the words model must write a run than random characters do for it to be words
// a random run comes out that much shorter with a chance of at most 2 to the minus this, about 1 in a million
const runOnBits = 20

// runOnWordShare is how often the words model starts a word rather than writes one character, an eighth writes English words not in runOnWords well too
const runOnWordShare = 0.125

// runOnWords are the words and abbreviations service accounts, robot users and clusters are named with, environments, regions, clouds, tools and roles
// a word that says its a credential, like token or secret, isnt one, its letters are judged like any others
var runOnWords = strings.Fields(`
	prod prd production staging stage stg dev devel test tst qa uat sandbox sbx demo preview perf live nonprod preprod
	us eu ap sa ca me af uk east west north south central northeast southeast use use1 use2 usw usw1 usw2 euw euw1 euw2 euc1 eun1 apse apne
	usea usea2 uswe uswe2 euwe eune eastus westus centralus northeurope westeurope region zone
	aws gcp azure az aks eks gke kind cloud
	k8s kube kubernetes cluster clusters node nodes pool namespace ns
	svc service services acct account accounts sa user users robot bot bots agent agents runner runners worker workers
	admin reader read writer write readonly readwrite ro rw owner viewer editor operator operators controller controllers
	deploy deployer deployment deployments release releases build builder builds ci cd pipeline pipelines job jobs sync syncer
	helm argo argocd flux fluxcd terraform tf tofu pulumi vault github gh gitlab gl bitbucket jenkins backstage bkstg plugin plugins
	postgres postgresql pg cnpg mysql maria redis mongo mongodb kafka rabbit elastic search db database cache queue
	backup backups archive archiver restore mirror registry repo repos image images chart charts artifact artifacts
	metrics monitor monitoring logging logs log trace tracing alert alerts grafana prometheus loki
	gateway proxy ingress egress mesh dns cert certs tls lb
	infra platform mgmt ops sre iam team core shared common internal external public private
	shop store orders order payments payment billing catalog cart checkout inventory api app apps web web1 frontend backend
	acme data etl batch stream streams
	arm arm64 amd64 x86 x64 v1 v2 v3 v4 v5 01 02 03 001 2023 2024 2025 2026 2027
`)

// runOnIndex finds the words by their first letter, for runOnCost
var runOnIndex = func() [256][]string {
	var idx [256][]string
	// going through the words, filing each under its first byte
	for _, w := range runOnWords {
		idx[w[0]] = append(idx[w[0]], w)
	}
	return idx
}()

// runOnPairs are the 270 or so letter pairs most common in English, most common first, the words model writes the letter after one of them cheaper
var runOnPairs = strings.Fields(`th he in er an re on at en nd ti es or te of ed is it al ar st to nt ng se ha as ou io le ve co me de hi ri ro ic ne ea ra ce
	li ch ll be ma si om ur ca el ta la ns di fo ho pe ec pr no ct us ac ot il tr ly nc et ut ss so rs un lo wa ge ie wh ee wi em ad ol rt po we na ul ni ts mo
	ow pa im mi ai sh ir su id os iv ia am fi ci vi pl ig tu ev ld ry mp fe bl ab gh ty op wo sa ay ex ke fr oo av ag if ap gr od bo sp rd do uc bu ei ov by rm
	ep tt oc fa ef cu rn sc gi da yo cr cl du ga qu ue ff ba ey ls va um pp ua up lu go ht ru ug ds lt pi rc rr eg au ck ew mu br bi pt ak pu ui rg ib tl ny ki
	rk ys ob mm fu ph og ms ye ud mb ip ub oi rl gu dr hr cc tw ft wn nu af hu nn eo vo rv nf xp gn sm fl iz ok nl my gl aw ju oa eq sy sl ps jo lf nv je nk
	kn gs dy hy ze ks xt bs ik dd cy rp sk xi oe oy ws lv dl rf eu dg wr xa yi`)

// runOnNext is, for each lower-case letter, the bits the words model spends on each character that can follow it
// a pair among the 50 most common weighs 16, among the next 100 6, among the rest 2, a pair not listed or a digit 0.6, each letter's weights sum to one
var runOnNext = func() [26][36]float64 {
	rank := map[string]int{}
	// going through the pairs, keeping each one's place
	for i, p := range runOnPairs {
		rank[p] = i + 1
	}
	var bits [26][36]float64
	// going through each letter, weighing what can follow it
	for a := range 26 {
		var w [36]float64
		sum := 0.0
		for b := range 36 {
			w[b] = 0.6
			// checking if its a letter, if so the pair's place sets its weight
			if b < 26 {
				switch r := rank[string(rune('a'+a))+string(rune('a'+b))]; {
				case r > 0 && r <= 50:
					w[b] = 16
				case r > 0 && r <= 150:
					w[b] = 6
				case r > 0:
					w[b] = 2
				}
			}
			sum += w[b]
		}
		for b := range 36 {
			bits[a][b] = -math.Log2(w[b] / sum)
		}
	}
	return bits
}()

// runOnChar gives back the place of c among the 36 lower-case letters and digits, letters first, and false for any other byte
func runOnChar(c byte) (int, bool) {
	switch {
	case c >= 'a' && c <= 'z':
		return int(c - 'a'), true
	case c >= '0' && c <= '9':
		return 26 + int(c-'0'), true
	}
	return 0, false
}

// runOnName tells if s, lower-case letters and digits, is words run together, invoking runOnCost, its defined below
func runOnName(s string) bool {
	cost, ok := runOnCost(s)
	return ok && float64(len(s))*math.Log2(36)-cost >= runOnBits
}

// runOnCost gives back the fewest bits the words model writes s in, and false when s holds a byte other than a lower-case letter or digit
// the model writes s piece by piece, each piece is either one of runOnWords, for the bits to say so and to pick it, or one character, for the bits to say so and its bits after the one before
// its a probability over strings, so a random run of 36 characters is written that many bits shorter than its length times log2(36) with a chance of at most 2 to the minus that many
func runOnCost(s string) (float64, bool) {
	wordBits := -math.Log2(runOnWordShare) + math.Log2(float64(len(runOnWords)))
	charBits := -math.Log2(1 - runOnWordShare)
	// best is the fewest bits writing the first i bytes takes
	best := make([]float64, len(s)+1)
	for i := 1; i <= len(s); i++ {
		best[i] = math.Inf(1)
	}
	// going through each place, trying a character or a word from there
	for i := range len(s) {
		c, ok := runOnChar(s[i])
		if !ok {
			return 0, false
		}
		// a character after a letter costs what the pairs say, after a digit or at the start any is as likely
		bits := charBits + math.Log2(36)
		if i > 0 && s[i-1] >= 'a' && s[i-1] <= 'z' {
			bits = charBits + runOnNext[s[i-1]-'a'][c]
		}
		best[i+1] = min(best[i+1], best[i]+bits)
		// going through the words that start with this byte
		for _, w := range runOnIndex[s[i]] {
			if strings.HasPrefix(s[i:], w) {
				best[i+len(w)] = min(best[i+len(w)], best[i]+wordBits)
			}
		}
	}
	return best[len(s)], true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
