package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func itoa(n int) string { return strconv.Itoa(n) }

// The version of a harness program is read by the driver itself: it runs
// "<program> --version" with the same short environment the agent gets, a
// short timeout and a small output cap. A version is never taken from the
// agent's own output stream, which the agent controls.
const (
	versionTimeout  = 10 * time.Second
	versionMaxBytes = 4096
	// MaxVersionBytes is the longest version a run record keeps.
	MaxVersionBytes = 64
)

// baseEnvNames are the only variables of the factory's environment that pass
// to the harness program, to its version call and to the agent. It is the
// runner's own list. The runner filters again, so this is a second check.
var baseEnvNames = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TERM", "SHELL"}

// minimalEnv keeps only the allowlisted variables.
func minimalEnv(environ []string) []string {
	if environ == nil {
		environ = os.Environ()
	}
	out := []string{}
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		for _, name := range baseEnvNames {
			if k == name {
				out = append(out, kv)
				break
			}
		}
	}
	return out
}

// capWriter keeps the first max bytes and drops the rest, so a program that
// prints without end cannot fill memory or block on a full pipe.
type capWriter struct {
	buf bytes.Buffer
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		w.buf.Write(p[:room])
	}
	return len(p), nil
}

// readProgramVersion runs the program with --version.
func readProgramVersion(ctx context.Context, program string, environ []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "--version")
	cmd.Env = minimalEnv(environ)
	out := &capWriter{max: versionMaxBytes}
	cmd.Stdout = out
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		return "", errors.New("engine: the harness program did not give its version")
	}
	return out.buf.String(), nil
}

// cleanVersion trims the output and takes its first line. The version must be
// 1 to 64 printable ASCII characters, the rule of the evidence bundle. Anything
// else is an error: a run with no version cannot make evidence.
func cleanVersion(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if i := strings.IndexAny(raw, "\r\n"); i >= 0 {
		raw = strings.TrimSpace(raw[:i])
	}
	if raw == "" || len(raw) > MaxVersionBytes {
		return "", errors.New("engine: the harness version is empty or too long")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] > 0x7e {
			return "", errors.New("engine: the harness version is not printable ASCII")
		}
	}
	return raw, nil
}

// harnessVersion reads the version of a harness once for each cycle.
func (d *Driver) harnessVersion(ctx context.Context, c *cycleState, name string) (string, error) {
	if v, ok := c.versions[name]; ok {
		return v.v, v.err
	}
	v, err := d.readVersionOf(ctx, name)
	c.versions[name] = versionRead{v, err}
	return v, err
}

func (d *Driver) readVersionOf(ctx context.Context, name string) (string, error) {
	program := d.cfg.Programs[name]
	if program == "" {
		return "", errors.New("engine: no program path for the harness")
	}
	var raw string
	var err error
	if d.cfg.ReadVersion != nil {
		vctx, cancel := context.WithTimeout(ctx, versionTimeout)
		raw, err = d.cfg.ReadVersion(vctx, program)
		cancel()
	} else {
		raw, err = readProgramVersion(ctx, program, d.cfg.Environ)
	}
	if err != nil {
		return "", errors.New("engine: the harness version could not be read")
	}
	return cleanVersion(raw)
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
