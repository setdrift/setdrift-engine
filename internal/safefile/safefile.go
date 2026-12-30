// reads and writes files in a directory a user shares, like an export, without following a link planted there to a file or directory outside it

package safefile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// the start and end of the name of the new file WriteFile renames into place, short whatever the file's own name, so any name that can be written still can
const (
	TempPrefix = ".setdrift-"
	TempSuffix = ".tmp"
)

// IsTemp tells if a directory's entry is a new file WriteFile made, one still there was left by a run that stopped before renaming it
func IsTemp(e os.DirEntry) bool {
	return e.Type().IsRegular() && strings.HasPrefix(e.Name(), TempPrefix) && strings.HasSuffix(e.Name(), TempSuffix)
}

// NotLinkedDir takes a directory and refuses anything there that isnt a plain directory, like a link or a Windows junction, one that doesnt exist yet is fine, its made as a directory
// a shared export could hold one as a link to a directory outside it, which writing would write into
func NotLinkedDir(dir string) error {
	// checking if something other than a directory is there, if so its refused, a junction reads as neither a link nor a directory
	if fi, err := os.Lstat(dir); err == nil && fi.Mode().Type() != fs.ModeDir {
		return fmt.Errorf("%s isn't a directory: setdrift writes only into directories, so a link here isn't followed", dir)
	}
	return nil
}

// IsPlain tells if a mode is a regular file's or a directory's, not a link's, a Windows junction's, a pipe's or anything else's
func IsPlain(mode fs.FileMode) bool { return mode.IsRegular() || mode.Type() == fs.ModeDir }

// CheckEntry takes a path and its mode, from a walk of an export or snapshot directory, and refuses it unless its a regular file or a directory
// a shared export could hold a link to a file or directory outside it, which reading would follow
func CheckEntry(path string, mode fs.FileMode) error {
	// checking if its a plain file or directory, if so it can be read
	if IsPlain(mode) {
		return nil
	}
	what := "isn't a regular file or directory"
	// checking if its a symlink, if so its named as one
	if mode&fs.ModeSymlink != 0 {
		what = "is a symlink, so it isn't a regular file"
	}
	return fmt.Errorf("%s %s: setdrift reads only an export's own files, so it isn't followed", path, what)
}

// notRegular is the error for a path that holds something other than a regular file
func notRegular(path string) error {
	return fmt.Errorf("%s isn't a regular file: setdrift writes only regular files, so a link here isn't followed", path)
}

// WriteFile takes a path and its contents, and writes it, refusing what's there if it isnt a regular file
// a shared export could hold a link, to a file outside it, which writing would overwrite
// the contents go to a new file in the same directory, renamed into place, so a hardlink planted there, a regular file sharing its data with one outside, is replaced and never written through
// a new file gets perm, a file that's replaced keeps its permissions, and one that can't be written is refused
func WriteFile(path string, b []byte, perm fs.FileMode) error { return write(path, b, perm, true) }

// WritePrivate is WriteFile for a file only its owner can read, like a report of live values, its 0600 even when the file it replaces wasnt
func WritePrivate(path string, b []byte) error { return write(path, b, 0o600, false) }

// write is WriteFile, keeping a replaced file's permissions with keep, or giving the new one perm whatever was there
func write(path string, b []byte, perm fs.FileMode, keep bool) (err error) {
	// checking if something that isnt a regular file is there, if so its refused rather than written through
	old, statErr := os.Lstat(path)
	if statErr == nil {
		if !old.Mode().IsRegular() {
			return notRegular(path)
		}
		// opening it for writing, without changing it, a rename would replace a read-only file
		// a link or a FIFO swapped in since the check is refused or opened without blocking, invoking probeFlags, its defined in flags_unix.go
		f, err := os.OpenFile(path, os.O_WRONLY|probeFlags, 0) //#nosec G304 -- a file in the directory the user named
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	// CreateTemp makes a new file only, readable by its owner alone
	tmp, err := os.CreateTemp(filepath.Dir(path), TempPrefix+"*"+TempSuffix)
	if err != nil {
		return err
	}
	// removing the new file if anything below fails, so no part-written file is left
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	mode := perm
	// checking if it replaces a file whose permissions are kept, if so the new one takes them
	if statErr == nil && keep {
		mode = old.Mode().Perm()
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// CreateFile takes a path, its contents and permissions, and writes it only if nothing is there, not even a link, reporting if it did
// an existing regular file is left as it is, anything else there is refused
func CreateFile(path string, b []byte, perm fs.FileMode) (created bool, err error) {
	// O_EXCL makes it fail on anything there, a link included, even one to nothing
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|probeFlags, perm) //#nosec G304 -- a file in the directory the user named
	if errors.Is(err, fs.ErrExist) {
		// checking if whats there is a regular file, if so its kept, anything else is refused
		if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode().IsRegular() {
			return false, nil
		}
		return false, notRegular(path)
	}
	if err != nil {
		return false, err
	}
	// checking if the write failed, if so the part-written file goes
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return false, err
	}
	return true, f.Close()
}

// ReadFile takes a path and reads it, a missing file reads as empty, anything there that isnt a regular file is refused rather than read through
func ReadFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	// checking if nothing is there, if so it reads as empty
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// checking if its not a regular file, if so its refused
	if !fi.Mode().IsRegular() {
		return nil, notRegular(path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|probeFlags, 0) //#nosec G304 -- a file in the directory the user named
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(f)
	return b, errors.Join(err, f.Close())
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
