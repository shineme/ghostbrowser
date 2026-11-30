package main

import (
	"strings"
	"sync"
)

// Host font families, read once. Fonts installed on this computer but not in
// a profile's font list are shadowed in pages with an empty web font of the
// same name, so measurement probes see the fallback (as if not installed).
var (
	hostFontsOnce sync.Once
	hostFontsList []string
)

func hostFonts() []string {
	hostFontsOnce.Do(func() { hostFontsList = dedupeFamilies(readHostFonts()) })
	return hostFontsList
}

func dedupeFamilies(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, f := range in {
		f = strings.TrimSpace(f)
		k := strings.ToLower(f)
		if f == "" || seen[k] || strings.HasPrefix(f, ".") || strings.HasPrefix(f, "@") {
			continue
		}
		seen[k] = true
		out = append(out, f)
	}
	return out
}

// blockedFonts: host families the profile's list does not have. Empty list =
// the profile does not restrict fonts.
func blockedFonts(profileFonts []string) []string {
	if len(profileFonts) == 0 {
		return nil
	}
	keep := map[string]bool{}
	for _, f := range profileFonts {
		keep[strings.ToLower(strings.TrimSpace(f))] = true
	}
	out := []string{}
	for _, f := range hostFonts() {
		if !keep[strings.ToLower(f)] {
			out = append(out, f)
		}
	}
	return out
}

// emptyFontB64 is a valid TrueType font with no glyphs and no cmap entries
// (fontTools FontBuilder): every character falls through to the next family.
const emptyFontB64 = "AAEAAAAKAIAAAwAgT1MvMkD2P0QAAAEoAAAAYGNtYXAADABGAAABjAAAACxnbHlmAAAAAAAAAbwAAAABaGVhZC17yxQAAACsAAAANmhoZWEDIf86AAAA5AAAACRobXR4AAAAAAAAAYgAAAAEbG9jYQAAAAAAAAG4AAAABG1heHAAAgACAAABCAAAACBuYW1lN0uJ0QAAAcAAAABgcG9zdAADAAAAAAIgAAAAJAABAAAAAQAAU7d2Gl8PPPUAAwPoAAAAAOcyxRoAAAAA5zLFGgAAAAAAAAAAAAAAAwACAAAAAAAAAAEAAAMg/zgAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAEAAAABAAAAAAAAAAAAAgAAAAAAAAAAAAAAAAAAAAAAAwAAAZAABQAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAPz8/PwAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAgAAAAAAAAAAAAAgAAAAMAAAAUAAMAAQAAABQABAAYAAAAAgACAAAAAP//AAD//wABAAAAAAAAAAAAAAAAAAQANgABAAAAAAABAAcAAAABAAAAAAACAAcABwADAAEECQABAA4ADgADAAEECQACAA4AHEdiRW1wdHlSZWd1bGFyAEcAYgBFAG0AcAB0AHkAUgBlAGcAdQBsAGEAcgACAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAA=="
