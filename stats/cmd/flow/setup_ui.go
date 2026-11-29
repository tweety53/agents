package main

import (
	"fmt"
	"io"
	"os"
	"time"
)

// brailleFrames is the 8-dot Braille spinner (matches Antigravity's loader).
var brailleFrames = []string{"⣾", "⣽", "⣻", "⢿", "⡿", "⣟", "⣯", "⣷"}

const (
	ansiReset  = "\033[0m"
	ansiBold   = "\033[1m"
	ansiDim    = "\033[2m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiCyan   = "\033[36m"
	ansiClear  = "\r\033[K"
)

func isTTYWriter(w io.Writer, getenv func(string) string) bool {
	if getenv("NO_COLOR") != "" || getenv("TERM") == "dumb" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// spin runs fn while animating the Braille loader on s.stdout when attached to a TTY.
// When not a TTY, fn runs directly with no escape sequences emitted.
func (s *installer) spin(label string, fn func()) {
	if !s.tty {
		fn()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go runSpinner(s.stdout, label, 80*time.Millisecond, stop, done)
	defer func() {
		close(stop)
		<-done
	}()
	fn()
}

func runSpinner(w io.Writer, label string, interval time.Duration, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	i := 0
	render := func() {
		fmt.Fprintf(w, "%s%s%s%s %s", ansiClear, ansiCyan, brailleFrames[i%len(brailleFrames)], ansiReset, label)
		i++
	}
	render()
	for {
		select {
		case <-stop:
			fmt.Fprint(w, ansiClear)
			return
		case <-tick.C:
			render()
		}
	}
}
