package main

import (
	"strings"
	"testing"

	"ghostbrowser/internal/nexcore"
)

func TestNexRouting(t *testing.T) {
	p := Profile{Kernel: "nexcore", Fingerprint: Fingerprint{OS: "windows", DeviceType: "desktop"}}
	if !p.useNex() || p.useChromium() || p.useFirefox() {
		t.Fatal("windows desktop should run on nexcore")
	}
	p.Fingerprint.OS = "macos"
	if !p.useNex() || p.useChromium() {
		t.Fatal("macOS desktop should run on nexcore")
	}
	p.Fingerprint = Fingerprint{OS: "android", DeviceType: "phone"}
	if p.useNex() || !p.useChromium() {
		t.Fatal("phones fall back to the open-source kernel")
	}
}

func TestNexSpecMapping(t *testing.T) {
	fp := Fingerprint{OS: "windows", OSVersion: "10", HardwareConc: 12, DeviceMemory: 8, ScreenWidth: 2560, ScreenHeight: 1440,
		WebGLVendor: "Google Inc. (AMD)", WebGLRenderer: "ANGLE (AMD, AMD Radeon RX 6800 XT (0x000073BF) Direct3D11 vs_5_0 ps_5_0, D3D11-31.0.22011.1008)",
		Languages: []string{"hi-IN", "en"}, Timezone: "Asia/Kolkata", WebRTC: "proxy", NoiseSeed: 987654321}
	sp := nexSpec(&Profile{}, fp, Settings{}, "156.0.7680.177", 156, "203.0.113.9")
	args := strings.Join(sp.Flags(), " ")
	for _, want := range []string{
		"--fingerprint-platform=windows", "--fingerprint-platform-version=10.0.0",
		"--fingerprint-brand-version=156.0.7680.177", "--fingerprint-gpu-vendor=AMD",
		"Direct3D11 vs_5_0 ps_5_0, D3D11)", "--fingerprint-hardware-concurrency=12",
		"--fingerprint-screen-width=2560", "--fingerprint-timezone=Asia/Calcutta",
		"--fingerprint-locale=hi-IN", "--fingerprint-webrtc-ip=203.0.113.9",
		"--fingerprint-noise=true", "--fingerprint-sapi-voices=true", "--fingerprint-taskbar-height=48",
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("missing %q in %s", want, args)
		}
	}
	if strings.Contains(args, "D3D11-31") {
		t.Fatal("driver version should be stripped by default")
	}
	sp = nexSpec(&Profile{}, fp, Settings{NexDriverVer: true}, "156.0.7680.177", 156, "")
	if !strings.Contains(strings.Join(sp.Flags(), " "), "D3D11-31.0.22011.1008") {
		t.Fatal("driver version kept when the setting is on")
	}
	for _, a := range sp.Flags() {
		if !nexcore.IsVerified(a) {
			t.Fatalf("unverified %s", a)
		}
	}
	mac := Fingerprint{OS: "macos", OSVersion: "14.5", Languages: []string{"en-US"}}
	ms := strings.Join(nexSpec(&Profile{}, mac, Settings{}, "", 156, "").Flags(), " ")
	if !strings.Contains(ms, "--fingerprint-platform=macos") || !strings.Contains(ms, "--fingerprint-platform-version=14.5.0") || strings.Contains(ms, "sapi") || !strings.Contains(ms, "--fingerprint-brand-version=156.0.0.0") {
		t.Fatalf("mac mapping: %s", ms)
	}
}

func TestNexPickGPU(t *testing.T) {
	for i := 0; i < 50; i++ {
		fp := Fingerprint{OS: "windows", DeviceType: "desktop", ScreenWidth: 3840, ScreenHeight: 2160}
		nexPickGPU(&fp, false)
		if !strings.HasPrefix(fp.WebGLRenderer, "ANGLE (") || strings.Contains(fp.WebGLRenderer, "D3D11-") {
			t.Fatalf("bad renderer %q", fp.WebGLRenderer)
		}
		if !strings.HasPrefix(fp.WebGLVendor, "Google Inc. (") {
			t.Fatalf("bad vendor %q", fp.WebGLVendor)
		}
	}
}

func TestNexAutoMajor(t *testing.T) {
	cs := []nexcore.CoreEntry{{Version: "156", Musted: "OFF", OS: "Windows"}, {Version: "154", Musted: "ON", OS: "Windows"}, {Version: "151", Musted: "ON", OS: "Windows"}, {Version: "160", Musted: "ON", OS: "MacOS"}}
	if got := nexAutoMajor(Settings{}, cs); got != "154" {
		t.Fatalf("mandatory pick = %q", got)
	}
	if got := nexAutoMajor(Settings{NexMajor: "156"}, cs); got != "156" {
		t.Fatalf("chosen pick = %q", got)
	}
	if got := nexAutoMajor(Settings{}, cs[:1]); got != "156" {
		t.Fatalf("fallback pick = %q", got)
	}
}
