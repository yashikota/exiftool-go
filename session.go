package exiftool

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/hex"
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

// session is one ExifTool interpreter with the bridge loaded.
type session struct {
	inst    *wasmperl.Instance
	fs      *ioFS
	tmpDir  string
	stdout  bytes.Buffer
	stderr  bytes.Buffer
	version string
}

func newSession(ctx context.Context, rt *wasmperl.Runtime, now func() time.Time) (*session, error) {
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

	s := &session{fs: newIOFS(emptyDir), tmpDir: tmpDir}
	fsc := wazero.NewFSConfig().
		WithDirMount(scratchDir, "/tmp").
		WithReadOnlyDirMount(devDir, "/dev").(sysfs.FSConfig).
		WithSysFSMount(s.fs, ioMount)

	s.inst, err = rt.Instantiate(ctx, wasmperl.InstanceConfig{
		FS:     fsc,
		Stdout: &s.stdout,
		Stderr: &s.stderr,
		Now:    now,
	})
	if err != nil {
		os.RemoveAll(tmpDir)
		return nil, err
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
	var perr *wasmperl.PerlError
	if errors.As(err, &perr) {
		if msg := strings.TrimSpace(s.stderr.String()); msg != "" {
			return fmt.Errorf("%w (stderr: %s)", err, msg)
		}
	}
	return err
}

// bridgeError is a failure reported by the bridge itself rather than by
// ExifTool, such as a Perl exception. The session is still usable.
type bridgeError struct{ msg string }

func (e *bridgeError) Error() string { return "exiftool: internal error: " + e.msg }

// call sends a request to the bridge and decodes its response into out.
// Numbers are decoded as json.Number to keep their precision.
func (s *session) call(ctx context.Context, req any, out any) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	code := `ExifToolGo::run(pack("H*", "` + hex.EncodeToString(data) + `"));`
	if err := s.eval(ctx, code); err != nil {
		return err
	}

	raw := s.stdout.Bytes()
	var fatal struct {
		Fatal *string `json:"fatal"`
	}
	if err := json.Unmarshal(raw, &fatal); err != nil {
		return &bridgeError{fmt.Sprintf("invalid response: %v (stdout %q, stderr %q)", err, truncate(raw), truncate(s.stderr.Bytes()))}
	}
	if fatal.Fatal != nil {
		return &bridgeError{*fatal.Fatal}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(out)
}

func truncate(b []byte) string {
	const max = 512
	if len(b) > max {
		return string(b[:max]) + "..."
	}
	return string(b)
}

// run executes fn with a pooled session. Sessions that fail below the
// bridge level are discarded.
func (e *Engine) run(ctx context.Context, fn func(*session) error) error {
	s, err := e.acquire(ctx)
	if err != nil {
		return err
	}
	err = fn(s)
	var be *bridgeError
	var ee *Error
	healthy := err == nil || errors.As(err, &be) || errors.As(err, &ee) || errors.Is(err, errHost)
	if ctx.Err() != nil {
		// The guest may have been interrupted mid-call.
		healthy = false
	}
	e.release(s, healthy)
	return err
}

// errHost marks host-side I/O failures that leave the session intact.
var errHost = errors.New("host I/O")

type hostError struct {
	op  string
	err error
}

func (e *hostError) Error() string       { return "exiftool: " + e.op + ": " + e.err.Error() }
func (e *hostError) Unwrap() []error     { return []error{e.err, errHost} }
func hostErr(op string, err error) error { return &hostError{op, err} }
