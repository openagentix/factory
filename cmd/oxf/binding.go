package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The binding file ties a data directory to one repository. It holds one line,
// owner/name, and nothing else. It is read without following a link and
// without opening anything that is not a regular file, and it is written
// whole through a temporary file and a rename in the same directory.

type bindState int

const (
	bindNone    bindState = iota // there is no file
	bindMatches                  // it names this repository
	bindOther                    // it names another repository
	bindDamaged                  // it is not what this program writes
)

const maxBindingBytes = 256

func readBinding(dataDir, name string) bindState {
	p := filepath.Join(dataDir, repositoryFile)
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return bindNone
	}
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxBindingBytes {
		return bindDamaged
	}
	f, err := openNoFollow(p)
	if err != nil {
		return bindDamaged
	}
	defer f.Close()
	if fi2, err := f.Stat(); err != nil || !fi2.Mode().IsRegular() {
		return bindDamaged
	}
	b, err := io.ReadAll(io.LimitReader(f, maxBindingBytes+1))
	if err != nil || len(b) > maxBindingBytes {
		return bindDamaged
	}
	line := strings.TrimSuffix(string(b), "\n")
	if _, ok := parseRepo(line); !ok {
		return bindDamaged
	}
	if strings.EqualFold(line, name) {
		return bindMatches
	}
	return bindOther
}

// writeBinding makes the file. It never replaces a file that is there.
func writeBinding(dataDir, name string) error {
	p := filepath.Join(dataDir, repositoryFile)
	if _, err := os.Lstat(p); err == nil {
		return errors.New("the binding file exists")
	}
	tmp, err := os.CreateTemp(dataDir, ".repository-*.tmp") // mode 0600
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := fmt.Fprintln(tmp, name); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return err
	}
	ok = true
	return nil
}
