// tells if a run of lower-case letters and digits is words run together, like svcacctk8sprdusw2shop, rather than a random token
// its the collector's run-on check written again, with the same words, pairs and limits, so the gatekeeper stops flagging what the collector stops redacting
// it shares no code with pkg/redact, a test checks the two judge a corpus of names alike

package contract

import (
	"math"
	"strings"
)

// the limits a run must pass to be words, the same as the collector's
const (
	// wordsSavedBits is how many bits shorter the words model must write a run than random characters do, a random run passes with a chance of at most 2 to the minus this
	wordsSavedBits = 20
	// wordsShare is how often the words model starts a word rather than writes one character
	wordsShare = 0.125
	// wordsCoverTenths is the share in tenths of a run its words must cover
	wordsCoverTenths = 4
	// wordsUnlikelyMax is how many unlikely characters, neither in a word nor a letter after one of the 150 most common pairs, a stretch between words can hold before it rules a run out
	wordsUnlikelyMax = 2
	// wordsCommonPairs is how many of the most common pairs make a letter after them likely
	wordsCommonPairs = 150
)

// nameWords are the words and abbreviations service accounts, robot users and clusters are named with
var nameWords = strings.Fields(`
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

// letterPairs are the letter pairs most common in English, most common first
var letterPairs = strings.Fields(`th he in er an re on at en nd ti es or te of ed is it al ar st to nt ng se ha as ou io le ve co me de hi ri ro ic ne ea ra ce
	li ch ll be ma si om ur ca el ta la ns di fo ho pe ec pr no ct us ac ot il tr ly nc et ut ss so rs un lo wa ge ie wh ee wi em ad ol rt po we na ul ni ts mo
	ow pa im mi ai sh ir su id os iv ia am fi ci vi pl ig tu ev ld ry mp fe bl ab gh ty op wo sa ay ex ke fr oo av ag if ap gr od bo sp rd do uc bu ei ov by rm
	ep tt oc fa ef cu rn sc gi da yo cr cl du ga qu ue ff ba ey ls va um pp ua up lu go ht ru ug ds lt pi rc rr eg au ck ew mu br bi pt ak pu ui rg ib tl ny ki
	rk ys ob mm fu ph og ms ye ud mb ip ub oi rl gu dr hr cc tw ft wn nu af hu nn eo vo rv nf xp gn sm fl iz ok nl my gl aw ju oa eq sy sl ps jo lf nv je nk
	kn gs dy hy ze ks xt bs ik dd cy rp sk xi oe oy ws lv dl rf eu dg wr xa yi`)

// pairPlace is each of letterPairs' place among them, from 1
var pairPlace = func() map[string]int {
	m := make(map[string]int, len(letterPairs))
	for i, p := range letterPairs {
		m[p] = i + 1
	}
	return m
}()

// afterLetter is, for each lower-case letter, the bits the words model spends on each of the 36 characters after it, letters then digits
// a pair among the 50 most common weighs 16, among the next 100 6, among the rest 2, a pair not listed or a digit 0.6
var afterLetter = func() [26][36]float64 {
	var bits [26][36]float64
	for a := range 26 {
		var w [36]float64
		total := 0.0
		for b := range 36 {
			w[b] = 0.6
			if b < 26 {
				p := pairPlace[string([]byte{byte('a' + a), byte('a' + b)})]
				switch {
				case p > 0 && p <= 50:
					w[b] = 16
				case p > 0 && p <= 150:
					w[b] = 6
				case p > 0:
					w[b] = 2
				}
			}
			total += w[b]
		}
		for b := range 36 {
			bits[a][b] = -math.Log2(w[b] / total)
		}
	}
	return bits
}()

// lowerAlnum tells if s is only lower-case letters and digits
func lowerAlnum(s string) bool {
	return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789") == ""
}

// wordsRunTogether tells if s, lower-case letters and digits, is words run together
// the words model writes s piece by piece, a word of nameWords or one character, the cheapest writing must save wordsSavedBits over random characters,
// its words must cover wordsCoverTenths of s, and no stretch between them can hold wordsUnlikelyMax unlikely characters
func wordsRunTogether(s string) bool {
	if !lowerAlnum(s) {
		return false
	}
	n := len(s)
	wordCost := -math.Log2(wordsShare) + math.Log2(float64(len(nameWords)))
	charCost := -math.Log2(1 - wordsShare)
	cost := make([]float64, n+1)
	prev := make([]int, n+1)
	for i := 1; i <= n; i++ {
		cost[i] = math.Inf(1)
	}
	// going forward, trying one character or a word from each place
	for i := 0; i < n; i++ {
		c := strings.IndexByte("abcdefghijklmnopqrstuvwxyz0123456789", s[i])
		one := charCost + math.Log2(36)
		if i > 0 && s[i-1] >= 'a' && s[i-1] <= 'z' {
			one = charCost + afterLetter[s[i-1]-'a'][c]
		}
		if cost[i]+one < cost[i+1] {
			cost[i+1], prev[i+1] = cost[i]+one, i
		}
		for _, w := range nameWords {
			if w[0] == s[i] && strings.HasPrefix(s[i:], w) && cost[i]+wordCost < cost[i+len(w)] {
				cost[i+len(w)], prev[i+len(w)] = cost[i]+wordCost, i
			}
		}
	}
	// going back over the cheapest writing, counting the characters in words and the unlikely ones between them
	inWords, unlikely, worst := 0, 0, 0
	for end := n; end > 0; end = prev[end] {
		start := prev[end]
		if end-start > 1 {
			inWords += end - start
			unlikely = 0
			continue
		}
		if end >= 2 && s[end-2] >= 'a' && s[end-2] <= 'z' && s[end-1] >= 'a' && s[end-1] <= 'z' {
			if p := pairPlace[s[end-2:end]]; p > 0 && p <= wordsCommonPairs {
				continue
			}
		}
		unlikely++
		worst = max(worst, unlikely)
	}
	return float64(n)*math.Log2(36)-cost[n] >= wordsSavedBits && inWords*10 >= n*wordsCoverTenths && worst < wordsUnlikelyMax
}

// lowerLetters tells if s is only lower-case letters
func lowerLetters(s string) bool {
	return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz") == ""
}

// letterWords are nameWords of letters only, the words lettersAreWords writes with
var letterWords = func() []string {
	var out []string
	for _, w := range nameWords {
		if lowerLetters(w) {
			out = append(out, w)
		}
	}
	return out
}()

// afterLetterOnly is afterLetter over the 26 letters only, the same weights with the digits left out
var afterLetterOnly = func() [26][26]float64 {
	var bits [26][26]float64
	for a := range 26 {
		var w [26]float64
		total := 0.0
		for b := range 26 {
			w[b] = 0.6
			p := pairPlace[string([]byte{byte('a' + a), byte('a' + b)})]
			switch {
			case p > 0 && p <= 50:
				w[b] = 16
			case p > 0 && p <= 150:
				w[b] = 6
			case p > 0:
				w[b] = 2
			}
			total += w[b]
		}
		for b := range 26 {
			bits[a][b] = -math.Log2(w[b] / total)
		}
	}
	return bits
}()

// lettersAreWords tells if s, lower-case letters only, is words, like externalsecrets, the collector's side check written again
// the words model writes s a word of letterWords or one letter at a time, the cheapest writing must save wordsSavedBits over log2(26) a letter
// theres no share of s its words must cover and no limit on unlikely letters, a random run of letters passes with a chance of at most 2 to the minus wordsSavedBits
func lettersAreWords(s string) bool {
	if !lowerLetters(s) {
		return false
	}
	n := len(s)
	wordCost := -math.Log2(wordsShare) + math.Log2(float64(len(letterWords)))
	charCost := -math.Log2(1 - wordsShare)
	cost := make([]float64, n+1)
	for i := 1; i <= n; i++ {
		cost[i] = math.Inf(1)
	}
	// going forward, trying one letter or a word from each place
	for i := 0; i < n; i++ {
		one := charCost + math.Log2(26)
		if i > 0 {
			one = charCost + afterLetterOnly[s[i-1]-'a'][s[i]-'a']
		}
		cost[i+1] = min(cost[i+1], cost[i]+one)
		for _, w := range letterWords {
			if w[0] == s[i] && strings.HasPrefix(s[i:], w) {
				cost[i+len(w)] = min(cost[i+len(w)], cost[i]+wordCost)
			}
		}
	}
	return float64(n)*math.Log2(26)-cost[n] >= wordsSavedBits
}

// minSideRun is the length of the shortest run beside a run-on name randomBeside judges, the same as the collector's, shorter than minTokenRun so a random tail of 14 is caught
const minSideRun = 12

// randomBeside tells if a run of u other than longest, which wordsRunTogether read as words, is lower case, holds a digit or holds both cases, and isnt words, so a name doesnt hide a token beside it
// in both cases words are camelName's, in lower-case letters only lettersAreWords', with a digit wordsRunTogether's, theres no entropy floor, a random run of 12 to 16 often repeats a character
func randomBeside(u, longest string) bool {
	passed := false
	for _, r := range userSeparators.Split(u, -1) {
		if r == longest && !passed {
			passed = true
			continue
		}
		if len(r) < minSideRun {
			continue
		}
		both := strings.ToLower(r) != r && strings.ToUpper(r) != r
		if !both && !strings.ContainsAny(r, "0123456789") && strings.ToLower(r) != r {
			continue
		}
		var words bool
		switch {
		case both:
			words = camelName(r)
		case lowerLetters(r):
			words = lettersAreWords(r)
		default:
			words = wordsRunTogether(r)
		}
		if words {
			continue
		}
		return true
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
