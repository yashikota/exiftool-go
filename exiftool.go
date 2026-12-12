// Package exiftool reads and writes file metadata with the real ExifTool,
// running as WebAssembly inside the Go process. No Perl, ExifTool or cgo is
// needed on the host.
//
// An Engine compiles the embedded module once and keeps a small pool of
// initialized ExifTool sessions. Create one Engine, share it, and Close it
// when done:
//
//	eng, err := exiftool.New(ctx, exiftool.Config{})
//	if err != nil { ... }
//	defer eng.Close()
//
//	doc, err := eng.ReadFile(ctx, "photo.jpg", exiftool.ReadOptions{})
//	if err != nil { ... }
//	if tag, ok := doc.Get("EXIF:Model"); ok {
//		fmt.Println(tag.String())
//	}
package exiftool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/yashikota/exiftool-go/v2/internal/wasmperl"
)

// Config configures an Engine. The zero value is ready to use.
type Config struct {
	// MaxSessions limits how many operations run in parallel. Each session
	// is an independent ExifTool interpreter that uses tens of MiB of
	// memory. Zero means 1.
	MaxSessions int

	// CacheDir, if set, stores the compiled module on disk so that later
	// processes start in milliseconds instead of seconds.
	CacheDir string

	// Now overrides the clock ExifTool uses, for example for the "now"
	// value of date/time tags. Nil uses the host clock. The guest has no
	// time zone database, so local time is always UTC.
	Now func() time.Time
}

// ErrClosed is returned by operations on a closed Engine.
var ErrClosed = errors.New("exiftool: engine is closed")

// Engine runs ExifTool. It is safe for concurrent use.
type Engine struct {
	cfg     Config
	rt      *wasmperl.Runtime
	version string

	slots chan struct{} // one token per session that may exist

	mu     sync.Mutex
	idle   []*session
	closed bool
	done   chan struct{}
	active sync.WaitGroup
}

// New compiles the ExifTool module and starts the first session.
// ctx bounds the startup only.
func New(ctx context.Context, cfg Config) (*Engine, error) {
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = 1
	}
	rt, err := wasmperl.NewRuntime(ctx, wasmperl.RuntimeConfig{CacheDir: cfg.CacheDir})
	if err != nil {
		return nil, fmt.Errorf("exiftool: %w", err)
	}
	e := &Engine{
		cfg:   cfg,
		rt:    rt,
		slots: make(chan struct{}, cfg.MaxSessions),
		done:  make(chan struct{}),
	}
	s, err := e.newSession(ctx)
	if err != nil {
		rt.Close(context.Background())
		return nil, fmt.Errorf("exiftool: start session: %w", err)
	}
	e.version = s.version
	e.idle = append(e.idle, s)
	return e, nil
}

// Version returns the version of the bundled ExifTool, e.g. "13.59".
func (e *Engine) Version() string { return e.version }

// Close stops accepting new operations, waits for running ones to finish and
// releases all resources. Cancel the contexts of running operations to make
// Close return sooner. Close is idempotent.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	close(e.done)
	e.mu.Unlock()

	e.active.Wait()

	e.mu.Lock()
	idle := e.idle
	e.idle = nil
	e.mu.Unlock()

	var errs []error
	for _, s := range idle {
		errs = append(errs, s.close())
	}
	errs = append(errs, e.rt.Close(context.Background()))
	return errors.Join(errs...)
}

// acquire waits for a free session. The caller must call release.
func (e *Engine) acquire(ctx context.Context) (*session, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, ErrClosed
	}
	e.active.Add(1)
	e.mu.Unlock()

	select {
	case e.slots <- struct{}{}:
	case <-ctx.Done():
		e.active.Done()
		return nil, ctx.Err()
	case <-e.done:
		e.active.Done()
		return nil, ErrClosed
	}

	e.mu.Lock()
	var s *session
	if n := len(e.idle); n > 0 {
		s = e.idle[n-1]
		e.idle = e.idle[:n-1]
	}
	e.mu.Unlock()
	if s != nil {
		return s, nil
	}

	s, err := e.newSession(ctx)
	if err != nil {
		<-e.slots
		e.active.Done()
		return nil, err
	}
	return s, nil
}

// release returns a session to the pool. A session whose operation failed
// at the WebAssembly level (for example by cancellation, which closes the
// module) is discarded and replaced on demand.
func (e *Engine) release(s *session, healthy bool) {
	if healthy {
		s.fs.reset()
		e.mu.Lock()
		e.idle = append(e.idle, s)
		e.mu.Unlock()
	} else {
		s.close()
	}
	<-e.slots
	e.active.Done()
}

func (e *Engine) newSession(ctx context.Context) (*session, error) {
	return newSession(ctx, e.rt, e.cfg.Now)
}

func statRegular(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	return info, nil
}
