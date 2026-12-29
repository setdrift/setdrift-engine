// checks every snapshot value a playbook passes to aws, az, gcloud, kubectl or helm, a value the tool could read as something else keeps its command out of the block, and the command is listed to run by hand
// the checks and the quoting are in internal/shellmd, which the translation's RESTORE.md uses too, the names here keep the playbook's code as it reads

package kustomize

import (
	"regexp"

	"setdrift.io/setdrift-engine/internal/shellmd"
)

// the marks shellmd puts around a word ShellWord escaped and a value ArgWord refused, private-use runes Block takes off again
const (
	escapedStart = shellmd.EscapedStart
	escapedMark  = shellmd.EscapedMark
	refusedStart = shellmd.RefusedStart
	refusedMark  = shellmd.RefusedMark
)

// argPrefixes are the starts of a value a cloud CLI, kubectl or helm reads as something other than the value
var argPrefixes = shellmd.ArgPrefixes

// mdEscaper backslash-escapes the ASCII punctuation markdown reads as a link, an image, HTML or an entity
var mdEscaper = shellmd.MDEscaper

// the playbook's names for shellmd's checks and quoting, each is described there
var (
	fitsLine    = shellmd.FitsLine
	hidden      = shellmd.Hidden
	unmark      = shellmd.Unmark
	shellWord   = shellmd.ShellWord
	shown       = shellmd.Shown
	escapeNote  = shellmd.EscapeNote
	argRefused  = shellmd.ArgRefused
	listFlagArg = shellmd.ListFlagArg
	argWord     = shellmd.ArgWord
	urlWord     = shellmd.URLWord
	flagArg     = shellmd.FlagArg
	partWord    = shellmd.PartWord
	refused     = shellmd.Refused
	hasRefused  = shellmd.HasRefused
	comment     = shellmd.Comment
	cell        = shellmd.Cell
	textCell    = shellmd.TextCell
	textPath    = shellmd.TextPath
	autolinked  = shellmd.Autolinked
	oneLine     = shellmd.OneLine
	codeSpan    = shellmd.CodeSpan
	inlineCode  = shellmd.InlineCode
	takeRefused = shellmd.TakeRefused
	byHandNote  = shellmd.ByHandNote
)

// byHandWhy leads the list of commands left out, shellmd.ByHandWhy and the EBS volume IDs the volume commands refuse
const byHandWhy = "Left out to run by hand: a value from the snapshot starts with `-`, `@`,\n" +
	"`[`, `{`, a file or web address, has a hidden character, a comma or space\n" +
	"that splits a list, or isn't an EBS volume ID (`vol-` and hex), which the\n" +
	"command could read as an option, a file to send, a page to fetch or another\n" +
	"item. Check each on the source and run it with the real value:\n\n"

// byHand is a command left out for a refused value, with its values, shellmd.ByHand is defined in internal/shellmd
type byHand = shellmd.ByHand

// ebsVolumeID matches an EBS volume id, vol- and hex digits, the only form a handle the EBS commands use can have
var ebsVolumeID = regexp.MustCompile(`^vol-[0-9a-f]+$`)

// ebsFlagArg is flagArg for an EBS volume id, a handle that isnt one is refused, so the command is left out and listed
// list says the flag is a list, as create-tags' --resources is, listFlagArg is defined above
func ebsFlagArg(flag, id string, list bool) string {
	// checking if its not an EBS volume id, if so its refused
	if !ebsVolumeID.MatchString(id) {
		return flag + "=" + refused(id)
	}
	// checking if the flag is a list, if so its checked as one
	if list {
		return listFlagArg(flag, id)
	}
	return flagArg(flag, id)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
