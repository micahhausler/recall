package main

import (
	"fmt"
	"io"
	"os"

	"github.com/micahhausler/recall/internal/wrap"
	"golang.org/x/term"
)

// minWrapWidth is the narrowest terminal recall wraps for.
const minWrapWidth = 40

// stdoutWidth is the width to wrap stdout at, one less than the
// terminal's, or 0 when stdout isn't a terminal; tests swap it.
var stdoutWidth = func() int {
	w, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w < minWrapWidth {
		return 0
	}
	return w - 1
}

// say prints like fmt.Printf, wrapping each line to stdoutWidth.
func say(format string, args ...any) {
	fmt.Print(wrap.Text(fmt.Sprintf(format, args...), stdoutWidth()))
}

// wrapOut is w wrapping each line to stdoutWidth; at width 0 it passes
// writes through. Callers Flush it when done.
func wrapOut(w io.Writer) *wrap.Writer {
	return &wrap.Writer{W: w, Width: stdoutWidth()}
}
