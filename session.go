package exiftool

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"github.com/yashikota/exiftool-go/v2/internal/wasmperl"
)

//go:embed bridge.pl
var bridgeScript string

// ioMount is where the per-operation files appear in the guest.
const ioMount = "/io"

// errResponseTooLarge is returned when a bridge response exceeds
// Config.MaxResponseBytes.
var errResponseTooLarge = errors.New("exiftool: response exceeds MaxResponseBytes")

// cappedBuffer is an io.Writer that refuses data beyond a limit, so a
// session's host-side buffers cannot grow without bound. Reset also
// releases an oversized buffer instead of keeping its capacity.
type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int64
	exceeded bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.limit > 0 && int64(b.buf.Len()+len(p)) > b.limit {
		b.exceeded = true
		return 0, errResponseTooLarge
	}
	return b.buf.Write(p)
}

func (b *cappedBuffer) Reset() {
	if b.buf.Cap() > 1<<20 {
		b.buf = bytes.Buffer{}
	} else {
		b.buf.Reset()
	}
	b.exceeded = false
}

func (b *cappedBuffer) String() string { return b.buf.String() }
func (b *cappedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *cappedBuffer) Len() int       { return b.buf.Len() }

// session is one ExifTool interpreter with the bridge loaded.
type session struct {
	inst    *wasmperl.Instance
	fs      *ioFS
	tmpDir  string
	stdout  *cappedBuffer
	stderr  *cappedBuffer
	version string
}

func newSession(ctx context.Context, rt *wasmperl.Runtime, now func() time.Time, maxResponse int64) (*session, error) {
	tmpDir, err := os.MkdirTemp("", "exiftool-go-*")
	if err != nil {
		return nil, err
	}
	emptyDir := filepath.Join(tmpDir, "empty")
	scratchDir := filepath.Join(tmpDir, "tmp")
	devDir := filepath.Join(tmpDir, "dev")
	for _, d := range []string{emptyDir, scratchDir, devDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			os.RemoveAll(tmpDir)
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(devDir, "null"), nil, 0o600); err != nil {
		os.RemoveAll(tmpDir)
		return nil, err
	}
	// A pure-Perl POSIX (strftime/tzset), since the XS module does not
	// build for WASI. It is found through @INC below.
	perl5lib := filepath.Join(scratchDir, "perl5lib")
	if err := os.Mkdir(perl5lib, 0o700); err != nil {
		os.RemoveAll(tmpDir)
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(perl5lib, "POSIX.pm"), wasmperl.POSIXStub(), 0o600); err != nil {
		os.RemoveAll(tmpDir)
		return nil, err
	}

	s := &session{
		fs:     newIOFS(emptyDir),
		tmpDir: tmpDir,
		stdout: &cappedBuffer{limit: maxResponse},
		stderr: &cappedBuffer{limit: maxResponse},
	}
	fsc := wazero.NewFSConfig().
		WithDirMount(scratchDir, "/tmp").
		WithReadOnlyDirMount(devDir, "/dev").(sysfs.FSConfig).
		WithSysFSMount(s.fs, ioMount)

	s.inst, err = rt.Instantiate(ctx, wasmperl.InstanceConfig{
		FS:     fsc,
		Stdout: s.stdout,
		Stderr: s.stderr,
		Now:    now,
	})
	if err != nil {
		os.RemoveAll(tmpDir)
		return nil, err
	}

	if err := s.eval(ctx, `unshift @INC, "/tmp/perl5lib";`); err != nil {
		s.close()
		return nil, fmt.Errorf("configure @INC: %w", err)
	}
	if err := s.eval(ctx, bridgeScript); err != nil {
		s.close()
		return nil, fmt.Errorf("load bridge: %w", err)
	}
	// Option names are plain identifiers, so they can be quoted with qw.
	if err := s.eval(ctx, "ExifToolGo::allow_options(qw("+strings.Join(apiOptions, " ")+"));"); err != nil {
		s.close()
		return nil, fmt.Errorf("configure bridge: %w", err)
	}
	var res struct {
		Version string `json:"version"`
	}
	if err := s.call(ctx, map[string]any{"op": "version"}, &res); err != nil {
		s.close()
		return nil, err
	}
	s.version = res.Version
	return s, nil
}

func (s *session) close() error {
	err := s.inst.Close(context.Background())
	return errors.Join(err, os.RemoveAll(s.tmpDir))
}

func (s *session) eval(ctx context.Context, code string) error {
	s.stdout.Reset()
	s.stderr.Reset()
	err := s.inst.Eval(ctx, code)
	if s.stdout.exceeded || s.stderr.exceeded {
		return errResponseTooLarge
	}
	var perr *wasmperl.PerlError
	if errors.As(err, &perr) {
		if msg := strings.TrimSpace(s.stderr.String()); msg != "" {
			return fmt.Errorf("%w (stderr: %s)", err, msg)
		}
	}
	return err
}

// bridgeError means the bridge did not complete a request normally: Perl
// died, or the response could not be decoded. ExifTool's own errors are
// part of a normal response and never produce a bridgeError.
type bridgeError struct{ msg string }

func (e *bridgeError) Error() string { return "exiftool: internal error: " + e.msg }

// call sends a request to the bridge and decodes the result into out. The
// request JSON goes through a file in the session's scratch directory
// instead of being hex-encoded into the evaluated code, which would
// double its size in guest memory for large binary values.
func (s *session) call(ctx context.Context, req any, out any) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.tmpDir, "tmp", "request.json"), data, 0o600); err != nil {
		return hostErr("write request", err)
	}
	code := `ExifToolGo::run(do { open(my $fh, "<", "/tmp/request.json") or die "cannot read request: $!"; local $/; <$fh> });`
	if err := s.eval(ctx, code); err != nil {
		return err
	}

	raw := s.stdout.Bytes()
	resp := struct {
		Fatal  *string `json:"fatal"`
		Result any     `json:"result"`
	}{Result: out}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return &bridgeError{fmt.Sprintf("invalid response: %v (stdout %q, stderr %q)", err, truncate(raw), truncate(s.stderr.Bytes()))}
	}
	if resp.Fatal != nil {
		return &bridgeError{*resp.Fatal}
	}
	return nil
}

func truncate(b []byte) string {
	const max = 512
	if len(b) > max {
		return string(b[:max]) + "..."
	}
	return string(b)
}

// run executes fn with a pooled session. The session goes back to the pool
// only if fn completed its exchange with the bridge normally, so that a
// guest left in an unknown state (a Perl exception, an undecodable
// response, a trap, an interrupted call) is never reused.
func (e *Engine) run(ctx context.Context, fn func(*session) error) error {
	s, err := e.acquire(ctx)
	if err != nil {
		return err
	}
	err = fn(s)
	e.release(s, err == nil && ctx.Err() == nil)
	return err
}

type hostError struct {
	op  string
	err error
}

func (e *hostError) Error() string       { return "exiftool: " + e.op + ": " + e.err.Error() }
func (e *hostError) Unwrap() error       { return e.err }
func hostErr(op string, err error) error { return &hostError{op, err} }
