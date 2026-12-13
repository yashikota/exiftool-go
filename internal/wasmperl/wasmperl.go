// Package wasmperl runs the bundled Perl + ExifTool WebAssembly module.
//
// A Runtime owns the compiled module, which is expensive to produce, and can
// create any number of independent Instances from it. Each Instance is one
// Perl interpreter with its own memory, standard streams and filesystem.
package wasmperl

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

//go:embed assets/exiftool.wasm
var wasmBinary []byte

// CLIScript is the ExifTool command-line application built together with
// the WebAssembly module.
//
//go:embed assets/exiftool_cli.pl
var CLIScript []byte

//go:embed assets/manifest.json
var manifestJSON []byte

//go:embed posix.pm
var posixStub []byte

// POSIXStub returns a small pure-Perl POSIX module providing the strftime
// and tzset functions ExifTool calls. The POSIX XS module does not build
// for WASI.
func POSIXStub() []byte { return posixStub }

// Manifest describes how the bundled assets were built.
type Manifest struct {
	ExifToolVersion string `json:"exiftool_version"`
	PerlVersion     string `json:"perl_version"`
	ZeroperlRef     string `json:"zeroperl_ref"`
	WASISDKVersion  string `json:"wasi_sdk_version"`
	BinaryenVersion string `json:"binaryen_version"`
	WASMSHA256      string `json:"wasm_sha256"`
	CLISHA256       string `json:"cli_sha256"`
}

// BuildManifest returns the build information of the bundled assets.
func BuildManifest() Manifest {
	var m Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		panic("wasmperl: invalid embedded manifest: " + err.Error())
	}
	return m
}

// WASM returns the embedded WebAssembly module. Callers must not modify it.
func WASM() []byte { return wasmBinary }

// Asyncify keeps its unwind/rewind stack in this region of guest memory.
const (
	asyncifyDataAddr  = 16
	asyncifyDataStart = 24
	asyncifyDataEnd   = 1024 * 1024
)

// RuntimeConfig configures a Runtime.
type RuntimeConfig struct {
	// CacheDir enables a persistent compilation cache in this directory, so
	// that later processes skip compiling the module. Empty means in-memory
	// only.
	CacheDir string
	// MaxMemory limits the memory of each instance in bytes. Zero means the
	// WebAssembly maximum of 4 GiB.
	MaxMemory int64
}

// Runtime holds the compiled module shared by all instances.
type Runtime struct {
	rt       wazero.Runtime
	compiled wazero.CompiledModule
	cache    wazero.CompilationCache
}

// NewRuntime compiles the embedded module.
func NewRuntime(ctx context.Context, cfg RuntimeConfig) (*Runtime, error) {
	rc := wazero.NewRuntimeConfig().WithCloseOnContextDone(true)
	if cfg.MaxMemory > 0 {
		const pageSize = 64 << 10
		pages := cfg.MaxMemory / pageSize
		if pages < 1 || pages > 65536 {
			return nil, fmt.Errorf("MaxMemory %d is out of range", cfg.MaxMemory)
		}
		rc = rc.WithMemoryLimitPages(uint32(pages))
	}
	r := &Runtime{}
	if cfg.CacheDir != "" {
		cache, err := wazero.NewCompilationCacheWithDir(cfg.CacheDir)
		if err != nil {
			return nil, fmt.Errorf("open compilation cache: %w", err)
		}
		r.cache = cache
		rc = rc.WithCompilationCache(cache)
	}
	r.rt = wazero.NewRuntimeWithConfig(ctx, rc)

	if _, err := wasi_snapshot_preview1.Instantiate(ctx, r.rt); err != nil {
		r.Close(ctx)
		return nil, fmt.Errorf("instantiate WASI: %w", err)
	}
	// zeroperl imports a host callback hook that ExifTool never uses.
	_, err := r.rt.NewHostModuleBuilder("env").
		NewFunctionBuilder().
		WithFunc(func(context.Context, api.Module, uint32, uint32, uint32) uint32 { return 0 }).
		Export("call_host_function").
		Instantiate(ctx)
	if err != nil {
		r.Close(ctx)
		return nil, fmt.Errorf("instantiate env module: %w", err)
	}

	r.compiled, err = r.rt.CompileModule(ctx, wasmBinary)
	if err != nil {
		r.Close(ctx)
		return nil, fmt.Errorf("compile module: %w", err)
	}
	return r, nil
}

// Close releases the runtime, the compiled module and every instance.
func (r *Runtime) Close(ctx context.Context) error {
	var errs []error
	if r.rt != nil {
		errs = append(errs, r.rt.Close(ctx))
	}
	if r.cache != nil {
		errs = append(errs, r.cache.Close(ctx))
	}
	return errors.Join(errs...)
}

// InstanceConfig configures one interpreter instance.
type InstanceConfig struct {
	FS     wazero.FSConfig
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Env    map[string]string
	// Now overrides the wall clock seen by the guest. Nil uses the host clock.
	Now func() time.Time
}

// Instance is one initialized Perl interpreter. It is not safe for
// concurrent use.
type Instance struct {
	mod api.Module

	malloc, free, eval, flush, lastError api.Function
	getState, stopUnwind                 api.Function
	startRewind, stopRewind              api.Function
}

// Instantiate creates a new interpreter instance and initializes Perl.
func (r *Runtime) Instantiate(ctx context.Context, cfg InstanceConfig) (*Instance, error) {
	mc := wazero.NewModuleConfig().
		// An empty name lets the same compiled module be instantiated more
		// than once in a runtime.
		WithName("").
		WithArgs("perl").
		WithSysNanotime().
		WithSysNanosleep().
		WithRandSource(rand.Reader)
	if cfg.Now != nil {
		now := cfg.Now
		mc = mc.WithWalltime(func() (int64, int32) {
			t := now()
			return t.Unix(), int32(t.Nanosecond())
		}, sys.ClockResolution(time.Microsecond))
	} else {
		mc = mc.WithSysWalltime()
	}
	if cfg.FS != nil {
		mc = mc.WithFSConfig(cfg.FS)
	}
	if cfg.Stdin != nil {
		mc = mc.WithStdin(cfg.Stdin)
	}
	if cfg.Stdout != nil {
		mc = mc.WithStdout(cfg.Stdout)
	}
	if cfg.Stderr != nil {
		mc = mc.WithStderr(cfg.Stderr)
	}
	for k, v := range cfg.Env {
		mc = mc.WithEnv(k, v)
	}

	mod, err := r.rt.InstantiateModule(ctx, r.compiled, mc)
	if err != nil {
		return nil, fmt.Errorf("instantiate module: %w", err)
	}
	in := &Instance{mod: mod}
	fail := func(err error) (*Instance, error) {
		in.Close(context.Background())
		return nil, err
	}

	fns := map[string]*api.Function{
		"malloc":                &in.malloc,
		"free":                  &in.free,
		"zeroperl_eval":         &in.eval,
		"zeroperl_flush":        &in.flush,
		"zeroperl_last_error":   &in.lastError,
		"asyncify_get_state":    &in.getState,
		"asyncify_stop_unwind":  &in.stopUnwind,
		"asyncify_start_rewind": &in.startRewind,
		"asyncify_stop_rewind":  &in.stopRewind,
	}
	for name, dst := range fns {
		if *dst = mod.ExportedFunction(name); *dst == nil {
			return fail(fmt.Errorf("module does not export %s", name))
		}
	}
	if err := in.writeAsyncifyData(); err != nil {
		return fail(err)
	}
	if fn := mod.ExportedFunction("_initialize"); fn != nil {
		if _, err := fn.Call(ctx); err != nil {
			return fail(fmt.Errorf("_initialize: %w", err))
		}
	}
	initFn := mod.ExportedFunction("zeroperl_init")
	if initFn == nil {
		return fail(errors.New("module does not export zeroperl_init"))
	}
	res, err := in.call(ctx, initFn)
	if err != nil {
		return fail(fmt.Errorf("zeroperl_init: %w", err))
	}
	if int32(res) != 0 {
		return fail(fmt.Errorf("zeroperl_init returned %d: %s", int32(res), in.lastErrorString(ctx)))
	}
	return in, nil
}

// Close releases the instance.
func (in *Instance) Close(ctx context.Context) error {
	return in.mod.Close(ctx)
}

// MemorySize returns the current size of the guest memory in bytes.
func (in *Instance) MemorySize() int64 {
	if m := in.mod.Memory(); m != nil {
		return int64(m.Size())
	}
	return 0
}

// PerlError is returned by Eval when the evaluated code dies.
type PerlError struct{ Message string }

func (e *PerlError) Error() string { return "perl: " + e.Message }

// Eval evaluates Perl code. Output goes to the instance's stdout/stderr and
// is flushed before Eval returns. If ctx is cancelled during evaluation the
// instance is closed and must not be used again.
func (in *Instance) Eval(ctx context.Context, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	buf := append([]byte(code), 0)
	res, err := in.malloc.Call(ctx, uint64(len(buf)))
	if err != nil {
		return fmt.Errorf("malloc: %w", err)
	}
	ptr := uint32(res[0])
	if ptr == 0 {
		return errors.New("malloc: out of memory")
	}
	defer in.free.Call(context.WithoutCancel(ctx), uint64(ptr))
	if !in.mod.Memory().Write(ptr, buf) {
		return errors.New("write code to guest memory: out of range")
	}

	status, err := in.call(ctx, in.eval, uint64(ptr), 0, 0, 0)
	if err != nil {
		return err
	}
	if _, err := in.flush.Call(ctx); err != nil {
		return fmt.Errorf("flush: %w", err)
	}
	if int32(status) != 0 {
		return &PerlError{Message: in.lastErrorString(ctx)}
	}
	return nil
}

func (in *Instance) lastErrorString(ctx context.Context) string {
	res, err := in.lastError.Call(ctx)
	if err != nil || res[0] == 0 {
		return "unknown error"
	}
	mem := in.mod.Memory()
	ptr := uint32(res[0])
	var b bytes.Buffer
	for i := uint32(0); i < 64*1024; i++ {
		c, ok := mem.ReadByte(ptr + i)
		if !ok || c == 0 {
			break
		}
		b.WriteByte(c)
	}
	if b.Len() == 0 {
		return "unknown error"
	}
	return b.String()
}

func (in *Instance) writeAsyncifyData() error {
	var buf [8]byte
	binary.LittleEndian.PutUint32(buf[0:4], asyncifyDataStart)
	binary.LittleEndian.PutUint32(buf[4:8], asyncifyDataEnd)
	if !in.mod.Memory().Write(asyncifyDataAddr, buf[:]) {
		return errors.New("write asyncify data: out of range")
	}
	return nil
}

// call invokes fn, driving the asyncify unwind/rewind protocol used by
// zeroperl until the call completes.
func (in *Instance) call(ctx context.Context, fn api.Function, args ...uint64) (uint64, error) {
	const maxRewinds = 1 << 20
	for range maxRewinds {
		res, err := fn.Call(ctx, args...)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return 0, ctxErr
			}
			return 0, err
		}
		st, err := in.getState.Call(ctx)
		if err != nil {
			return 0, fmt.Errorf("asyncify_get_state: %w", err)
		}
		var result uint64
		if len(res) > 0 {
			result = res[0]
		}
		switch uint32(st[0]) {
		case 0: // normal
			return result, nil
		case 1: // unwinding
			if _, err := in.stopUnwind.Call(ctx); err != nil {
				return 0, fmt.Errorf("asyncify_stop_unwind: %w", err)
			}
			if err := in.writeAsyncifyData(); err != nil {
				return 0, err
			}
			if _, err := in.startRewind.Call(ctx, asyncifyDataAddr); err != nil {
				return 0, fmt.Errorf("asyncify_start_rewind: %w", err)
			}
		case 2: // rewinding
			if _, err := in.stopRewind.Call(ctx); err != nil {
				return 0, fmt.Errorf("asyncify_stop_rewind: %w", err)
			}
			return result, nil
		default:
			return 0, fmt.Errorf("unexpected asyncify state %d", uint32(st[0]))
		}
	}
	return 0, errors.New("asyncify: too many rewinds")
}
