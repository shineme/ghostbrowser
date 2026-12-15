package main

import (
	"math/rand"
	"testing"
)

func TestHWPoolNoCollisions(t *testing.T) {
	w, m := len(hwPool("windows")), len(hwPool("macos"))
	if w < 1500 || m < 1500 {
		t.Fatalf("pool too small: windows %d macos %d", w, m)
	}
	hwBatch.m = map[string]int{}
	r := rand.New(rand.NewSource(1))
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		c, ex, ok := hwPick(r, "windows", "")
		if !ok || ex {
			t.Fatalf("pick %d: ok=%v exhausted=%v", i, ok, ex)
		}
		if seen[c.sig()] {
			t.Fatalf("collision at %d", i)
		}
		seen[c.sig()] = true
	}
	for _, c := range hwPool("macos") {
		if c.Renderer == "" || c.Cores == 0 || c.W == 0 {
			t.Fatalf("bad mac cand %+v", c)
		}
	}
	fp := GenerateTyped("laptop", "macos", "141")
	if fp.DeviceType != "laptop" || fp.OS != "macos" || fp.WebGLRenderer == "" || len(fp.Fonts) < 300 {
		t.Fatalf("mac laptop fp: %+v fonts=%d", fp.DeviceType, len(fp.Fonts))
	}
	t.Logf("pool: windows %d, macos %d", w, m)
}
