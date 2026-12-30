// the snapshot scan command, it reads what an export wrote and lists each value this version's redactor would replace, by path and rule, never the value
// an export an older version wrote can hold a credential that version missed, this is how to find each one to rotate

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/spf13/cobra"
	yamlv3 "go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
	yamlv2 "sigs.k8s.io/yaml/goyaml.v2"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	"setdrift.io/setdrift-engine/pkg/snapshot/seal"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// scanHit is one value found, the file its in, the object, the path and the rule
type scanHit struct {
	file, object, path, why string
}

// newSnapshotScanCmd builds snapshot scan, it walks the files and directories given and lists the hits by rule
// it ends with exit status 1 when it finds any, so a script can stop on it, and with --strict when it skipped a file too
func newSnapshotScanCmd() *cobra.Command {
	var strict bool
	cmd := &cobra.Command{
		Use:   "scan <path>...",
		Short: "List values in an export or snapshot that look like credentials, by path and rule, never the value",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// invoking scanPaths to walk each path and scan each file in it, its defined below
			sc := scanPaths(args)
			hits, errs, files := sc.hits, sc.errs, sc.files
			// invoking writeScan to list the hits, its defined below
			writeScan(cmd.OutOrStdout(), hits)
			// checking if any file under a directory wasnt a kind scan reads, if so each is named, so none is skipped without saying so
			notRead := ""
			if len(sc.skipped) > 0 {
				skipped := text.Plural(len(sc.skipped), "path skipped, not scanned", "paths skipped, not scanned")
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", skipped, strings.Join(sc.skipped, ", "))
				notRead = ". " + skipped + ", listed above"
			}
			// checking if no file was scanned and nothing else went wrong, if so its an error, as nothing was read to call clean
			if files == 0 && len(errs) == 0 {
				errs = append(errs, errors.New("no file under the paths given is one scan reads, so nothing was scanned"))
			}
			// checking if any file couldnt be scanned, if so its never called clean, and each error is given back
			if len(errs) > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s scanned, %s, %s%s\n", text.Plural(files, "file", "files"),
					text.Plural(len(hits), "value looks like a credential", "values look like credentials"), text.Plural(len(errs), "path wasn't scanned", "paths weren't scanned"), notRead)
				return errors.Join(errs...)
			}
			// checking if nothing was found
			if len(hits) == 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s scanned, no value looks like a credential%s\n", text.Plural(files, "file", "files"), notRead)
				// checking if --strict is set and a file was skipped, if so its exit status 1, as what was skipped wasnt called clean
				if strict && len(sc.skipped) > 0 {
					return &exitError{code: 1}
				}
				return nil
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "%s scanned, %s. %s in the files in clear: rotate it, then export again%s\n",
				text.Plural(files, "file", "files"), text.Plural(len(hits), "value looks like a credential", "values look like credentials"), text.Word(len(hits), "It is", "Each is"), notRead)
			return &exitError{code: 1}
		},
	}
	cmd.Flags().BoolVar(&strict, "strict", false, "End with exit status 1 when a file under a directory was skipped, not only when a value looks like a credential")
	return cmd
}

// scanRun is what a scan found, the hits, the paths that couldnt be scanned, the files under a directory of a kind it doesnt read, each with why, and the count of files scanned
type scanRun struct {
	hits    []scanHit
	errs    []error
	skipped []string
	files   int
	// walked is each directory walked, by its path with links resolved, so a loop of links ends and a directory is read once
	walked map[string]bool
}

// scanPaths takes the paths given and scans each, a directory is walked with everything under it, links followed
// a file that errors is noted and the walk goes on, so one bad file doesnt hide the rest
func scanPaths(paths []string) *scanRun {
	sc := &scanRun{walked: map[string]bool{}}
	for _, root := range paths {
		// checking what the path is, a link is followed, so a root that links to a directory is walked
		fi, err := os.Stat(root)
		if err != nil {
			sc.errs = append(sc.errs, err)
			continue
		}
		switch {
		case fi.IsDir():
			sc.walk(root)
		case fi.Mode().IsRegular():
			sc.file(root, true)
		default:
			sc.errs = append(sc.errs, fmt.Errorf("%s: isn't a file or directory, so it wasn't scanned", root))
		}
	}
	return sc
}

// walk takes a directory and scans everything under it, a link to a directory is followed unless that directory was walked already, which ends a loop
// a .git directory is listed as not scanned, as its Git's own store, packed and compressed, and the history isnt what scan reads
func (sc *scanRun) walk(dir string) {
	// invoking filepath.EvalSymlinks to find the directory the path resolves to
	resolved, err := filepath.EvalSymlinks(dir)
	if err == nil {
		resolved, err = filepath.Abs(resolved)
	}
	if err != nil {
		sc.errs = append(sc.errs, fmt.Errorf("%s: %w", dir, err))
		return
	}
	// checking if its been walked already, through a link or as another path given, if so its files were scanned there
	if sc.walked[resolved] {
		return
	}
	sc.walked[resolved] = true
	entries, err := os.ReadDir(dir)
	if err != nil {
		sc.errs = append(sc.errs, err)
		return
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		// checking what the entry is, a link is followed to what it points at, a link to nothing is an error
		fi, err := os.Stat(p)
		if err != nil {
			sc.errs = append(sc.errs, fmt.Errorf("%s: can't be read, so it wasn't scanned: %w", p, errors.Unwrap(err)))
			continue
		}
		switch {
		case fi.IsDir() && e.Name() == ".git":
			sc.skip(p, "a Git directory, Git's own packed store")
		case fi.IsDir():
			sc.walk(p)
		case fi.Mode().IsRegular():
			sc.file(p, false)
		default:
			// a socket, device or pipe isnt read, as reading one could block
			sc.skip(p, specialFile)
		}
	}
}

// skip takes a path under a directory that isnt read and why, and lists it as not scanned
func (sc *scanRun) skip(p, why string) {
	sc.skipped = append(sc.skipped, p+" ("+why+")")
}

// file takes a file and whether it was named on its own, and scans it
// one named of a kind scan doesnt read is an error, one under a directory is listed as not scanned, each with why
func (sc *scanRun) file(p string, named bool) {
	// invoking scanFile to read the objects in the file and scan each, its defined below
	// a file that doesnt parse is an error, and the hits its lines gave as text are listed too
	// a document too big to parse is listed as not scanned under a directory, an error named on its own, the file's other documents are still scanned
	found, why, bigDocs, err := scanFile(p)
	for _, d := range bigDocs {
		if named {
			sc.errs = append(sc.errs, fmt.Errorf("%s: %s", p, d))
		} else {
			sc.skip(p, d)
		}
	}
	switch {
	case err != nil:
		sc.errs = append(sc.errs, fmt.Errorf("%s: %w", p, err))
		sc.hits = append(sc.hits, found...)
	case why == "":
		sc.files++
		sc.hits = append(sc.hits, found...)
	case named && strings.Contains(why, notParsed):
		sc.errs = append(sc.errs, fmt.Errorf("%s: %s", p, why))
	case named && strings.HasPrefix(why, "over "):
		sc.errs = append(sc.errs, fmt.Errorf("%s: is %s, so it wasn't scanned, scan reads a snapshot up to %s and any other file up to %s", p, why, mib(snapshotCap), mib(textCap)))
	case named:
		sc.errs = append(sc.errs, fmt.Errorf("%s: is %s, so it wasn't scanned, scan reads manifests, snapshots and other text files", p, why))
	default:
		sc.skip(p, why)
	}
}

// exportDocs are the files export writes at its root for people to read, their commands name secret-like keys, so theyre not read there
var exportDocs = map[string]bool{"README.md": true, "RESTORE.md": true}

// exportDoc takes a file, as its link resolves, and tells if its the README.md or RESTORE.md export writes, one at the root of an export, beside its .setdrift-export
func exportDoc(p string) bool {
	if !exportDocs[filepath.Base(p)] {
		return false
	}
	// checking if the directory is an export's root, invoking kustomize.ExportInfoFile, its defined in pkg/emit/kustomize/exportinfo.go
	fi, err := os.Lstat(filepath.Join(filepath.Dir(p), kustomize.ExportInfoFile))
	return err == nil && fi.Mode().IsRegular()
}

// compressedMagic are the first bytes of the compressed formats, gzip, zstd, bzip2, xz and zip
var compressedMagic = [][]byte{{0x1f, 0x8b}, {0x28, 0xb5, 0x2f, 0xfd}, []byte("BZh"), {0xfd, '7', 'z', 'X', 'Z', 0}, []byte("PK\x03\x04")}

// textOf takes a file's bytes and gives them back as UTF-8 text, decoding UTF-16 with a byte order mark and taking off a UTF-8 one
// it gives back why when its not text, compressed, binary, UTF-7 or not UTF-8
func textOf(b []byte) ([]byte, string) {
	// checking if its UTF-16 with a byte order mark, if so its decoded
	if len(b) >= 2 && ((b[0] == 0xff && b[1] == 0xfe) || (b[0] == 0xfe && b[1] == 0xff)) {
		if len(b)%2 != 0 {
			return nil, "not UTF-8 or UTF-16 text"
		}
		// unit reads the code unit at i in the byte order the mark gives
		unit := func(i int) rune {
			if b[0] == 0xff {
				return rune(b[i]) | rune(b[i+1])<<8
			}
			return rune(b[i])<<8 | rune(b[i+1])
		}
		// decoding straight into UTF-8, so the file is held once more at most, not as code units and runes too
		out := make([]byte, 0, len(b))
		for i := 2; i+1 < len(b); i += 2 {
			r := unit(i)
			// checking if its the first half of a pair, if so the next unit is the second half
			if utf16.IsSurrogate(r) && i+3 < len(b) {
				r = utf16.DecodeRune(r, unit(i+2))
				i += 2
			}
			// checking if it decoded whole, a lone surrogate decodes as the replacement character, and a NUL means its binary
			if r == utf8.RuneError || r == 0 || utf16.IsSurrogate(r) {
				return nil, "not UTF-8 or UTF-16 text"
			}
			out = utf8.AppendRune(out, r)
		}
		return out, ""
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	// checking if it starts with UTF-7's byte order mark, if so its not read, as read as ASCII its encoded text would look clean
	if len(b) >= 4 && bytes.HasPrefix(b, []byte("+/v")) && bytes.IndexByte([]byte("89+/"), b[3]) >= 0 {
		return nil, "UTF-7 text, which scan doesn't decode"
	}
	// checking if it starts as a compressed file does
	for _, m := range compressedMagic {
		if bytes.HasPrefix(b, m) {
			return nil, "compressed"
		}
	}
	// checking if its text, a NUL byte means its binary
	if bytes.IndexByte(b, 0) >= 0 {
		return nil, "binary"
	}
	if !utf8.Valid(b) {
		return nil, "not UTF-8 text"
	}
	return b, ""
}

// scanFile takes a file and gives back the hits in it, and why when its not a kind of file scan reads, like compressed or not text
// it reads manifests in YAML or JSON (.yaml, .yml, .json and the .redacted copies an export writes), and snapshots (.pb, .pb.zst and the readable .json), the extension in any case
// any other file thats text, like a .txt, a .md or a .yaml.bak, is read one line at a time as text, the README.md and RESTORE.md at an export's root arent
// a link is judged by the file it links to, its name and where it is, not the link's own
// bigDocs names each YAML or JSON document over docCap, which isnt parsed, the file's other documents are
func scanFile(p string) (hits []scanHit, why string, bigDocs []string, err error) {
	// invoking filepath.EvalSymlinks to find the file a link resolves to
	target, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, "", nil, err
	}
	// invoking scanTarget to read the file it resolves to, its defined below
	hits, why, bigDocs, err = scanTarget(p, target)
	return hits, why, bigDocs, err
}

// scanTarget is scanFile for the file p resolves to, target
func scanTarget(p, target string) ([]scanHit, string, []string, error) {
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(target)), ".redacted")
	ext := filepath.Ext(name)
	// checking if its a snapshot, a manifest, or neither
	switch {
	case strings.HasSuffix(name, ".pb") || strings.HasSuffix(name, ".pb.zst"):
		// invoking readCapped to read it once, refusing a special file and one over the cap, its defined below
		b, why, err := readCapped(target, snapshotCap)
		if err != nil || why != "" {
			return nil, why, nil, err
		}
		// checking if its the readable JSON and over docCap, if so its not parsed, as parsing JSON takes many times its size
		if t := bytes.TrimSpace(b); !snapshot.IsCompressed(b) && len(t) > 0 && t[0] == '{' && int64(len(b)) > docCap {
			return nil, bigSnapshot(""), nil, nil
		}
		// invoking snapshot.Parse to read the snapshot, its defined in pkg/snapshot/snapshot.go
		// its error is left out, as the JSON decoder's text can quote a key or value
		s, err := snapshot.Parse(b)
		if err != nil {
			return nil, "", nil, errors.New("doesn't parse as a snapshot, so it wasn't scanned (content left out of this error, as it may hold secrets)")
		}
		// invoking protobufHidden to refuse a value the parse hid, its defined below
		if err := protobufHidden(b, s); err != nil {
			return nil, "", nil, err
		}
		var hits []scanHit
		// invoking snapshotRest to scan the values outside the manifests, its defined below
		rest, err := snapshotRest(b, s)
		if err != nil {
			return nil, "", nil, err
		}
		for _, h := range redact.ScanValues(rest) {
			hits = append(hits, scanHit{file: p, object: "the snapshot, outside its manifests", path: h.Path, why: h.Why})
		}
		// going through each resource's manifest
		for i, r := range s.GetResources() {
			doc := []byte(r.GetManifestJson())
			var m map[string]any
			// checking if the manifest parses, one that doesnt is an error, never skipped as clean, and its text is left out
			// invoking hiddenValue to find a value json.Unmarshal would drop, like a key given twice, as JSON is YAML, its defined below
			h, err := hiddenValue(doc)
			if err != nil || json.Unmarshal(doc, &m) != nil {
				return nil, "", nil, fmt.Errorf("resource %d's manifest doesn't parse as JSON, so the snapshot wasn't scanned (content left out of this error, as it may hold secrets)", i+1)
			}
			if err := hiddenError(h, fmt.Sprintf("resource %d's manifest", i+1)); err != nil {
				return nil, "", nil, err
			}
			// invoking scanObject, its defined below
			hits = append(hits, scanObject(p, m)...)
		}
		return hits, "", nil, nil
	case ext == ".yaml" || ext == ".yml" || ext == ".json":
		// invoking readCapped to read it once, refusing a special file and one over the cap, its defined below
		raw, why, err := readCapped(target, textCap)
		if err != nil || why != "" {
			return nil, why, nil, err
		}
		// invoking textOf to decode UTF-16, a file thats not text is an error, as a manifest is text, its defined above
		b, why := textOf(raw)
		if why != "" {
			return nil, "", nil, fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: it's %s", why)
		}
		// invoking commentHits to read every comment in the file as text, as a credential can be left in one, its defined below
		// its the file's own lines, so a comment the parser drops, like one on a --- line or after a ..., is read too
		var hits []scanHit
		// scanPart scans one part as eachDocument gives it, so only one document's parse is held at a time
		scanPart := func(pt docPart) {
			// checking if its a document's anchor names and tags, if so each is scanned as a value
			if pt.names != nil {
				for _, h := range redact.ScanValues(pt.names) {
					hits = append(hits, scanHit{file: p, object: fmt.Sprintf("document %d, an anchor or tag", pt.doc), path: "read as a value", why: h.Why})
				}
				return
			}
			// checking if its an object, if so its scanned as one, the values around the objects are scanned as plain values
			if pt.object != nil {
				hits = append(hits, scanObject(p, pt.object)...)
				return
			}
			// invoking redact.ScanValues, its defined in pkg/redact/embedded.go
			for _, h := range redact.ScanValues(pt.rest) {
				hits = append(hits, scanHit{file: p, object: fmt.Sprintf("document %d, outside its objects", pt.doc), path: h.Path, why: h.Why})
			}
		}
		// invoking eachDocument to parse and scan the file one document at a time, its defined below
		big, docs, err := eachDocument(b, scanPart)
		// checking if the file doesnt parse, if so its an error, not a clean file
		// invoking textLines to still find a value in its lines read as text, its defined below
		if err != nil {
			return textLines(p, b), "", nil, err
		}
		// checking if every document was too big to parse, if so the file wasnt scanned at all
		if len(big) > 0 && len(big) == docs {
			// invoking bigDocument to say why, pointing a snapshot's readable JSON to its .pb.zst, its defined below
			return nil, bigDocument(target, big[0], 0), nil, nil
		}
		var bigDocs []string
		for _, d := range big {
			bigDocs = append(bigDocs, bigDocument(target, d, d.n))
		}
		return append(commentHits(p, b), hits...), "", bigDocs, nil
	}
	// checking if its the README.md or RESTORE.md an export writes, if so its not read, as the commands in them name secret-like keys and would be listed as values
	if exportDoc(target) {
		return nil, "the " + filepath.Base(target) + " export writes, its commands name secret-like keys", nil, nil
	}
	// invoking readCapped to read it once, refusing a special file and one over the cap, its defined below
	raw, why, err := readCapped(target, textCap)
	if err != nil || why != "" {
		return nil, why, nil, err
	}
	// invoking textOf to decode UTF-16 and tell a file thats not text, its defined above
	b, why := textOf(raw)
	if why != "" {
		return nil, why, nil, nil
	}
	// invoking textLines to read its lines as text, its defined below
	return textLines(p, b), "", nil, nil
}

// snapshotCap is the most scan reads of a .pb or .pb.zst, seal.MaxDecompressed, a variable for tests
var snapshotCap int64 = seal.MaxDecompressed

// textCap is the most scan reads of any other file, parsing YAML or JSON takes many times its size
var textCap int64 = 64 << 20

// docCap is the largest YAML or JSON document scan parses, a Kubernetes object is at most about 1.5 MiB, etcd's limit
var docCap int64 = 16 << 20

// mib takes a cap and says it in MiB, like 64 MiB
func mib(n int64) string { return strconv.FormatInt(n>>20, 10) + " MiB" }

// specialFile is why a pipe, socket or device isnt scanned
const specialFile = "a special file, like a pipe, socket or device"

// readCapped takes a file and a cap and reads it whole, giving back why when its not read, a special file or one over the cap
// the file a path resolves to is looked at first without opening it, so a device or pipe is never opened
// then its opened once without blocking and judged again by its open handle, so one swapped in between is refused too, and a pipe is never waited on
func readCapped(p string, max int64) ([]byte, string, error) {
	// checking if its a regular file before opening it, invoking os.Lstat so a link is judged as a link, scanFile gives the path links resolve to
	if fi, err := os.Lstat(p); err != nil {
		return nil, "", err
	} else if !fi.Mode().IsRegular() {
		return nil, specialFile, nil
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	// checking if its not a regular file, if so its not read, as reading one could block or never end
	if !fi.Mode().IsRegular() {
		return nil, specialFile, nil
	}
	// invoking cappedRead to read it within the cap, its defined below
	return cappedRead(f, fi.Size(), max)
}

// cappedRead takes an open file, the size it had, and a cap, and reads it, giving back why when its over the cap
// one whose size is over the cap isnt read at all, and the read stops one byte past the cap, so a file that grows while its read still cant fill the memory
func cappedRead(r io.Reader, size, max int64) ([]byte, string, error) {
	if size > max {
		return nil, "over " + mib(max), nil
	}
	// invoking readUpTo to read no more than one byte past the cap, its defined below
	b, over, err := readUpTo(r, max)
	if err != nil {
		return nil, "", err
	}
	if over {
		return nil, "over " + mib(max), nil
	}
	return b, "", nil
}

// readUpTo takes a reader and a cap and reads it to its end, giving back whether it held more than the cap, reading at most one byte past it
func readUpTo(r io.Reader, max int64) ([]byte, bool, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, false, err
	}
	return b, int64(len(b)) > max, nil
}

// lineKey matches a line of a key and its value, key: value as YAML writes it or "key": value as JSON does, the key a plain name so its safe to show
// a JSON key needs no space after its colon, as a minifier writes it, a YAML key does, so a URL like postgres://x is read whole
var lineKey = regexp.MustCompile(`^(?:"([A-Za-z_][A-Za-z0-9_.\-/]*)"\s*:\s*(.*)|([A-Za-z_][A-Za-z0-9_.\-/]*)\s*:(?:\s+(.*))?)$`)

// jsonPair matches one "key": value in a line of JSON, the value a quoted string or a word like a number, so a minified line of many keys is read key by key
var jsonPair = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"\s*:\s*("(?:[^"\\]|\\.)*"|[^\s,{}\[\]"]+)`)

// plainKey matches a key thats safe to show, as lineKey takes it
var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.\-/]*$`)

// linePairs takes a line and, when its JSON of more than one key, or one key inside a brace or bracket, gives back its values to scan, and false when its not
// the plain keys go into objects in order, a key seen again starts the next object, so a minified env list keeps each name with its value
// a value under a key that isnt a plain name is scanned on its own, so the key is never shown
func linePairs(t string) (any, bool) {
	ps := jsonPair.FindAllStringSubmatch(t, -1)
	// checking if its JSON with keys, one key alone is left to lineKey
	if len(ps) < 2 && (len(ps) == 0 || (t[0] != '{' && t[0] != '[')) {
		return nil, false
	}
	var out []any
	cur := map[string]any{}
	for _, p := range ps {
		// taking off the value's quotes and its escapes, a value that doesnt decode is kept as its text inside the quotes
		val := p[2]
		if strings.HasPrefix(val, `"`) {
			var u string
			if json.Unmarshal([]byte(val), &u) == nil {
				val = u
			} else {
				val = strings.Trim(val, `"`)
			}
		}
		// checking if the key is a plain name, if not its value is scanned on its own
		if !plainKey.MatchString(p[1]) {
			out = append(out, val)
			continue
		}
		// checking if the key is already in this object, if so the next object starts
		if _, ok := cur[p[1]]; ok {
			out = append(out, cur)
			cur = map[string]any{}
		}
		cur[p[1]] = val
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out, true
}

// textLines takes a file that doesnt parse and gives back the hits in its lines, each read on its own as text, so a value in a broken file is still found
// a comment is read too, the text after its #
// a line of key: value is scanned under its key, a line of JSON with many keys key by key, a value: line under the name: line before it as an env var is, any other line as a plain value
// a hit gives its line and rule, never the value, and an env var's name only when its a plain name
func textLines(file string, b []byte) []scanHit {
	var hits []scanHit
	prevName := ""
	// invoking lineBreak to split on a carriage return too, as YAML does, its defined below
	for i, line := range lineBreak.Split(string(b), -1) {
		// taking off the indent, a comment's #, a list's dash and a trailing comma, so YAML and JSON lines read alike
		// a comment is read as any other line, so an env var commented out keeps its name with its value
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") {
			t = strings.TrimSpace(strings.TrimLeft(t, "#"))
		}
		for strings.HasPrefix(t, "- ") || t == "-" {
			t = strings.TrimSpace(strings.TrimPrefix(t, "-"))
		}
		t = strings.TrimSpace(strings.TrimSuffix(t, ","))
		// checking if its blank, if so theres nothing to scan
		if t == "" {
			prevName = ""
			continue
		}
		// invoking lineValue to read a flow mapping or list, or a quoted value, its defined below
		v := lineValue(t)
		// checking if its an env var as a flow mapping, if so its scanned as the list item
		if m, ok := v.(map[string]any); ok && m["name"] != nil && m["value"] != nil {
			v = []any{m}
		}
		name := ""
		// checking if its a key and its value, if so the value is scanned under the key, a JSON object's opening brace before it is taken off
		// invoking linePairs to read a line of JSON with many keys, as a minifier writes it, key by key, its defined above
		var m []string
		if _, text := v.(string); text {
			if pv, ok := linePairs(t); ok {
				v = pv
			} else {
				m = lineKey.FindStringSubmatch(strings.TrimSpace(strings.TrimPrefix(t, "{")))
			}
		}
		if m != nil {
			key := m[1] + m[3]
			val := lineValue(m[2] + m[4])
			v = map[string]any{key: val}
			// checking if its an env var's value after its name, if so its scanned as the list item
			if key == "value" && prevName != "" {
				v = []any{map[string]any{"name": prevName, "value": val}}
			}
			if s, ok := val.(string); ok && key == "name" && plainString.MatchString(s) {
				name = s
			}
		}
		prevName = name
		// invoking redact.ScanValues, its defined in pkg/redact/embedded.go
		// the hit gives the line only, not the key, as a line of a file that doesnt parse may not be what it looks like
		for _, h := range redact.ScanValues(v) {
			hits = append(hits, scanHit{file: file, object: fmt.Sprintf("line %d", i+1), path: "read as text", why: h.Why})
		}
	}
	return hits
}

// lineBreak matches a line break, a newline, a carriage return or both
var lineBreak = regexp.MustCompile(`\r\n|\r|\n`)

// lineValue takes the value on a line of key: value and gives back what to scan, a flow mapping or list whose keys are all plain names as it parses, else the text without its quotes
func lineValue(s string) any {
	s = strings.TrimSpace(s)
	// checking if its a flow mapping or list, if so its parsed, a key that isnt a plain name could be the value, so then its scanned as text
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
		var v any
		if yaml.Unmarshal([]byte(s), &v) == nil && plainKeys(v) {
			return v
		}
	}
	// checking if its quoted, if so the quotes are taken off
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// plainKeys takes a parsed value and tells if every key in it is a plain name, safe to show in a path
func plainKeys(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			if !plainString.MatchString(k) || !plainKeys(c) {
				return false
			}
		}
	case []any:
		for _, c := range t {
			if !plainKeys(c) {
				return false
			}
		}
	}
	return true
}

// docPart is one object in a file, or the values of a document around its objects, so every value in the file is scanned
// an anchor defined outside the objects, or a key of a list beside its items, is in a document's rest
// comments arent in a part, commentHits reads them from the file's lines
// names are a document's anchor names and tags, which the parse drops, given in a part of their own
type docPart struct {
	object map[string]any
	rest   any
	names  []any
	doc    int
}

// documents takes a file of YAML or JSON and gives back its parts as eachDocument does, an error when a document is over docCap
func documents(b []byte) ([]docPart, error) {
	var out []docPart
	// invoking eachDocument, its defined below
	big, _, err := eachDocument(b, func(pt docPart) { out = append(out, pt) })
	if err != nil {
		return nil, err
	}
	if len(big) > 0 {
		return nil, fmt.Errorf("can't be read as JSON, so it wasn't scanned: document %d is over %s", big[0].n, mib(docCap))
	}
	return out, nil
}

// bigDoc is a document over docCap, its number and whether it reads as a SetDrift snapshot's readable JSON
type bigDoc struct {
	n        int
	snapshot bool
}

// notParsed ends each reason a document over docCap gives, so a file named on its own says it as it is
const notParsed = " and wasn't scanned"

// bigSnapshot gives the reason for a snapshot's readable JSON over docCap, doc names its document in a file of many, empty when its the file, the .pb.zst holds the same snapshot
func bigSnapshot(doc string) string {
	if doc == "" {
		return "the snapshot's readable JSON is over " + mib(docCap) + notParsed + ", scan its .pb.zst instead"
	}
	return doc + " is a snapshot's readable JSON over " + mib(docCap) + notParsed + ", scan its .pb.zst instead"
}

// bigDocument takes the file, a document over docCap and its number, 0 when its the file's only document, and gives the reason its not scanned
// a snapshot's readable JSON, by its schema or a .pb.zst or .pb of the same name beside it, is pointed to the .pb.zst
func bigDocument(target string, d bigDoc, n int) string {
	doc := ""
	if n > 0 {
		doc = fmt.Sprintf("document %d", n)
	}
	// checking if its a snapshot's readable JSON, if so the .pb.zst is the way to scan it
	if strings.EqualFold(filepath.Ext(target), ".json") && !d.snapshot {
		base := strings.TrimSuffix(target, filepath.Ext(target))
		for _, ext := range []string{".pb.zst", ".pb"} {
			if fi, err := os.Lstat(base + ext); err == nil && fi.Mode().IsRegular() {
				d.snapshot = true
			}
		}
	}
	if d.snapshot {
		return bigSnapshot(doc)
	}
	return cmp.Or(doc, "the document") + " is over " + mib(docCap) + notParsed
}

// eachDocument takes a file of YAML or JSON and gives fn the objects in it, a list's items, and a readable snapshot's manifests, and each document's values around them
// it parses one document at a time and gives fn its parts before reading the next, so only one document's parse is held at once
// a document over docCap isnt parsed, its number is given back in big, docs counts the documents that arent blank
// it gives back an error when a document doesnt parse, like one with a duplicate key or a tab in its indentation, so its never counted as clean
// the error says the document and line only, as the parser's own text can quote a value
func eachDocument(b []byte, fn func(docPart)) (big []bigDoc, docs int, err error) {
	// the yaml reader splits the file on the --- delimiter as export does, JSON is one document
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(b)))
	// reading one document at a time, n counts them for the error messages
	for n := 1; ; n++ {
		doc, err := reader.Read()
		// checking if the documents ran out, if so were done
		if errors.Is(err, io.EOF) {
			return big, docs, nil
		}
		// checking for any other error, its left out too, as a bad --- line is quoted in it
		if err != nil {
			return nil, docs, unreadable(n, 0)
		}
		// checking if the document is blank or only tabs and spaces, if so its skipped
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}
		docs++
		// checking if the document is over docCap, if so its not parsed, as the parse takes many times its size
		if int64(len(doc)) > docCap {
			// checking if it reads as a SetDrift snapshot, by the schema its first bytes name, so the reason can point to the .pb.zst
			big = append(big, bigDoc{n: n, snapshot: bytes.Contains(doc[:min(len(doc), 4096)], []byte(`"setdrift.snapshot.v1`))})
			continue
		}
		// invoking oneDocument to parse it and give fn its parts, its defined below
		if err := oneDocument(doc, n, fn); err != nil {
			return nil, docs, err
		}
	}
}

// oneDocument takes a document, its number and fn, and gives fn its parts, an error when it doesnt parse
func oneDocument(doc []byte, n int, fn func(docPart)) error {
	var v any
	// checking if the document parses, the parser's error is left out, invoking parseError for one that doesnt, its defined below
	if err := yaml.Unmarshal(doc, &v); err != nil {
		return unreadable(n, parseLine(err))
	}
	// invoking hiddenValue to find a value the parse dropped, its defined below
	// a key given twice, a merge that hides a value and a document after a bare ... each drop one, a << *anchor overridden by a key of its own doesnt
	h, err := hiddenValue(doc)
	if err != nil {
		return unreadable(n, h.line)
	}
	// invoking hiddenError to say what was dropped, its defined below
	if err := hiddenError(h, fmt.Sprintf("document %d", n)); err != nil {
		return err
	}
	// invoking nodeNames to read the anchor names and tags the parse drops, its defined below
	if names := nodeNames(doc); len(names) > 0 {
		fn(docPart{names: names, doc: n})
	}
	// checking if its an object, a document thats a list or a plain value holds no object, all of it is scanned as values
	m, ok := v.(map[string]any)
	if !ok {
		fn(docPart{rest: v, doc: n})
		return nil
	}
	// checking if its a list or a readable snapshot, if so its items or manifests are the objects
	// rest is the document with each object taken out, a copy, so the keys beside them are scanned too
	items, isList := m["items"].([]any)
	resources, isSnapshot := m["resources"].([]any)
	rest := maps.Clone(m)
	switch {
	case isList:
		// keeping each item thats an object, and any other item in rest
		var others []any
		for _, it := range items {
			if im, ok := it.(map[string]any); ok {
				fn(docPart{object: im, doc: n})
			} else {
				others = append(others, it)
			}
		}
		rest["items"] = others
	case isSnapshot && m["kind"] == nil:
		// keeping each resource's manifest, and the rest of each resource in rest
		// a manifest given as manifestJson, the protobuf field's JSON name, is parsed as one, as snapshot.Parse reads it
		var rs []any
		for i, r := range resources {
			if rm, ok := r.(map[string]any); ok {
				if mm, ok := rm["manifest"].(map[string]any); ok {
					fn(docPart{object: mm, doc: n})
					rm = maps.Clone(rm)
					delete(rm, "manifest")
					r = rm
				}
				if js, ok := rm["manifestJson"].(string); ok && js != "" {
					var mm map[string]any
					// invoking hiddenValue to refuse a key given twice, as for a protobuf snapshot's manifest, its defined below
					h, err := hiddenValue([]byte(js))
					if err != nil || json.Unmarshal([]byte(js), &mm) != nil || mm == nil {
						return fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d, resource %d's manifestJson doesn't parse as a JSON object (content left out of this error, as it may hold secrets)", n, i+1)
					}
					if err := hiddenError(h, fmt.Sprintf("document %d, resource %d's manifestJson", n, i+1)); err != nil {
						return err
					}
					fn(docPart{object: mm, doc: n})
					rm = maps.Clone(rm)
					delete(rm, "manifestJson")
					r = rm
				}
			}
			rs = append(rs, r)
		}
		rest["resources"] = rs
	case m["kind"] != nil:
		fn(docPart{object: m, doc: n})
		return nil
	}
	fn(docPart{rest: rest, doc: n})
	return nil
}

// nodeNames takes a document and gives back its anchor names and tags, a tag without its ! marks, the standard !! tags left out
// the parse keeps neither, so a credential written as one would be dropped unread
func nodeNames(doc []byte) []any {
	var root yamlv3.Node
	if yamlv3.Unmarshal(doc, &root) != nil {
		return nil
	}
	var out []any
	var walk func(*yamlv3.Node)
	// walking each node, an alias isnt followed, its anchor is read where its defined
	walk = func(nd *yamlv3.Node) {
		if nd.Anchor != "" {
			out = append(out, nd.Anchor)
		}
		// checking if its a tag of the files own, written there, not one the parser gives, like !!str
		if nd.Tag != "" && !strings.HasPrefix(nd.Tag, "!!") && nd.Style&yamlv3.TaggedStyle != 0 {
			out = append(out, strings.TrimLeft(nd.Tag, "!"))
		}
		for _, c := range nd.Content {
			walk(c)
		}
	}
	walk(&root)
	return out
}

// commentHits takes a YAML or JSON file that parsed and gives back the hits in its comments, each comment's text read as a line of text by textLines
// its the file's own lines, not what the parser keeps, so no comment is missed, one on a --- line, after a ..., or inside a flow collection
// a # starts a comment at the start of a line, after a space, tab or line break, or anywhere on a line that starts --- or ..., a # inside a quoted value is read too, which can list a value twice but never misses one
func commentHits(file string, b []byte) []scanHit {
	lines := strings.Split(string(b), "\n")
	// view is the file with each line replaced by its comment, or blank, so the comments are read together, a name on one line with the value on the next
	view := make([]string, len(lines))
	var hits []scanHit
	seen := map[[2]string]bool{}
	// add takes the hits textLines gave and the line they are on, 0 to take the line each hit gives, as line N
	add := func(hs []scanHit, line int) {
		for _, h := range hs {
			n := strconv.Itoa(line)
			if line == 0 {
				n = strings.TrimPrefix(h.object, "line ")
			}
			key := [2]string{n, h.why}
			// checking if the line gave this rule already, if so its listed once
			if seen[key] {
				continue
			}
			seen[key] = true
			hits = append(hits, scanHit{file: file, object: "line " + n + ", a comment", path: h.path, why: h.why})
		}
	}
	for i, line := range lines {
		// invoking commentStarts to find each # that could start a comment, its defined below
		starts := commentStarts(line)
		if len(starts) == 0 {
			continue
		}
		view[i] = line[starts[0]:]
		// going through any later # on the line, the text after each read on its own, as an earlier one could be in a quoted value
		for _, at := range starts[1:] {
			// invoking textLines, its defined above
			add(textLines(file, []byte(line[at:])), i+1)
		}
	}
	// invoking textLines to read the comments together, each hit gives its line
	for _, h := range textLines(file, []byte(strings.Join(view, "\n"))) {
		add([]scanHit{h}, 0)
	}
	return hits
}

// commentStarts takes a line and gives back where each # in it could start a comment
func commentStarts(line string) []int {
	var out []int
	// a line that starts a document or ends one, --- or ..., has a comment at any # after it, the k8s reader drops such a line
	marker := strings.HasPrefix(line, "---") || strings.HasPrefix(line, "...")
	start := 0
	for i, r := range line {
		// checking if its a line break YAML reads, a carriage return or a Unicode one, if so a new line starts after it
		if r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029' {
			start = i + utf8.RuneLen(r)
			rest := line[start:]
			marker = marker || strings.HasPrefix(rest, "---") || strings.HasPrefix(rest, "...")
			continue
		}
		if r != '#' {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(line[:i])
		// checking if the # is at the start of a line, after a space, or on a --- or ... line
		if i == start || unicode.IsSpace(prev) || marker {
			out = append(out, i)
		}
	}
	return out
}

// snapshotRest takes a snapshot file and the snapshot it parsed to, and gives back its values outside the manifests, so they are scanned too
// JSON is read again by documents, which refuses a key given twice anywhere in it, as the decoder keeps only the last
// protobuf is the parsed snapshot as JSON, with each manifest left out
func snapshotRest(b []byte, s *snapshotv1alpha1.Snapshot) (any, error) {
	// checking if its the JSON, as snapshot.Parse tells it
	if t := bytes.TrimSpace(b); !snapshot.IsCompressed(b) && len(t) > 0 && t[0] == '{' {
		// invoking documents, its defined below
		parts, err := documents(b)
		if err != nil {
			return nil, err
		}
		var rest []any
		for _, pt := range parts {
			// checking if its a manifest, if so its scanned from the parsed snapshot instead
			if pt.object == nil && pt.names == nil {
				rest = append(rest, pt.rest)
			}
		}
		// checking if its one document, as JSON is, if so its paths start at its root
		if len(rest) == 1 {
			return rest[0], nil
		}
		return rest, nil
	}
	c, _ := proto.Clone(s).(*snapshotv1alpha1.Snapshot)
	for _, r := range c.GetResources() {
		r.ManifestJson = ""
	}
	j, err := protojson.Marshal(c)
	if err != nil {
		return nil, errors.New("doesn't encode as JSON, so it wasn't scanned (content left out of this error, as it may hold secrets)")
	}
	var v any
	if err := json.Unmarshal(j, &v); err != nil {
		return nil, errors.New("doesn't encode as JSON, so it wasn't scanned (content left out of this error, as it may hold secrets)")
	}
	return v, nil
}

// protobufHidden takes a snapshot file and the snapshot it parsed to, and gives back an error when its protobuf and the parse hid a value, nil for the JSON
// a field given twice keeps only its last value, and a field this version doesnt know isnt written as JSON, so neither would be scanned
func protobufHidden(b []byte, s *snapshotv1alpha1.Snapshot) error {
	raw := b
	// checking if its zstd, if so its the protobuf inside thats checked, invoking snapshot.Decompress, its defined in pkg/snapshot/seal.go
	// a skippable frame, or a frame after the first, could hold a value the scan wouldnt read, so its one frame only, as Compress writes, invoking oneFrame, its defined in snapshotwire.go
	if snapshot.IsCompressed(b) {
		if !oneFrame(b) {
			return errors.New("can't be read as a snapshot, so it wasn't scanned: its zstd isn't one frame, as setdrift writes it, and the rest wouldn't be read (content left out of this error, as it may hold secrets)")
		}
		var err error
		if raw, err = snapshot.Decompress(b); err != nil {
			return errors.New("doesn't parse as a snapshot, so it wasn't scanned (content left out of this error, as it may hold secrets)")
		}
	} else if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '{' {
		return nil
	}
	// invoking twiceField, its defined in snapshotwire.go
	where, why, err := twiceField(raw)
	if err != nil {
		return errors.New("doesn't parse as a snapshot, so it wasn't scanned (content left out of this error, as it may hold secrets)")
	}
	switch why {
	case hideTwice:
		return fmt.Errorf("can't be read as a snapshot, so it wasn't scanned: %s has a field given twice, and only the last would be read (content left out of this error, as it may hold secrets)", where)
	case hideUnknown:
		return fmt.Errorf("can't be read as a snapshot, so it wasn't scanned: %s has a field this version of setdrift doesn't know, scan it with the version that wrote it or a newer one (content left out of this error, as it may hold secrets)", where)
	}
	// invoking unknownField, its defined in snapshotwire.go
	if where := unknownField(s); where != "" {
		return fmt.Errorf("can't be read as a snapshot, so it wasn't scanned: %s has a field this version of setdrift doesn't know, scan it with the version that wrote it or a newer one (content left out of this error, as it may hold secrets)", where)
	}
	return nil
}

// hiddenError takes a value the parse dropped and where it is, a document or a manifest, and gives back the error that says so, nil when none was dropped
func hiddenError(h hidden, where string) error {
	switch h.why {
	case hiddenDuplicate:
		return fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: %s, line %d has a key its mapping already has (content left out of this error, as it may hold secrets)", where, h.line)
	case hiddenMerge:
		return fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: %s, line %d has a << merge that hides a value (content left out of this error, as it may hold secrets)", where, h.line)
	case hiddenDocument:
		return fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: %s has another document after a ... or --- line in it (content left out of this error, as it may hold secrets)", where)
	}
	return nil
}

// yamlLine finds the line number a yaml syntax error gives, after the prefix sigs.k8s.io/yaml puts on it
var yamlLine = regexp.MustCompile(`^(?:error converting YAML to JSON: )?yaml: line (\d+):`)

// unreadable takes a document number and the line a parse error gave, 0 when it gave none, and gives back the error without the parser's text
// that text can quote the content, a null or complex map key prints its value, a wrong tag too
func unreadable(n, line int) error {
	// checking if the line is known, if so it goes with the document
	if line > 0 {
		return fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d doesn't parse at line %d (content left out of this error, as it may hold secrets)", n, line)
	}
	return fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d doesn't parse (content left out of this error, as it may hold secrets)", n)
}

// parseLine takes a yaml error and gives back the line it starts with, 0 when it starts with none
func parseLine(err error) int {
	m := yamlLine.FindStringSubmatch(err.Error())
	// checking if the error starts with its line
	if m == nil {
		return 0
	}
	line, _ := strconv.Atoi(m[1])
	return line
}

// hidden is a value the parse dropped, why it was dropped and the line its at
type hidden struct {
	why  int
	line int
}

// the reasons a value is dropped, none is 0
const (
	hiddenDuplicate = iota + 1
	hiddenMerge
	hiddenDocument
)

// hiddenValue takes a document that parses and gives back the first value the parse dropped, a zero hidden when it dropped none
// sigs.k8s.io/yaml reads keys YAML 1.1 style and turns each into a JSON string, so 1 and 0x1, or true and yes, are one key there, and the value of the first is dropped
// a merged key a key of its own or a later merge overrides drops a value too, unless it came from an alias under the same JSON and yaml v2 key, as its anchor is scanned where its defined
// thats so whether the anchor is in an object or not, as documents gives back the values around the objects to scan too
// it gives back an error, and the line from it, when the document doesnt parse as a node
func hiddenValue(doc []byte) (hidden, error) {
	dec := yamlv3.NewDecoder(bytes.NewReader(doc))
	var root yamlv3.Node
	// checking if the document parses as a node too, one of only comments holds none
	if err := dec.Decode(&root); errors.Is(err, io.EOF) {
		return hidden{}, nil
	} else if err != nil {
		return hidden{line: parseLine(err)}, err
	}
	// checking if another document follows a bare ..., the parse reads only the first
	var next yamlv3.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return hidden{why: hiddenDocument}, nil
	}
	w := &keyWalk{json: map[*yamlv3.Node][2]string{}, keys: map[*yamlv3.Node]map[string]string{}}
	var h hidden
	var walk func(*yamlv3.Node) error
	// walking each node, an alias isnt followed, its anchor is walked where its defined
	walk = func(nd *yamlv3.Node) error {
		// checking if its a mapping, if so its keys are checked
		if nd.Kind == yamlv3.MappingNode {
			if _, err := w.mapping(nd, &h); err != nil || h.why != 0 {
				return err
			}
		}
		for _, c := range nd.Content {
			if err := walk(c); err != nil || h.why != 0 {
				return err
			}
		}
		return nil
	}
	if err := walk(&root); err != nil {
		return hidden{}, err
	}
	return h, nil
}

// keyWalk keeps the JSON key and yaml v2 key of each key node and the keys of each mapping, so an anchor used many times is worked out once
type keyWalk struct {
	json map[*yamlv3.Node][2]string
	keys map[*yamlv3.Node]map[string]string
}

// where a key's value came from, a key of its own, a mapping merged inline, or an alias merged
const (
	fromOwn = iota + 1
	fromInline
	fromAlias
)

// mapping takes a mapping and gives back the JSON keys it ends with, its own and merged, as sigs.k8s.io/yaml reads them, each with its yaml v2 key
// it sets h to the first key that drops a value, a key or merge that overrides a value that didnt come from an alias, or one from an alias under another yaml v2 key
// yaml v2 keeps both of those, 8080 and "8080" say, and sigs.k8s.io/yaml keeps one of them at random, so the later value can be dropped
func (w *keyWalk) mapping(nd *yamlv3.Node, h *hidden) (map[string]string, error) {
	// checking if its been worked out already
	if keys, ok := w.keys[nd]; ok {
		return keys, nil
	}
	w.keys[nd] = map[string]string{}
	type origin struct {
		from  int
		typed string
	}
	seen := map[string]origin{}
	// byTyped keeps the JSON key of each yaml v2 key, as -0.0 and 0.0 are one yaml v2 key but the JSON keys -0 and 0
	byTyped := map[string]string{}
	// set takes a key, its yaml v2 key, where its value came from and the line its at, and notes a value it drops
	// two keys collide when either their JSON key or their yaml v2 key is the same
	set := func(key, typed string, from, line int) {
		prev, ok := seen[key]
		same := ok && prev.typed == typed
		// checking if the JSON key is new but the yaml v2 key isnt, if so its that key that's overridden
		if !ok {
			if k, found := byTyped[typed]; found {
				prev, ok = seen[k], true
				delete(seen, k)
			}
		}
		// checking if it overrides a value that didnt come from an alias, or came from one under another JSON or yaml v2 key, the first one found is kept
		if ok && (prev.from != fromAlias || !same) && h.why == 0 {
			h.line = line
			h.why = hiddenMerge
			if prev.from == fromOwn && from == fromOwn {
				h.why = hiddenDuplicate
			}
		}
		seen[key] = origin{from, typed}
		byTyped[typed] = key
	}
	// merge takes one merged mapping or alias and sets each of its keys, as yaml v2 does into the map
	merge := func(m *yamlv3.Node, line int) error {
		from := fromInline
		// checking if its an alias, if so its anchor is what's merged
		for m.Kind == yamlv3.AliasNode && m.Alias != nil {
			m, from = m.Alias, fromAlias
		}
		// checking if its a mapping, the parse already refused anything else
		if m.Kind != yamlv3.MappingNode {
			return errors.New("a merge of something other than a mapping")
		}
		keys, err := w.mapping(m, h)
		if err != nil {
			return err
		}
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			set(key, keys[key], from, line)
		}
		return nil
	}
	// going through each key in order, as yaml v2 sets them
	for i := 0; i+1 < len(nd.Content); i += 2 {
		k, v := nd.Content[i], nd.Content[i+1]
		// checking if its a << merge, if so its mapping, or each in a list, last first as earlier ones take precedence
		if k.Kind == yamlv3.ScalarNode && k.Value == "<<" && k.Tag == "!!merge" {
			if v.Kind == yamlv3.SequenceNode {
				for j := len(v.Content) - 1; j >= 0; j-- {
					if err := merge(v.Content[j], k.Line); err != nil {
						return nil, err
					}
				}
				continue
			}
			if err := merge(v, k.Line); err != nil {
				return nil, err
			}
			continue
		}
		key, typed, err := w.jsonKey(k)
		if err != nil {
			return nil, err
		}
		set(key, typed, fromOwn, k.Line)
	}
	for key, o := range seen {
		w.keys[nd][key] = o.typed
	}
	return w.keys[nd], nil
}

// plainString finds a plain key yaml v1.1 reads as a string as it is, one that starts with a letter and isnt a bool or null word
var plainString = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.\-/]*$`)

// yaml11Words are the plain words that start with a letter yaml v1.1 reads as a bool or null, not a string
var yaml11Words = map[string]bool{
	"y": true, "Y": true, "yes": true, "Yes": true, "YES": true, "n": true, "N": true, "no": true, "No": true, "NO": true,
	"true": true, "True": true, "TRUE": true, "false": true, "False": true, "FALSE": true,
	"on": true, "On": true, "ON": true, "off": true, "Off": true, "OFF": true, "null": true, "Null": true, "NULL": true,
}

// jsonKey takes a key node and gives back the JSON key sigs.k8s.io/yaml turns it into, and the key yaml v2 reads first, as its type and value
// a quoted or plain word key is its value, any other is written as "<key>: 0" and read by sigs.k8s.io/yaml and yaml v2 themselves, an alias as its anchor
func (w *keyWalk) jsonKey(k *yamlv3.Node) (string, string, error) {
	// checking if its been worked out already
	if key, ok := w.json[k]; ok {
		return key[0], key[1], nil
	}
	n := k
	// checking if its an alias, if so its anchor is the key
	for n.Kind == yamlv3.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	var key, typed string
	switch {
	// checking if its quoted with no tag of its own, or a plain word, if so yaml v1.1 reads it as the string it is
	case n.Kind == yamlv3.ScalarNode && n.Style&yamlv3.TaggedStyle == 0 && utf8.ValidString(n.Value) &&
		(n.Style&(yamlv3.DoubleQuotedStyle|yamlv3.SingleQuotedStyle) != 0 || (n.Style == 0 && n.Tag == "!!str" && plainString.MatchString(n.Value) && !yaml11Words[n.Value])):
		key, typed = n.Value, "string:"+n.Value
	default:
		c := *n
		c.Anchor, c.HeadComment, c.LineComment, c.FootComment = "", "", "", ""
		b, err := yamlv3.Marshal(&yamlv3.Node{Kind: yamlv3.MappingNode, Content: []*yamlv3.Node{&c, {Kind: yamlv3.ScalarNode, Tag: "!!int", Value: "0"}}})
		if err != nil {
			return "", "", err
		}
		// invoking yaml.YAMLToJSON, its defined in sigs.k8s.io/yaml, and reading back the one key
		j, err := yaml.YAMLToJSON(b)
		if err != nil {
			return "", "", err
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(j, &m); err != nil || len(m) != 1 {
			return "", "", errors.New("a key that doesnt read back as one JSON key")
		}
		for key = range m {
			break
		}
		// invoking yaml v2 on the same line, as sigs.k8s.io/yaml does first, and reading back the one key as its type and value
		var v2 map[any]any
		if err := yamlv2.Unmarshal(b, &v2); err != nil || len(v2) != 1 {
			return "", "", errors.New("a key that doesnt read back as one yaml v2 key")
		}
		for k2 := range v2 {
			typed = fmt.Sprintf("%T:%v", k2, k2)
			if f, ok := k2.(float64); ok {
				switch {
				// checking if its NaN, if so it matches no other key, as yaml v2 keeps every NaN key
				case f != f:
					typed = fmt.Sprintf("%T:%p", k2, k)
				// checking if its -0, if so its the key 0, as -0 == 0 in a Go map
				case f == 0:
					typed = "float64:0"
				}
			}
		}
	}
	w.json[k] = [2]string{key, typed}
	return key, typed, nil
}

// scanObject takes a file and an object from it and gives back a hit for each value the redactor would replace
func scanObject(file string, m map[string]any) []scanHit {
	kind, _ := m["kind"].(string)
	meta, _ := m["metadata"].(map[string]any)
	ns, _ := meta["namespace"].(string)
	name, _ := meta["name"].(string)
	// invoking Key so a kind, namespace or name that looks like a secret, or holds one, isnt shown, its defined in pkg/redact/label.go
	var labels redact.Labeler
	kind, ns, name = labels.Key(kind), labels.Key(ns), labels.Key(name)
	object := kind + " " + name
	// checking if its namespaced, if so the namespace comes first
	if ns != "" {
		object = kind + " " + ns + "/" + name
	}
	var hits []scanHit
	// invoking redact.Scan to find the values, its defined in pkg/redact/embedded.go
	for _, h := range redact.Scan(m) {
		hits = append(hits, scanHit{file: file, object: object, path: h.Path, why: h.Why})
	}
	return hits
}

// writeScan writes the hits grouped by rule, each with its file, object and path, the rules and hits in a fixed order
func writeScan(w io.Writer, hits []scanHit) {
	slices.SortFunc(hits, func(a, b scanHit) int {
		// ordering by rule, then file, object and path
		return strings.Compare(a.why+"\x00"+a.file+"\x00"+a.object+"\x00"+a.path, b.why+"\x00"+b.file+"\x00"+b.object+"\x00"+b.path)
	})
	last := ""
	// writing a heading for each rule, then its hits
	for _, h := range hits {
		// checking if its a new rule
		if h.why != last {
			// checking if a rule came before, if so a blank line separates them
			if last != "" {
				fmt.Fprintln(w)
			}
			fmt.Fprintln(w, h.why)
			last = h.why
		}
		fmt.Fprintf(w, "  %s  %s  %s\n", h.file, h.object, h.path)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
