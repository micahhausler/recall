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

// stdoutWidth is the width to wrap stdout at; tests swap it.
var stdoutWidth = func() int { return termWidth(os.Stdout) }

// stderrWidth is the width to wrap stderr at; tests swap it.
var stderrWidth = func() int { return termWidth(os.Stderr) }

// termWidth is one less than f's terminal width, or 0 when f isn't a
// terminal.
func termWidth(f *os.File) int {
	w, _, err := term.GetSize(int(f.Fd()))
	if err != nil || w < minWrapWidth {
		return 0
	}
	return w - 1
}

// say prints like fmt.Printf, wrapping each line to stdoutWidth.
func say(format string, args ...any) {
	fmt.Print(wrap.Text(fmt.Sprintf(format, args...), stdoutWidth()))
}

// wrapped runs fn on wrapOut(w) and flushes it.
func wrapped(w io.Writer, fn func(io.Writer)) error {
	out := wrapOut(w)
	fn(out)
	return out.Flush()
}

// wrapOut is w wrapping each line to stdoutWidth; at width 0 it passes
// writes through. Callers Flush it when done.
func wrapOut(w io.Writer) *wrap.Writer {
	return &wrap.Writer{W: w, Width: stdoutWidth()}
}
