package nexcore

import (
	"strings"
	"testing"
)

func TestPoolCoherentAndThreeVendors(t *testing.T) {
	for _, withDrv := range []bool{true, false} {
		p := Pool(withDrv)
		if len(p) < 40 {
			t.Fatalf("withDriver=%v pool too small: %d", withDrv, len(p))
		}
		v := map[string]int{}
		for _, e := range p {
			v[e.Vendor]++
			if !strings.HasPrefix(e.Angle, "ANGLE (") {
				t.Fatalf("bad angle %q", e.Angle)
			}
			if withDrv {
				if ok, why := ParseANGLEInfo(e.Angle).Coherent(); !ok {
					t.Fatalf("incoherent %s: %s", why, e.Angle)
				}
			} else if strings.Contains(e.Angle, "D3D11-") {
				t.Fatalf("driver not stripped: %s", e.Angle)
			}
		}
		for _, want := range []string{"NVIDIA", "Intel", "AMD"} {
			if v[want] == 0 {
				t.Fatalf("withDriver=%v: no %s in pool (%v)", withDrv, want, v)
			}
		}
	}
}

func TestStripDriver(t *testing.T) {
	in := "ANGLE (AMD, AMD Radeon RX 6800 XT (0x000073BF) Direct3D11 vs_5_0 ps_5_0, D3D11-31.0.22011.1008)"
	want := "ANGLE (AMD, AMD Radeon RX 6800 XT (0x000073BF) Direct3D11 vs_5_0 ps_5_0, D3D11)"
	if got := StripDriver(in); got != want {
		t.Fatalf("got %q", got)
	}
	if got := StripDriver(want); got != want {
		t.Fatalf("idempotent: %q", got)
	}
}

func TestFlagsOnlyVerified(t *testing.T) {
	s := Spec{Seed: 12345, Platform: "windows", PlatformVersion: "15.0.0", BrandVersion: "156.0.7680.177",
		GPUVendor: "NVIDIA", GPURenderer: "ANGLE (NVIDIA, x)", Cores: 8, MemoryGB: 8, ScreenW: 1920, ScreenH: 1080,
		Timezone: "Asia/Calcutta", Locale: "en-IN", StorageQuotaGB: 100, TaskbarHeight: 48, WebRTCIP: "1.2.3.4",
		SearchEngine: "google", SapiVoices: true, FontMetrics: true, KernelMajor: 156}
	f := s.Flags()
	for _, a := range f {
		if !IsVerified(a) {
			t.Fatalf("unverified switch emitted: %s", a)
		}
	}
	if !contains(f, "--fingerprint-noise=true") {
		t.Fatal("noise must be on")
	}
	s.KernelMajor = 120
	if contains(s.Flags(), "--fingerprint-search-engine=google") {
		t.Fatal("search engine below min major")
	}
}

func TestVendorSeedTZ(t *testing.T) {
	if v := VendorOf("Google Inc. (NVIDIA)", ""); v != "NVIDIA" {
		t.Fatal(v)
	}
	if v := VendorOf("Google Inc.", "ANGLE (Intel, Intel(R) UHD Graphics 630 (0x00003E92) Direct3D11 vs_5_0 ps_5_0, D3D11)"); v != "Intel" {
		t.Fatal(v)
	}
	for _, x := range []int64{0, 1, -5, 1 << 62} {
		if s := SeedFrom(x); s < 10000 || s > 99999 {
			t.Fatal(s)
		}
	}
	if KernelTZ("Asia/Kolkata") != "Asia/Calcutta" || KernelTZ("Europe/Berlin") != "Europe/Berlin" {
		t.Fatal("tz")
	}
}

func TestManifestHelpers(t *testing.T) {
	c := CoreEntry{Version: "156", URL: "https://a.net/156.7z?1,https://a.cn/156.7z?1", Musted: "OFF", CoreType: "chrome"}
	if len(c.MirrorURLs()) != 2 || c.BaseURL() != "https://a.net/156.7z" || c.Major() != "156" {
		t.Fatal("mirror parse")
	}
	must, line := IsMandatoryUpgrade("151", []CoreEntry{{Version: "154", Musted: "ON"}, c})
	if !must || line != "154" {
		t.Fatal("mandatory line")
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
