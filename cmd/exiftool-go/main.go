// Command exiftool-go is the ExifTool command-line application, running on
// WebAssembly. It accepts the same arguments as exiftool.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/yashikota/exiftool-go/v2/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		// A guest blocked reading stdin cannot observe cancellation, so
		// give it a moment to stop cleanly and then exit.
		<-ctx.Done()
		time.Sleep(2 * time.Second)
		os.Exit(130)
	}()

	code, err := cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "exiftool-go: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
