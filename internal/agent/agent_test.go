package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSMIPath(t *testing.T) {
	cases := map[string]string{
		"":                     "",
		"/opt/PPU_SDK":         "/opt/PPU_SDK/bin/ppu-smi",
		"/usr/bin/ppu-smi":     "/usr/bin/ppu-smi",
		"/opt/PPU_SDK/ppu-smi": "/opt/PPU_SDK/ppu-smi",
	}
	for in, want := range cases {
		if got := resolveSMIPath(in); got != want {
			t.Errorf("resolveSMIPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveSMIPathFindsNestedToolDir(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "ppu-smi", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(binDir, "ppu-smi")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveSMIPath(root); got != bin {
		t.Errorf("resolveSMIPath(%q) = %q, want %q", root, got, bin)
	}
}
