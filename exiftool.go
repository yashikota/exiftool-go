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
	// MaxSessions limits how many operations run ExifTool in parallel. Each
	// session is an independent ExifTool interpreter. Zero means 1.
	MaxSessions int

	// MaxMemory limits the memory of each session in bytes. An operation
	// that needs more fails, and its session is replaced. Zero means the
	// WebAssembly maximum of 4 GiB.
	MaxMemory int64

	// MaxResponseBytes limits one bridge response held on the host side.
	// Zero means 64 MiB.
	MaxResponseBytes int64

	// CacheDir, if set, stores the compiled module on disk so that later
	// processes start in about a second instead of several.
	CacheDir string

	// Now overrides the clock ExifTool uses, for example for the "now"
	// value of date/time tags. Nil uses the host clock. The guest has no
	// time zone database, so local time is UTC.
	Now func() time.Time
}

// ErrClosed is returned by operations on a closed Engine.
var ErrClosed = errors.New("exiftool: engine is closed")

// Engine runs ExifTool. It is safe for concurrent use.
//
// Operations on the same destination path through one Engine are
// serialized, so concurrent UpdateFile calls on a file do not lose each
// other's changes. The lock is keyed by the normalized absolute path
// string: different spellings of one file (case differences on
// case-insensitive filesystems, hard links, symbolic links that do not
// exist yet) and changes by other Engines or processes are not
// coordinated.
type Engine struct {
	cfg     Config
	rt      *wasmperl.Runtime
	version string

	// Operations: counted from the start of a public call to its very end,
	// including committing files, so that Close can wait for them.
	mu        sync.Mutex
	closed    bool
	ops       sync.WaitGroup
	paths     pathLocks
	closeOnce sync.Once
	closeErr  error

	// Sessions: at most cap(slots) exist at a time.
	slots chan struct{}
	idle  []*session

	// testHookBeforeCommit, if set, runs after ExifTool has produced the
	// output and before it is committed.
	testHookBeforeCommit func()
}

// New compiles the ExifTool module and starts the first session.
// ctx bounds the startup only.
func New(ctx context.Context, cfg Config) (*Engine, error) {
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = 1
	}
	if cfg.MaxMemory < 0 || cfg.MaxResponseBytes < 0 {
		return nil, errors.New("exiftool: negative memory limit")
	}
	if cfg.MaxResponseBytes == 0 {
		cfg.MaxResponseBytes = 64 << 20
	}
	rt, err := wasmperl.NewRuntime(ctx, wasmperl.RuntimeConfig{CacheDir: cfg.CacheDir, MaxMemory: cfg.MaxMemory})
	if err != nil {
		return nil, fmt.Errorf("exiftool: %w", err)
	}
	e := &Engine{
		cfg:   cfg,
		rt:    rt,
		slots: make(chan struct{}, cfg.MaxSessions),
	}
	s, err := newSession(ctx, rt, cfg.Now, cfg.MaxResponseBytes)
	if err != nil {
		rt.Close(context.Background())
		return nil, fmt.Errorf("exiftool: start session: %w", err)
	}
	e.version = s.version
	e.idle = append(e.idle, s)
	return e, nil
}

// Version returns the version of the bundled ExifTool, e.g. "13.69".
func (e *Engine) Version() string { return e.version }

// Close stops accepting new operations, waits for accepted ones to
// finish, including writing their files, and releases all resources.
// Cancel the contexts of running operations to make Close return sooner.
// Close may be called any number of times, concurrently; every call
// returns once the engine is fully closed, with the same result.
func (e *Engine) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.closed = true
		e.mu.Unlock()

		e.ops.Wait()

		var errs []error
		for _, s := range e.idle {
			errs = append(errs, s.close())
		}
		e.idle = nil
		errs = append(errs, e.rt.Close(context.Background()))
		e.closeErr = errors.Join(errs...)
	})
	return e.closeErr
}

// begin registers an operation. It must be the first thing every public
// operation does, and the returned function its very last.
func (e *Engine) begin() (end func(), err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, ErrClosed
	}
	e.ops.Add(1)
	return e.ops.Done, nil
}

// acquire waits for a free session. The caller must call release. An
// operation that was accepted (begin succeeded) always runs to
// completion unless its context is cancelled, even if Close is called
// meanwhile; Close simply waits for it.
func (e *Engine) acquire(ctx context.Context) (*session, error) {
	select {
	case e.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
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

	s, err := newSession(ctx, e.rt, e.cfg.Now, e.cfg.MaxResponseBytes)
	if err != nil {
		<-e.slots
		return nil, err
	}
	return s, nil
}

// release returns a session to the pool, or discards it if it cannot be
// trusted or holds too much memory.
func (e *Engine) release(s *session, reusable bool) {
	if reusable && s.inst.MemorySize() <= keepMemory {
		s.fs.reset()
		e.mu.Lock()
		e.idle = append(e.idle, s)
		e.mu.Unlock()
	} else {
		s.close()
	}
	<-e.slots
}

// keepMemory is the largest guest memory a session may keep when it goes
// back to the pool. WebAssembly memory never shrinks, so a session that
// processed a large file is replaced instead of holding on to it.
const keepMemory = 256 << 20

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

// pathLocks serializes operations on the same path.
type pathLocks struct {
	mu    sync.Mutex
	locks map[string]*pathLock
}

type pathLock struct {
	ch   chan struct{} // holds a token while locked
	refs int
}

// lock waits until path is free or ctx is done.
func (p *pathLocks) lock(ctx context.Context, path string) (unlock func(), err error) {
	p.mu.Lock()
	if p.locks == nil {
		p.locks = map[string]*pathLock{}
	}
	l := p.locks[path]
	if l == nil {
		l = &pathLock{ch: make(chan struct{}, 1)}
		p.locks[path] = l
	}
	l.refs++
	p.mu.Unlock()

	drop := func() {
		p.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(p.locks, path)
		}
		p.mu.Unlock()
	}
	select {
	case l.ch <- struct{}{}:
		return func() { <-l.ch; drop() }, nil
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
}
