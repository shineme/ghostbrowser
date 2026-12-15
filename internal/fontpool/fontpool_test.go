package fontpool

import (
	"strings"
	"testing"
)

func TestPickStockAndDiffers(t *testing.T) {
	for _, os := range []string{"windows", "macos", "linux"} {
		core, _ := Counts(os)
		hashes := map[string]int{}
		for i := int64(1); i <= 200; i++ {
			l := Pick(os, Seed(i*7919))
			if len(l) < core {
				t.Fatalf("%s: %d fonts < core %d", os, len(l), core)
			}
			hashes[strings.Join(l, ",")]++
		}
		if min := map[string]int{"linux": 60}[os]; (min == 0 && len(hashes) < 150) || len(hashes) < min {
			t.Fatalf("%s: only %d distinct font sets in 200 profiles", os, len(hashes))
		}
	}
	if Pick("android", 5) != nil {
		t.Fatal("android has no table")
	}
	a, b := Pick("windows", 42), Pick("windows", 42)
	if strings.Join(a, ",") != strings.Join(b, ",") {
		t.Fatal("not deterministic")
	}
}
