package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestRunSpinnerAnimatesBrailleAndClearsLine(t *testing.T) {
	var buf bytes.Buffer
	stop := make(chan struct{})
	done := make(chan struct{})
	go runSpinner(&buf, "Building hook", 5*time.Millisecond, stop, done)
	time.Sleep(25 * time.Millisecond)
	close(stop)
	<-done

	out := buf.String()
	if !strings.Contains(out, brailleFrames[0]) {
		t.Fatalf("spinner output missing initial Braille frame: %q", out)
	}
	if !strings.Contains(out, "Building hook") {
		t.Fatalf("spinner output missing label: %q", out)
	}
	if !strings.HasSuffix(out, ansiClear) {
		t.Fatalf("spinner output did not clear line on stop: %q", out)
	}
}

func TestInstallerSpinNoOpWhenNotTTY(t *testing.T) {
	var buf bytes.Buffer
	s := &installer{stdout: &buf, tty: false}
	ran := false
	s.spin("Building hook", func() { ran = true })
	if !ran {
		t.Fatal("spin did not invoke fn")
	}
	if buf.Len() != 0 {
		t.Fatalf("non-TTY spin wrote unexpected output: %q", buf.String())
	}
}
