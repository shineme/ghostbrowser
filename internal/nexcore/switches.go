package nexcore

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// VerifiedSwitches are the --fingerprint-* switches confirmed to exist in the
// NexBrowser kernel (application code and chrome.dll string table). Chromium
// silently ignores unknown switches, so nothing outside this list is emitted.
var VerifiedSwitches = []string{
	"--fingerprint", "--fingerprint-noise", "--fingerprint-platform",
	"--fingerprint-brand", "--fingerprint-brand-version",
	"--fingerprint-gpu-vendor", "--fingerprint-gpu-renderer",
	"--fingerprint-hardware-concurrency", "--fingerprint-device-memory",
	"--fingerprint-platform-version", "--fingerprint-storage-quota",
	"--fingerprint-taskbar-height", "--fingerprint-max-touch-points",
	"--fingerprint-timezone", "--fingerprint-locale",
	"--fingerprint-webrtc-ip", "--fingerprint-search-engine",
	"--fingerprint-sapi-voices", "--fingerprint-windows-font-metrics",
	"--fingerprint-allow-3p-cookies", "--fingerprint-portable-cookies",
	"--fingerprint-transparent-proxy-dns", "--fingerprint-screen-width",
	"--fingerprint-screen-height", "--fingerprint-window-chrome",
	"--fingerprint-headless",
}

// IsVerified reports whether a --fingerprint* switch (with or without =value) is known.
func IsVerified(arg string) bool {
	name := arg
	if i := strings.IndexByte(arg, '='); i > 0 {
		name = arg[:i]
	}
	for _, s := range VerifiedSwitches {
		if s == name {
			return true
		}
	}
	return false
}

// SearchEngineMinMajor: --fingerprint-search-engine has no effect below this kernel.
const SearchEngineMinMajor = 136

// Spec is everything the kernel takes on its command line for one profile.
type Spec struct {
	Seed            int    // 10000..99999
	Platform        string // windows | macos
	PlatformVersion string // UA-CH platformVersion, e.g. 15.0.0 (Win11), 10.0.0 (Win10)
	BrandVersion    string // full Chrome version, e.g. 156.0.7680.177
	GPUVendor       string // NVIDIA | AMD | Intel | Apple
	GPURenderer     string // full ANGLE string
	Cores           int
	MemoryGB        int
	ScreenW         int
	ScreenH         int
	TouchPoints     int
	Timezone        string // already in the kernel's (legacy ICU) spelling
	Locale          string
	StorageQuotaGB  int
	TaskbarHeight   int
	WebRTCIP        string // "" = leave WebRTC alone
	SearchEngine    string
	SapiVoices      bool
	FontMetrics     bool
	KernelMajor     int
}

// Flags maps a Spec onto the kernel's switches. Noise is always on:
// --fingerprint-noise=false gives identical canvas output across seeds.
func (s Spec) Flags() []string {
	a := []string{
		fmt.Sprintf("--fingerprint=%d", s.Seed),
		"--fingerprint-noise=true",
		"--fingerprint-platform=" + s.Platform,
	}
	if s.BrandVersion != "" {
		a = append(a, "--fingerprint-brand-version="+s.BrandVersion)
	}
	if s.PlatformVersion != "" {
		a = append(a, "--fingerprint-platform-version="+s.PlatformVersion)
	}
	if s.GPURenderer != "" {
		a = append(a, "--fingerprint-gpu-vendor="+s.GPUVendor, "--fingerprint-gpu-renderer="+s.GPURenderer)
	}
	if s.Cores > 0 {
		a = append(a, fmt.Sprintf("--fingerprint-hardware-concurrency=%d", s.Cores))
	}
	if s.MemoryGB > 0 {
		a = append(a, fmt.Sprintf("--fingerprint-device-memory=%d", s.MemoryGB))
	}
	if s.ScreenW > 0 && s.ScreenH > 0 {
		a = append(a, fmt.Sprintf("--fingerprint-screen-width=%d", s.ScreenW), fmt.Sprintf("--fingerprint-screen-height=%d", s.ScreenH))
	}
	a = append(a, fmt.Sprintf("--fingerprint-max-touch-points=%d", s.TouchPoints))
	if s.Timezone != "" {
		a = append(a, "--fingerprint-timezone="+s.Timezone)
	}
	if s.Locale != "" {
		a = append(a, "--fingerprint-locale="+s.Locale)
	}
	if s.StorageQuotaGB > 0 {
		a = append(a, fmt.Sprintf("--fingerprint-storage-quota=%d", int64(s.StorageQuotaGB)*1024*1024*1024))
	}
	if s.TaskbarHeight > 0 {
		a = append(a, fmt.Sprintf("--fingerprint-taskbar-height=%d", s.TaskbarHeight))
	}
	if s.WebRTCIP != "" {
		a = append(a, "--fingerprint-webrtc-ip="+s.WebRTCIP)
	}
	if s.SearchEngine != "" && (s.KernelMajor == 0 || s.KernelMajor >= SearchEngineMinMajor) {
		a = append(a, "--fingerprint-search-engine="+s.SearchEngine)
	}
	if s.SapiVoices {
		a = append(a, "--fingerprint-sapi-voices=true")
	}
	if s.FontMetrics {
		a = append(a, "--fingerprint-windows-font-metrics=true")
	}
	return a
}

// SeedFrom maps any 64-bit seed onto the kernel's 5-digit seed range.
func SeedFrom(v int64) int {
	if v < 0 {
		v = -v
	}
	return int(v%90000) + 10000
}

// VendorOf turns "Google Inc. (NVIDIA)" or an ANGLE string into "NVIDIA".
func VendorOf(webglVendor, renderer string) string {
	v := webglVendor
	if i, j := strings.IndexByte(v, '('), strings.LastIndexByte(v, ')'); i >= 0 && j > i {
		v = v[i+1 : j]
	}
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "Google Inc.") {
		if a := ParseANGLEInfo(renderer); a.Vendor != "" {
			v = a.Vendor
		}
	}
	if strings.HasPrefix(v, "Intel") {
		v = "Intel"
	}
	return v
}

var driverSeg = regexp.MustCompile(`, (D3D11|D3D9|D3D12|nvldumdx\.dll|aticfx64\.dll|igdumdim64\.dll)-[0-9.]+\)$`)

// StripDriver removes the driver version from an ANGLE string:
// "..., D3D11-31.0.22011.1008)" -> "..., D3D11)".
func StripDriver(angle string) string {
	return driverSeg.ReplaceAllStringFunc(angle, func(m string) string {
		i := strings.IndexByte(m, '-')
		return m[:i] + ")"
	})
}

// legacyTZ: the kernel's ICU reports CLDR canonical (older) zone names, and so
// does real Chrome. A profile must carry the name the page will read.
var legacyTZ = map[string]string{
	"Asia/Kolkata":                   "Asia/Calcutta",
	"Asia/Ho_Chi_Minh":               "Asia/Saigon",
	"Europe/Kyiv":                    "Europe/Kiev",
	"Asia/Kathmandu":                 "Asia/Katmandu",
	"Asia/Yangon":                    "Asia/Rangoon",
	"America/Argentina/Buenos_Aires": "America/Buenos_Aires",
}

// KernelTZ returns the zone name the kernel reports for tz.
func KernelTZ(tz string) string {
	if v, ok := legacyTZ[tz]; ok {
		return v
	}
	return tz
}

var (
	poolOnce sync.Once
	pool     []GPUEntry
	poolErr  error
)

// Pool returns the built-in GPU pool (coherent entries only), newest first.
// withDriver=false strips the driver version and de-duplicates.
func Pool(withDriver bool) []GPUEntry {
	poolOnce.Do(func() {
		pool, poolErr = BuiltinSeedEntries()
		sort.SliceStable(pool, func(i, j int) bool { return pool[i].ReleaseY > pool[j].ReleaseY })
	})
	if withDriver {
		return append([]GPUEntry(nil), pool...)
	}
	seen := map[string]bool{}
	out := make([]GPUEntry, 0, len(pool))
	for _, e := range pool {
		e.Angle = StripDriver(e.Angle)
		e.DriverVer = ""
		if seen[e.Angle] {
			continue
		}
		seen[e.Angle] = true
		out = append(out, e)
	}
	return out
}

// MajorOf returns the leading number of a version ("156.0.1" -> 156).
func MajorOf(v string) int {
	if i := strings.IndexByte(v, '.'); i > 0 {
		v = v[:i]
	}
	n, _ := strconv.Atoi(strings.TrimSpace(v))
	return n
}
