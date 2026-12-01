package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"

	"github.com/openagentix/factory/internal/engine"
)

// control takes the stop signals from the first moment of a command. The
// first signal before the driver exists cancels the context, so the checks and
// the fetch end. From the driver on, it asks the driver to start nothing new.
// The second signal always cancels the context.
type control struct {
	ctx     context.Context
	cancel  context.CancelFunc
	w       io.Writer // fixed lines only, already cleaned
	mu      sync.Mutex
	drv     *engine.Driver
	n       int
	stopped chan struct{}
	forced  chan struct{}
	done    chan struct{}
	unhook  func()
	// A panic in the goroutine of the signals is kept here, and the command
	// ends as it does for a panic of its own.
	gp      any
	gpStack []byte
	gpOnce  sync.Once
	onSig   func()
}

func newControl(env realEnv, w io.Writer) *control {
	ctx, cancel := context.WithCancel(context.Background())
	c := &control{ctx: ctx, cancel: cancel, w: w, stopped: make(chan struct{}), forced: make(chan struct{}), done: make(chan struct{})}
	sigs := env.Signals
	c.unhook = func() {}
	c.onSig = env.OnSignal
	if sigs == nil {
		ch := make(chan os.Signal, 2)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
		c.unhook = func() { signal.Stop(ch) }
		sigs = ch
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				c.mu.Lock()
				c.gp, c.gpStack = r, debug.Stack()
				c.mu.Unlock()
				c.gpOnce.Do(func() { close(c.forced) })
				c.cancel()
			}
		}()
		for {
			select {
			case <-sigs:
				if c.onSig != nil {
					c.onSig()
				}
				c.signal()
			case <-c.done:
				return
			}
		}
	}()
	return c
}

func (c *control) signal() {
	c.mu.Lock()
	c.n++
	n, drv := c.n, c.drv
	c.mu.Unlock()
	switch {
	case n == 1 && drv != nil:
		drv.Stop()
		close(c.stopped)
		fmt.Fprintln(c.w, "Stopping. Nothing new starts. The run in flight ends its stage first. Send the signal again to stop at once.")
	case n == 1:
		close(c.stopped)
		c.cancel()
		fmt.Fprintln(c.w, "Stopping. The start is cancelled.")
	case n == 2:
		c.gpOnce.Do(func() { close(c.forced) })
		c.cancel()
	}
}

// setDriver hands the driver over. A signal that came earlier stops it now.
func (c *control) setDriver(d *engine.Driver) {
	c.mu.Lock()
	c.drv = d
	seen := c.n
	c.mu.Unlock()
	if seen >= 1 {
		d.Stop()
	}
}

// takePanic gives the panic of the signal goroutine, if there was one.
func (c *control) takePanic() (any, []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, st := c.gp, c.gpStack
	c.gp, c.gpStack = nil, nil
	return r, st
}

// signalled says whether a stop signal came.
func (c *control) signalled() bool {
	select {
	case <-c.stopped:
		return true
	default:
		return false
	}
}

func (c *control) close() {
	c.unhook()
	close(c.done)
	c.cancel()
}

// panicExit is the end of a command that panicked. The terminal gets one fixed
// sentence. A trace goes to a private file in the data directory when there is
// one. The trace is cleaned first and redacted after, as every output is. It is
// written while the locks are still held.
func panicExit(s *session, env realEnv, r any, stack []byte, w io.Writer) int {
	where := ""
	if s != nil && s.machine != nil && s.filter != nil {
		dir := s.machine.Settings.DataDir
		trace := s.filter.Redact(cleanString(fmt.Sprintf("%v\n\n%s", r, stack)))
		if writeFileAtomic(dir, "panic.txt", []byte(trace)) == nil {
			where = " A filtered trace is in " + filepath.Join(dir, "panic.txt") + "."
		}
	}
	if env.OnPanic != nil {
		env.OnPanic()
	}
	cw := newCleanWriter(w)
	fmt.Fprintln(cw, "oxf: an unexpected internal error stopped the command. It releases its locks on the way out."+where)
	return 1
}

// writeFileAtomic writes a file of mode 0600 through a temporary file and a
// rename in the same directory.
func writeFileAtomic(dir, name string, b []byte) error {
	tmp, err := os.CreateTemp(dir, "."+name+"-*.tmp")
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	ok = true
	return nil
}
