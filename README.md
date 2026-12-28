# exiftool-go

[日本語](README.ja.md)

The real [ExifTool](https://exiftool.org/) for Go, without Perl, ExifTool or cgo on the host.

ExifTool and Perl are compiled to WebAssembly with [zeroperl](https://github.com/6over3/zeroperl) and run inside your process by [wazero](https://github.com/tetratelabs/wazero), a pure Go runtime. Metadata is parsed and written by ExifTool itself, so format support and behavior are ExifTool's.

<img width="1915" height="910" alt="exiftool-go" src="https://github.com/user-attachments/assets/858cac94-806a-4acb-9145-bb1b0a99cd39" />

- Pure Go, cross-compiles anywhere Go does
- Single binary: the module is embedded
- Bundled versions are recorded in [`internal/wasmperl/assets/manifest.json`](internal/wasmperl/assets/manifest.json) (currently ExifTool 13.69, Perl 5.42.0)

To update the embedded ExifTool, upgrade the Go module and rebuild your application, or replace the CLI binary. Updating a system installation of ExifTool has no effect. Check the running version with `eng.Version()` or `exiftool-go -ver`.

## Library

```sh
go get github.com/yashikota/exiftool-go/v2
```

```go
import "github.com/yashikota/exiftool-go/v2"

ctx := context.Background()

eng, err := exiftool.New(ctx, exiftool.Config{})
if err != nil {
	log.Fatal(err)
}
defer eng.Close()

// Read
doc, err := eng.ReadFile(ctx, "photo.jpg", exiftool.ReadOptions{})
if err != nil {
	log.Fatal(err) // *exiftool.Error if ExifTool could not process the file
}
for _, tag := range doc.Tags {
	fmt.Printf("[%s] %s = %s\n", tag.Group1, tag.Name, tag)
}
if model, ok := doc.Get("EXIF:Model"); ok {
	fmt.Println(model.String())
}

// Write a copy
res, err := eng.WriteFile(ctx, "photo.jpg", "out.jpg", []exiftool.Edit{
	exiftool.Set("XMP:Subject", []string{"alpha, beta", "gamma"}),
	exiftool.Set("Artist", "Me"),
	exiftool.Delete("GPS:all"),
}, exiftool.WriteOptions{})

// Or update in place
res, err = eng.UpdateFile(ctx, "photo.jpg", []exiftool.Edit{exiftool.Add("XMP:Subject", "delta")}, exiftool.WriteOptions{})
fmt.Println(res.Changed, res.Warnings)
```

### Reading

`ReadFile` returns a `Document`:

- `Tags` in file order. Each `Tag` has its `Name`, its groups (`Group0` such as `EXIF`, `Group1` such as `ExifIFD`) and a `Value`. Duplicate tags from different groups are all kept; `Key` tells them apart.
- `Value` keeps the structure of the data: `string`, `[]any` for lists, `map[string]any` for structures (`ReadOptions.Struct`) and `Binary` for binary data. Numbers are strings too, exactly as ExifTool formats them; Go never parses them, so no digits are lost in conversion (a value ExifTool itself computed as a floating-point number still has the usual 15 significant digits). `Tag.String()` and `Tag.Strings()` format it.
- `File` holds the host file's name, size, mode and modification time.
- `Warnings` and `Errors` reported by ExifTool. They are collected independently of the selected tags, and any error is also returned as an `*exiftool.Error` together with the partial document.

`ReadOptions` selects tags (`Tags`, `Exclude`, with ExifTool's group and wildcard syntax), and switches to machine-readable values (`Raw`, like `-n`), binary data (`Binary`) or structures (`Struct`). `APIOptions` passes other [ExifTool API options](https://exiftool.org/ExifTool.html#Options). Because sessions are reused, options that run Perl code (`Filter`, `FilterW`), print output of their own (`Verbose`, `HtmlDump`, ...) or conflict with the fields above are rejected with `ErrUnsupportedOption`.

### Writing

Edits are queued for a single write: `Set`, `Delete`, `Add` and `Remove` (the last two for list items). How queued edits interact follows ExifTool's semantics (a later `Set` or `Delete` discards earlier queued values for that tag); split dependent changes into separate calls if the intermediate result matters. Values may be strings, numbers, booleans, `time.Time`, `[]byte` or `Binary` for binary data, slices for lists and maps for structures.

- `WriteFile(src, dst)` never modifies `src`. `dst` must not exist unless `Overwrite` is set.
- `UpdateFile(path)` modifies the file in place, and leaves it untouched if nothing changes.
- ExifTool writes into a staging file next to the destination, which is synced and then renamed over it: either the complete new file is in place or the old one is left as it was. Nothing is buffered in memory. The replaced file is a new file: content, permission bits and (with `PreserveModTime`) the modification time carry over, but its inode, owner, ACLs and extended attributes do not, and other hard links keep the old content. Tags describing the file on disk (`FileName`, `FileModifyDate`, ...) cannot be edited.
- `WriteResult.Changed` is false when ExifTool found nothing to change (for example a PDF tag on a JPEG). Warnings are returned in `WriteResult.Warnings`.
- `PreserveModTime` keeps the source's modification time, like `-P`.

> **PDF metadata is not securely erased.** [ExifTool writes PDF metadata incrementally](https://github.com/exiftool/exiftool/blob/13.69/html/TagNames/PDF.html). Deleting a tag removes it from the active metadata view, but its previous value may remain recoverable in the output PDF, even with `-overwrite_original`. Do not use ExifTool-Go alone to redact or sanitize PDFs.

### Upgrading from v1

v2 is a new API. The v1 package `github.com/yashikota/exiftool-go/pkg/exiftool` stays available at the v1 tags; import `github.com/yashikota/exiftool-go/v2` to switch. `ReadMetadata` becomes `ReadFile`, `WriteMetadata`/`SetTag` become `WriteFile`/`UpdateFile` with `[]Edit`, and `New` takes a context and `Config`.

### Engine

- `New` compiles the module once (a few seconds) and starts a session. Set `Config.CacheDir` to keep the compiled module on disk; later processes then start in about a second.
- An `Engine` is safe for concurrent use. `Config.MaxSessions` sets how many ExifTool interpreters may run in parallel (default 1); each uses tens of MiB. Operations on the same normalized absolute destination path through one Engine are serialized (different spellings, hard links and other processes are not coordinated). `Config.MaxMemory` caps each interpreter's memory, and `Config.MaxResponseBytes` caps one response held on the host side (default 64 MiB).
- Every operation takes a `context.Context`. Cancellation interrupts ExifTool; the interrupted session is discarded and replaced.
- `Close` rejects new operations, waits for running ones and releases everything. Later calls return `ErrClosed`.
- ExifTool sees the host clock (`Config.Now` replaces it, for tests). The sandbox has no time zone database, so local time is UTC.
- Files are passed to ExifTool in place, under their real name, through a virtual filesystem that only exposes the files of the current operation.

## CLI

Download a binary from [Releases](https://github.com/yashikota/exiftool-go/releases) or

```sh
go install github.com/yashikota/exiftool-go/v2/cmd/exiftool-go@latest
```

`exiftool-go` is the ExifTool command-line application and accepts the same arguments:

```sh
exiftool-go photo.jpg
exiftool-go -j -G photo.jpg
exiftool-go -overwrite_original -Author="Me" document.pdf
exiftool-go -o out.pdf -Title="Title" document.pdf
exiftool-go -r -ext jpg -p '$FileName $DateTimeOriginal' photos/
exiftool-go -stay_open True -@ -
```

- The host filesystem is visible as usual and the working directory is the current one, so relative paths, `-@ ARGFILE` and `-stay_open` work as with a native exiftool. On Windows, drive `C:\` appears to ExifTool as `/C`, so paths in ExifTool's output look like `/C/Users/...`.
- On Windows, paths in arguments are translated when they are clearly paths: drive-absolute paths, operands of `-o`, `-tagsFromFile` and `-@`, `-TAG<=FILE`, and existing relative paths with backslashes. Argument files on stdin get the same treatment; argument files on disk should use forward slashes. This translation is best effort: ExifTool's many options make some paths impossible to recognize (UNC and drive-relative paths, values that look like paths), so prefer forward slashes when a path appears inside another argument.
- The compiled module is cached in the user cache directory, so startup takes about a second after the first run. Set `EXIFTOOL_GO_CACHE_DIR` to move the cache, or to `off` to disable it.
- `HOME` (the user's home directory) and `EXIFTOOL_HOME` are passed to ExifTool, which looks for its `.ExifTool_config` there.

## Building the WebAssembly module

```sh
./build/build.sh   # needs Docker
```

This builds `exiftool.wasm`, the matching `exiftool` script and `manifest.json` into `internal/wasmperl/assets`. The tests verify that the three files belong to the same build. The "Build WASM" workflow does the same on GitHub Actions.

## Credits

- [ExifTool](https://exiftool.org/) by Phil Harvey
- [zeroperl](https://github.com/6over3/zeroperl) by 6over3
- [wazero](https://github.com/tetratelabs/wazero) by Tetrate
