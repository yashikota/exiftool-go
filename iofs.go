package exiftool

import (
	"io/fs"
	"path"
	"path/filepath"
	"sync"

	experimentalsys "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"github.com/tetratelabs/wazero/sys"
)

// ioFS is the guest filesystem through which a long-lived session sees the
// files of the current operation. WASI mounts are fixed when an instance is
// created, so instead of mounting host directories, each operation binds a
// few guest names to host files for its duration:
//
//	in/<name>   read-only, the source file opened in place (no copy)
//	out/<name>  writable, a staging file next to the destination
//
// Every other path, apart from the directories themselves, does not exist.
type ioFS struct {
	experimentalsys.UnimplementedFS

	emptyDir experimentalsys.FS // backs "." , "in" and "out"

	mu     sync.Mutex
	routes map[string]route
}

type route struct {
	host     string
	writable bool
}

func newIOFS(emptyDir string) *ioFS {
	return &ioFS{emptyDir: sysfs.DirFS(emptyDir), routes: map[string]route{}}
}

// bind maps guest name (relative to the mount) to a host file.
func (f *ioFS) bind(name, host string, writable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[name] = route{host: host, writable: writable}
}

func (f *ioFS) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.routes)
}

func (f *ioFS) lookup(p string) (r route, dir bool, ok bool) {
	p = path.Clean(p)
	switch p {
	case ".", "", "in", "out":
		return route{}, true, true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok = f.routes[p]
	return r, false, ok
}

// hostFS returns a filesystem rooted at the route's directory and the base
// name of its file.
func (r route) hostFS() (experimentalsys.FS, string) {
	return sysfs.DirFS(filepath.Dir(r.host)), filepath.Base(r.host)
}

func (f *ioFS) OpenFile(p string, flag experimentalsys.Oflag, perm fs.FileMode) (experimentalsys.File, experimentalsys.Errno) {
	r, dir, ok := f.lookup(p)
	switch {
	case !ok:
		return nil, experimentalsys.ENOENT
	case dir:
		if flag&(experimentalsys.O_WRONLY|experimentalsys.O_RDWR|experimentalsys.O_CREAT|experimentalsys.O_TRUNC) != 0 {
			return nil, experimentalsys.EISDIR
		}
		return f.emptyDir.OpenFile(".", flag, perm)
	case !r.writable && flag&(experimentalsys.O_WRONLY|experimentalsys.O_RDWR|experimentalsys.O_CREAT|experimentalsys.O_TRUNC|experimentalsys.O_APPEND) != 0:
		return nil, experimentalsys.EROFS
	}
	hfs, name := r.hostFS()
	return hfs.OpenFile(name, flag, perm)
}

func (f *ioFS) Stat(p string) (sys.Stat_t, experimentalsys.Errno) {
	r, dir, ok := f.lookup(p)
	switch {
	case !ok:
		return sys.Stat_t{}, experimentalsys.ENOENT
	case dir:
		return f.emptyDir.Stat(".")
	}
	hfs, name := r.hostFS()
	return hfs.Stat(name)
}

func (f *ioFS) Lstat(p string) (sys.Stat_t, experimentalsys.Errno) {
	return f.Stat(p)
}

func (f *ioFS) Unlink(p string) experimentalsys.Errno {
	r, dir, ok := f.lookup(p)
	switch {
	case !ok:
		return experimentalsys.ENOENT
	case dir:
		return experimentalsys.EISDIR
	case !r.writable:
		return experimentalsys.EROFS
	}
	hfs, name := r.hostFS()
	return hfs.Unlink(name)
}

func (f *ioFS) Utimens(p string, atim, mtim int64) experimentalsys.Errno {
	r, dir, ok := f.lookup(p)
	switch {
	case !ok:
		return experimentalsys.ENOENT
	case dir || !r.writable:
		return experimentalsys.EROFS
	}
	hfs, name := r.hostFS()
	return hfs.Utimens(name, atim, mtim)
}

func (f *ioFS) Chmod(p string, perm fs.FileMode) experimentalsys.Errno {
	r, dir, ok := f.lookup(p)
	switch {
	case !ok:
		return experimentalsys.ENOENT
	case dir || !r.writable:
		return experimentalsys.EROFS
	}
	hfs, name := r.hostFS()
	return hfs.Chmod(name, perm)
}
