package cmd

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/aetherpak/aetherpak/pkg/adder"
)

func TestAddFlagsRegistered(t *testing.T) {
	c, _, err := RootCmd.Find([]string{"add"})
	if err != nil {
		t.Fatalf("find add: %v", err)
	}
	flags := []string{"manifest", "bundle-url", "git", "git-manifest", "submodule-path", "app-id", "id", "branch", "arch", "bundle-sha256", "confirm", "builder-arg"}
	// Every registry option must be exposed as a flag (DRY guarantee).
	for _, opt := range adder.BoolOptions {
		flags = append(flags, opt.Key)
	}
	for _, f := range flags {
		if c.Flags().Lookup(f) == nil {
			t.Errorf("add: missing --%s flag", f)
		}
	}
}

func TestBarProgressNonTTY(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("CLICOLOR_FORCE", "")
	t.Setenv("NO_COLOR", "")
	t.Setenv("TTY_FORCE", "")

	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create stderr pipe: %v", err)
	}
	os.Stderr = w

	p := barProgress()
	p(512, -1)
	p(50, 100)
	p(100, 100)

	w.Close()
	os.Stderr = oldStderr

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	r.Close()

	out := buf.String()
	if !strings.Contains(out, "Downloaded 512 bytes") {
		t.Errorf("expected unknown-total byte count in output, got %q", out)
	}
	if !strings.Contains(out, "100%") {
		t.Errorf("expected completed progress percentage in output, got %q", out)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("expected non-TTY progress output to strip ANSI escapes, got %q", out)
	}
}
