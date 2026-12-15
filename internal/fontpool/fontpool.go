// Package fontpool builds a per-profile font list from the stock factory font
// set of the target OS plus a seeded subset of its optional font packages.
//
// The font tables and the package selection rule come from Moltskin-Browser's
// 0006 font filter patch (MIT): every window shows the full stock set (about
// 92 Windows / 300 macOS / 34 Linux families, so it never looks stripped) and
// a deterministic, per-profile share of optional language packs and Office /
// OSS fonts grouped by real package, so profiles on one host do not share a
// font hash while private, user-installed fonts stay hidden.
package fontpool

import (
	"sort"
	"strings"
)

type optFont struct {
	Name string
	Pkg  uint32
}

func mix(v uint32) uint32 {
	v ^= v >> 16
	v *= 0x7feb352d
	v ^= v >> 15
	v *= 0x846ca68b
	v ^= v >> 16
	return v
}

// PackageEnabled reports whether optional package pkg is installed on the
// profile with this seed: 15% of profiles carry no optional packages, the rest
// carry a seeded 20–75% share of them.
func PackageEnabled(seed, pkg uint32) bool {
	if seed == 0 {
		return false
	}
	if mix(seed^0x464E5431)%100 < 15 {
		return false
	}
	ratio := 20 + mix(seed^0x464E5432)%56
	return mix(seed^(pkg*0x9E3779B1)^0x464E5433)%100 < ratio
}

func tables(osName string) ([]string, []optFont) {
	switch strings.ToLower(osName) {
	case "macos", "mac", "darwin":
		return coreMacos, optionalMacos
	case "linux":
		return coreLinux, optionalLinux
	case "windows", "win":
		return coreWindows, optionalWindows
	}
	return nil, nil
}

// Supported reports whether the OS has a factory font table.
func Supported(osName string) bool { c, _ := tables(osName); return c != nil }

// Seed folds a profile's 64-bit noise seed into the 32-bit package seed.
func Seed(noise int64) uint32 {
	s := mix(uint32(noise) ^ mix(uint32(noise>>32)^0x5EED))
	if s == 0 {
		s = 1
	}
	return s
}

// Pick returns the font families for the OS and seed, sorted, without
// duplicates. It returns nil for an OS without a table.
func Pick(osName string, seed uint32) []string {
	core, opt := tables(osName)
	if core == nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(core)+len(opt)/2)
	add := func(n string) {
		if k := strings.ToLower(n); !seen[k] {
			seen[k] = true
			out = append(out, n)
		}
	}
	for _, n := range core {
		add(n)
	}
	for _, f := range opt {
		if PackageEnabled(seed, f.Pkg) {
			add(f.Name)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out
}

// Counts returns the size of the stock set and of the optional pool.
func Counts(osName string) (core, optional int) {
	c, o := tables(osName)
	return len(c), len(o)
}

// All lists every family the OS can show: the stock set, then the optional pool.
func All(osName string) []string {
	core, opt := tables(osName)
	out := append([]string{}, core...)
	for _, f := range opt {
		out = append(out, f.Name)
	}
	return out
}
