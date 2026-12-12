// Package cli runs the ExifTool command-line application on the host
// filesystem.
//
// The guest sees the host filesystem at the same paths (on Windows, drive
// C:\ appears as /C), starts in the host working directory, and uses the
// host clock, so relative paths, argument files and -stay_open behave as
// with a native exiftool.
package cli

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tetratelabs/wazero"
	"github.com/yashikota/exiftool-go/v2/internal/wasmperl"
)

// CacheDirEnv names the environment variable that sets the directory of
// the compilation cache. "off" disables the cache.
const CacheDirEnv = "EXIFTOOL_GO_CACHE_DIR"

// Run executes ExifTool with args and returns its exit status.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	rt, err := newRuntime(ctx)
	if err != nil {
		return 1, err
	}
	defer rt.Close(context.Background())

	tmpDir, err := os.MkdirTemp("", "exiftool-go-cli-*")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(tmpDir)

	scriptPath := filepath.Join(tmpDir, "exiftool")
	exitPath := filepath.Join(tmpDir, "exit_code")
	if err := os.WriteFile(scriptPath, wasmperl.CLIScript, 0o600); err != nil {
		return 1, err
	}
	// A pure-Perl POSIX (strftime/tzset); the XS module does not build
	// for WASI, so date formatting would silently do nothing without it.
	perl5lib := filepath.Join(tmpDir, "perl5lib")
	if err := os.Mkdir(perl5lib, 0o700); err != nil {
		return 1, err
	}
	if err := os.WriteFile(filepath.Join(perl5lib, "POSIX.pm"), wasmperl.POSIXStub(), 0o600); err != nil {
		return 1, err
	}

	fsc := wazero.NewFSConfig()
	for _, m := range hostMounts(tmpDir) {
		fsc = fsc.WithDirMount(m.host, m.guest)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	env := map[string]string{}
	if home, err := os.UserHomeDir(); err == nil {
		// ExifTool loads ~/.ExifTool_config like the native version.
		env["HOME"] = guestPath(home)
	}
	for _, k := range []string{"EXIFTOOL_HOME", "TZ", "LANG"} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	if v, ok := env["EXIFTOOL_HOME"]; ok {
		env["EXIFTOOL_HOME"] = guestPath(v)
	}

	if stdin != nil && readsArgsFromStdin(args) {
		stdin = newArgReader(stdin)
	}
	inst, err := rt.Instantiate(ctx, wasmperl.InstanceConfig{
		FS:     fsc,
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
		Env:    env,
	})
	if err != nil {
		return 1, err
	}
	defer inst.Close(context.Background())

	argsJSON, err := json.Marshal(guestArgs(args))
	if err != nil {
		return 1, err
	}
	// Data is hex-encoded so that no argument can break out of the
	// generated code. The exit status goes through a file so that stdout
	// and stderr stream untouched.
	code := fmt.Sprintf(`
BEGIN { unshift @INC, pack("H*", %q); }
use JSON::PP;
my $args = JSON::PP->new->utf8->decode(pack("H*", %q));
utf8::encode($_) for @$args;
@ARGV = @$args;
my $script = pack("H*", %q);
my $exit_path = pack("H*", %q);
my $cwd = pack("H*", %q);
$0 = $script;
my $exit_code = 0;
{
    no warnings 'redefine';
    local *CORE::GLOBAL::exit = sub {
        my $code = shift;
        $code = 0 unless defined $code;
        die "__EXIFTOOL_GO_EXIT__$code\n";
    };
    my $ok = eval {
        chdir($cwd) or die "exiftool-go: cannot change to directory $cwd: $!\n";
        my $result = do $script;
        die($@ || $!) unless defined $result;
        1;
    };
    if (!$ok) {
        my $err = $@;
        if ($err =~ /^__EXIFTOOL_GO_EXIT__(-?\d+)/) {
            $exit_code = $1;
        } else {
            print STDERR $err;
            $exit_code = 1;
        }
    }
}
eval { require IO::Handle; STDOUT->flush(); STDERR->flush(); };
open(my $fh, ">", $exit_path) or die "cannot write exit status: $!"; print $fh $exit_code; close $fh;
`, hexs(guestPath(perl5lib)), hexs(string(argsJSON)), hexs(guestPath(scriptPath)), hexs(guestPath(exitPath)), hexs(guestPath(cwd)))

	if err := inst.Eval(ctx, code); err != nil {
		if ctx.Err() != nil {
			return 130, ctx.Err()
		}
		return 1, err
	}
	data, err := os.ReadFile(exitPath)
	if err != nil {
		return 1, fmt.Errorf("exiftool did not report an exit status")
	}
	exitCode, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 1, fmt.Errorf("invalid exit status %q", data)
	}
	return exitCode, nil
}

func hexs(s string) string { return hex.EncodeToString([]byte(s)) }

func newRuntime(ctx context.Context) (*wasmperl.Runtime, error) {
	dir := os.Getenv(CacheDirEnv)
	if dir == "" {
		if base, err := os.UserCacheDir(); err == nil {
			dir = filepath.Join(base, "exiftool-go", "wazero")
		}
	}
	if dir != "" && dir != "off" {
		if rt, err := wasmperl.NewRuntime(ctx, wasmperl.RuntimeConfig{CacheDir: dir}); err == nil {
			return rt, nil
		}
		// An unusable cache only costs startup time.
	}
	return wasmperl.NewRuntime(ctx, wasmperl.RuntimeConfig{})
}

// readsArgsFromStdin reports whether ExifTool will read arguments (rather
// than file data) from stdin.
func readsArgsFromStdin(args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-@" && args[i+1] == "-" {
			return true
		}
	}
	return false
}
