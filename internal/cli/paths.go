package cli

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const isWindows = runtime.GOOS == "windows"

type mount struct{ host, guest string }

// hostMounts exposes the whole host filesystem to the guest. Native
// exiftool can reach every file the user can, and paths may arrive at any
// time through argument files or -stay_open, so mounting only the paths
// found on the initial command line is not enough.
func hostMounts(tmpDir string) []mount {
	if !isWindows {
		return []mount{{"/", "/"}}
	}
	var ms []mount
	for c := 'A'; c <= 'Z'; c++ {
		root := string(c) + `:\`
		if _, err := os.Stat(root); err == nil {
			ms = append(ms, mount{root, "/" + string(c)})
		}
	}
	// Perl expects /dev/null.
	devDir := filepath.Join(tmpDir, "dev")
	if err := os.Mkdir(devDir, 0o700); err == nil {
		if os.WriteFile(filepath.Join(devDir, "null"), nil, 0o600) == nil {
			ms = append(ms, mount{devDir, "/dev"})
		}
	}
	return ms
}

// guestPath converts an absolute host path to the path the guest sees.
func guestPath(p string) string {
	if !isWindows {
		return p
	}
	return windowsGuestPath(p)
}

// windowsGuestPath converts C:\dir\file to /C/dir/file. Relative paths only
// have their separators converted.
func windowsGuestPath(p string) string {
	if len(p) >= 2 && p[1] == ':' && isLetter(p[0]) {
		return "/" + strings.ToUpper(p[:1]) + strings.ReplaceAll(p[2:], `\`, "/")
	}
	return strings.ReplaceAll(p, `\`, "/")
}

func isLetter(c byte) bool { return 'a' <= c|0x20 && c|0x20 <= 'z' }

// windowsAbs reports whether p is a drive-absolute Windows path.
func windowsAbs(p string) bool {
	return len(p) >= 3 && isLetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// pathOptions take a file path as their next argument.
var pathOptions = map[string]bool{"-o": true, "-out": true, "-tagsfromfile": true, "-@": true}

// textOptions take free text as their next argument, which is never
// rewritten.
var textOptions = map[string]bool{
	"-echo": true, "-echo1": true, "-echo2": true, "-echo3": true, "-echo4": true,
	"-p": true, "-printformat": true, "-if": true, "-d": true, "-dateformat": true,
	"-sep": true, "-separator": true, "-api": true, "-userparam": true,
	"-c": true, "-coordformat": true, "-charset": true, "-lang": true,
	"-x": true, "-exclude": true, "-w": true, "-textout": true, "-ext": true,
	"-extension": true, "-fileorder": true, "-listitem": true, "-password": true,
}

// guestArgs rewrites Windows file path arguments for the guest. ExifTool
// arguments are a mix of paths and free text, so only arguments that are
// clearly paths are rewritten: drive-absolute paths, operands of options
// that take a path, the FILE in -TAG<=FILE and -csv=FILE, and relative
// paths with backslashes that exist. Tag values such as -Comment=C:\x are
// left untouched.
func guestArgs(args []string) []string {
	if !isWindows {
		return args
	}
	return windowsGuestArgs(args, fileExists)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func windowsGuestArgs(args []string, exists func(string) bool) []string {
	out := make([]string, len(args))
	prev := ""
	for i, arg := range args {
		out[i] = windowsGuestArg(arg, prev, exists)
		prev = strings.ToLower(arg)
	}
	return out
}

func windowsGuestArg(arg, prev string, exists func(string) bool) string {
	if pathOptions[prev] && arg != "-" {
		return windowsGuestPath(arg)
	}
	if textOptions[prev] || strings.HasPrefix(prev, "-if") && len(prev) == 4 {
		return arg
	}
	if strings.HasPrefix(arg, "-") {
		if i := strings.Index(arg, "<="); i >= 0 {
			return arg[:i+2] + windowsGuestPath(arg[i+2:])
		}
		if lower := strings.ToLower(arg); strings.HasPrefix(lower, "-csv=") || strings.HasPrefix(lower, "-json=") {
			i := strings.IndexByte(arg, '=')
			return arg[:i+1] + windowsGuestPath(arg[i+1:])
		}
		return arg
	}
	if windowsAbs(arg) {
		return windowsGuestPath(arg)
	}
	if strings.Contains(arg, `\`) && !strings.HasPrefix(arg, `\`) && exists(arg) {
		return windowsGuestPath(arg)
	}
	return arg
}

// argReader translates paths in arguments read from stdin (-@ -), line by
// line so that -stay_open keeps streaming. It is only used on Windows.
type argReader struct {
	r    *bufio.Reader
	buf  []byte
	prev string
	err  error
}

func newArgReader(r io.Reader) io.Reader {
	if !isWindows {
		return r
	}
	return &argReader{r: bufio.NewReader(r)}
}

func (a *argReader) Read(p []byte) (int, error) {
	for len(a.buf) == 0 {
		if a.err != nil {
			return 0, a.err
		}
		line, err := a.r.ReadString('\n')
		a.err = err
		if line == "" {
			continue
		}
		body := strings.TrimRight(line, "\r\n")
		eol := line[len(body):]
		arg := strings.TrimSpace(body)
		if arg != "" && !strings.HasPrefix(arg, "#") {
			body = windowsGuestArg(arg, a.prev, fileExists)
			a.prev = strings.ToLower(arg)
		}
		a.buf = []byte(body + eol)
	}
	n := copy(p, a.buf)
	a.buf = a.buf[n:]
	return n, nil
}
