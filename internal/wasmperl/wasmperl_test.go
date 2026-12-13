package wasmperl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"
)

// The bundled module, CLI script and manifest must describe the same build.
func TestAssetsMatchManifest(t *testing.T) {
	m := BuildManifest()
	if got := sha256hex(WASM()); got != m.WASMSHA256 {
		t.Errorf("exiftool.wasm sha256 = %s, manifest says %s", got, m.WASMSHA256)
	}
	if got := sha256hex(CLIScript); got != m.CLISHA256 {
		t.Errorf("exiftool_cli.pl sha256 = %s, manifest says %s", got, m.CLISHA256)
	}
	match := regexp.MustCompile(`(?m)^my \$version = '([^']+)';`).FindSubmatch(CLIScript)
	if match == nil || string(match[1]) != m.ExifToolVersion {
		t.Errorf("CLI script version = %q, manifest says %s", match, m.ExifToolVersion)
	}

	ctx := context.Background()
	rt, err := NewRuntime(ctx, RuntimeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close(ctx)
	// Perl needs /dev/null to start.
	dev := t.TempDir()
	if err := os.WriteFile(filepath.Join(dev, "null"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	inst, err := rt.Instantiate(ctx, InstanceConfig{
		FS:     wazero.NewFSConfig().WithDirMount(dev, "/dev"),
		Stdout: &out,
		Stderr: &errOut,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close(ctx)
	if err := inst.Eval(ctx, `use Image::ExifTool; print $Image::ExifTool::VERSION;`); err != nil {
		t.Fatal(err)
	}
	if out.String() != m.ExifToolVersion {
		t.Errorf("Image::ExifTool version = %q, manifest says %s", out.String(), m.ExifToolVersion)
	}

	// Perl exceptions are reported as errors.
	err = inst.Eval(ctx, `die "boom\n"`)
	if pe, ok := err.(*PerlError); !ok || !strings.Contains(pe.Message, "boom") {
		t.Errorf("die: err = %v", err)
	}

	// Modules ExifTool needs at runtime are linked in: Storable for
	// Encode, and the Charset and Lang data. (POSIX's XS does not build
	// for WASI; a pure-Perl stub is supplied by the callers instead, and
	// its Time::Piece basis is checked below.)
	for _, mod := range []string{
		"Storable", "Encode",
		"Image::ExifTool::Charset::MacRoman",
		"Image::ExifTool::Lang::de",
	} {
		out.Reset()
		errOut.Reset()
		if err := inst.Eval(ctx, "require "+mod+"; print 1;"); err != nil || out.String() != "1" {
			t.Errorf("%s: err=%v stdout=%q stderr=%q", mod, err, out.String(), errOut.String())
		}
	}
	out.Reset()
	if err := inst.Eval(ctx, `require Time::Piece; require Time::Local; my $e = Time::Local::timegm(0, 0, 12, 3, 1, 2001); print Time::Piece->gmtime($e)->strftime("%Y-%m-%d");`); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "2001-02-03" {
		t.Errorf("Time::Piece strftime = %q", got)
	}

	// The guest sees the host clock.
	out.Reset()
	if err := inst.Eval(ctx, `print time();`); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got < "1700000000" || len(got) != len("1700000000") {
		t.Errorf("guest time() = %s", got)
	} else if now := time.Now().Unix(); abs(atoi(got)-now) > 5 {
		t.Errorf("guest time() = %s, host = %d", got, now)
	}
}

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func atoi(s string) int64 {
	var n int64
	for _, c := range s {
		n = n*10 + int64(c-'0')
	}
	return n
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}
