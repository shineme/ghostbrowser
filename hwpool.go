package main

import (
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Hardware pool: every spec-checked desktop/laptop combination of GPU, OS
// version, CPU cores, device memory and screen, weighted by real-world share.
// New profiles draw from it without replacement (least-used signature first),
// so a batch of a thousand Windows profiles does not repeat a machine until the
// pool runs out.
//
// The templates (GPU families, core counts, chassis-bound screens, OS version
// weights, Apple Silicon minimum macOS) come from Moltskin-Browser's
// chromium_presets.py (MIT, github.com/yushui2022/Moltskin-Browser).

type hwCand struct {
	Label    string  `json:"label"`
	OS       string  `json:"os"`
	OSVer    string  `json:"osVersion"`
	Type     string  `json:"deviceType"` // desktop | laptop
	Vendor   string  `json:"webglVendor"`
	Renderer string  `json:"webglRenderer"`
	Cores    int     `json:"cores"`
	Memory   int     `json:"memory"`
	W        int     `json:"w"`
	H        int     `json:"h"`
	DPR      float64 `json:"dpr"`
	Weight   float64 `json:"-"`
}

func (c hwCand) sig() string {
	return hwSignature(c.OS, c.OSVer, c.Renderer, c.Cores, c.Memory, c.W, c.H, c.DPR)
}

func hwSignature(os, ver, renderer string, cores, mem, w, h int, dpr float64) string {
	return fmt.Sprintf("%s:%s|%s|%d|%d|%dx%d@%g", os, ver, renderer, cores, mem, w, h, dpr)
}

// fpHWSignature is the pool signature of an existing fingerprint.
func fpHWSignature(fp Fingerprint) string {
	if fp.WebGLRenderer == "" || fp.ScreenWidth == 0 {
		return ""
	}
	ver := fp.OSVersion
	if fp.OS == "windows" && ver != "10" {
		pv := fp.PlatformVersion
		if pv == "" {
			pv = "15.0.0"
		}
		ver = "11:" + pv
	}
	return hwSignature(fp.OS, ver, fp.WebGLRenderer, fp.HardwareConc, fp.DeviceMemory, fp.ScreenWidth, fp.ScreenHeight, fp.PixelRatio)
}

type hwScreen struct {
	w, h int
	dpr  float64
}

func scr(s string) hwScreen { // "1920x1080@1.25"
	var w, h int
	var d float64
	fmt.Sscanf(strings.Replace(s, "@", " ", 1), "%dx%d %g", &w, &h, &d)
	return hwScreen{w, h, d}
}

func scrs(list ...string) []hwScreen {
	out := make([]hwScreen, len(list))
	for i, s := range list {
		out[i] = scr(s)
	}
	return out
}

type verW struct {
	v string
	w float64
}

var (
	hwWinVers   = []verW{{"10", 24}, {"11:13.0.0", 8}, {"11:14.0.0", 16}, {"11:15.0.0", 26}, {"11:19.0.0", 26}} // "11:<UA-CH platformVersion>"
	hwWin11Only = []verW{{"11:14.0.0", 20}, {"11:15.0.0", 38}, {"11:19.0.0", 42}}
	hwMacVers   = []verW{{"14.5", 3}, {"14.6", 5}, {"14.7.1", 6}, {"15.1.1", 7}, {"15.2", 9}, {"15.3.2", 12}, {"15.4.1", 14}, {"15.5", 16}, {"26.1", 8}, {"26.2", 11}, {"26.3", 13}, {"26.4", 15}, {"27.0.1", 7}, {"27.1", 10}, {"27.2.1", 12}}
	hwAppleMin  = map[string]float64{"Apple M1": 11, "Apple M1 Pro": 11, "Apple M2": 12.5, "Apple M2 Pro": 12.5, "Apple M3": 14, "Apple M3 Pro": 14, "Apple M4": 15, "Apple M4 Pro": 15, "Apple M5": 26, "Apple M5 Pro": 26, "Apple M5 Max": 26}

	hwWinOffice  = scrs("1366x768@1", "1440x900@1", "1536x864@1.25", "1600x900@1", "1920x1080@1", "1920x1080@1.25")
	hwWinLaptop  = scrs("1280x800@1.5", "1366x768@1", "1536x864@1.25", "1536x960@1.25", "1707x960@1.5", "1920x1080@1.25", "1920x1080@1", "2048x1152@1.25", "2560x1440@1.25", "2560x1600@1.5")
	hwWinDesktop = scrs("1600x900@1", "1707x960@1.5", "1920x1080@1", "1920x1080@1.25", "2048x1152@1.25", "2560x1440@1", "2560x1440@1.25", "3840x2160@1.5")

	hwMBA13   = scrs("1280x800@2", "1440x900@2", "1680x1050@2", "1920x1080@1", "1920x1080@2", "2560x1440@1")
	hwMBA15   = scrs("1280x832@2", "1440x900@2", "1470x956@2", "1680x1050@2", "1710x1112@2", "1920x1080@2", "2560x1440@2")
	hwMBP14   = scrs("1352x878@2", "1512x982@2", "1800x1169@2", "1920x1080@2", "2304x1296@2", "2560x1440@2")
	hwMBP16   = scrs("1496x967@2", "1728x1117@2", "2048x1280@2", "2560x1440@2", "3008x1692@2")
	hwMacDesk = scrs("1920x1080@1", "1920x1080@2", "2304x1296@2", "2560x1440@1", "2560x1440@2", "3008x1692@2")
)

type hwWinTpl struct {
	label, vendor, renderer string
	weight                  float64
	vers                    []verW
	cores, mem              []int
	screens                 []hwScreen
	laptop                  bool
}

var hwWinTemplates = []hwWinTpl{
	{"Intel UHD 630", "Google Inc. (Intel)", "ANGLE (Intel, Intel(R) UHD Graphics 630 (0x00003E9B) Direct3D11 vs_5_0 ps_5_0, D3D11)", 11, hwWinVers, []int{4, 6, 8}, []int{4, 8}, hwWinOffice, false},
	{"Intel UHD 730", "Google Inc. (Intel)", "ANGLE (Intel, Intel(R) UHD Graphics 730 (0x00004692) Direct3D11 vs_5_0 ps_5_0, D3D11)", 9, hwWinVers, []int{6, 8, 12}, []int{4, 8}, hwWinOffice, false},
	{"Intel UHD 770", "Google Inc. (Intel)", "ANGLE (Intel, Intel(R) UHD Graphics 770 (0x00004680) Direct3D11 vs_5_0 ps_5_0, D3D11)", 8, hwWinVers, []int{8, 12, 16}, []int{8}, hwWinDesktop, false},
	{"Intel Iris Xe", "Google Inc. (Intel)", "ANGLE (Intel, Intel(R) Iris(R) Xe Graphics (0x00009A49) Direct3D11 vs_5_0 ps_5_0, D3D11)", 16, hwWinVers, []int{8, 12}, []int{4, 8}, hwWinLaptop, true},
	{"Intel Arc", "Google Inc. (Intel)", "ANGLE (Intel, Intel(R) Arc(TM) Graphics (0x00007D55) Direct3D11 vs_5_0 ps_5_0, D3D11)", 5, hwWin11Only, []int{12, 14, 16}, []int{8}, hwWinLaptop, true},
	{"GTX 1650", "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce GTX 1650 (0x00001F82) Direct3D11 vs_5_0 ps_5_0, D3D11)", 7, hwWinVers, []int{6, 8, 12}, []int{4, 8}, hwWinOffice, false},
	{"GTX 1660 SUPER", "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce GTX 1660 SUPER (0x000021C4) Direct3D11 vs_5_0 ps_5_0, D3D11)", 6, hwWinVers, []int{6, 8, 12}, []int{8}, hwWinDesktop, false},
	{"RTX 2060", "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce RTX 2060 (0x00001F08) Direct3D11 vs_5_0 ps_5_0, D3D11)", 6, hwWinVers, []int{6, 8, 12}, []int{8}, hwWinDesktop, false},
	{"RTX 3060", "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce RTX 3060 (0x00002503) Direct3D11 vs_5_0 ps_5_0, D3D11)", 12, hwWinVers, []int{8, 12, 16}, []int{8}, hwWinDesktop, false},
	{"RTX 4060", "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce RTX 4060 (0x00002882) Direct3D11 vs_5_0 ps_5_0, D3D11)", 10, hwWinVers, []int{8, 12, 16}, []int{8}, hwWinDesktop, false},
	{"RTX 4070", "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce RTX 4070 (0x00002786) Direct3D11 vs_5_0 ps_5_0, D3D11)", 4, hwWin11Only, []int{12, 16}, []int{8}, hwWinDesktop, false},
	{"RX 6600", "Google Inc. (AMD)", "ANGLE (AMD, AMD Radeon RX 6600 (0x00000073) Direct3D11 vs_5_0 ps_5_0, D3D11)", 5, hwWinVers, []int{8, 12, 16}, []int{8}, hwWinDesktop, false},
	{"Radeon 780M", "Google Inc. (AMD)", "ANGLE (AMD, AMD Radeon 780M Graphics (0x000015BF) Direct3D11 vs_5_0 ps_5_0, D3D11)", 5, hwWin11Only, []int{12, 16}, []int{8}, hwWinLaptop, true},
	{"RX 7600", "Google Inc. (AMD)", "ANGLE (AMD, AMD Radeon RX 7600 (0x00007480) Direct3D11 vs_5_0 ps_5_0, D3D11)", 4, hwWin11Only, []int{8, 12, 16}, []int{8}, hwWinDesktop, false},
}

type hwChassis struct {
	cores   []int
	screens []hwScreen
	laptop  bool
}

type hwMacTpl struct {
	chip    string
	weight  float64
	chassis []hwChassis
}

var hwMacTemplates = []hwMacTpl{
	{"Apple M1", 18, []hwChassis{{[]int{8}, hwMBA13, true}}},
	{"Apple M2", 20, []hwChassis{{[]int{8}, hwMBA15, true}}},
	{"Apple M1 Pro", 7.5, []hwChassis{{[]int{8, 10}, hwMBP14, true}, {[]int{10}, hwMBP16, true}}},
	{"Apple M2 Pro", 7.5, []hwChassis{{[]int{10}, hwMBP14, true}, {[]int{12}, hwMBP16, true}}},
	{"Apple M3", 18, []hwChassis{{[]int{8}, hwMBA15, true}, {[]int{8}, hwMBP14, true}}},
	{"Apple M3 Pro", 6.5, []hwChassis{{[]int{11}, hwMBP14, true}, {[]int{12}, hwMBP16, true}}},
	{"Apple M4", 14, []hwChassis{{[]int{10}, hwMBA15, true}, {[]int{10}, hwMBP14, true}, {[]int{8, 10}, hwMacDesk, false}}},
	{"Apple M4 Pro", 4.5, []hwChassis{{[]int{12}, hwMBP14, true}, {[]int{14}, hwMBP16, true}, {[]int{12, 14}, hwMacDesk, false}}},
	{"Apple M5", 2.2, []hwChassis{{[]int{10}, hwMBA15, true}, {[]int{10}, hwMBP14, true}}},
	{"Apple M5 Pro", 1.1, []hwChassis{{[]int{14}, hwMBP14, true}, {[]int{14}, hwMBP16, true}}},
	{"Apple M5 Max", 0.7, []hwChassis{{[]int{16}, hwMBP14, true}, {[]int{16, 18}, hwMBP16, true}, {[]int{16, 18}, hwMacDesk, false}}},
}

func macMajorMinor(v string) float64 {
	p := strings.Split(v, ".")
	f, _ := strconv.ParseFloat(p[0], 64)
	if len(p) > 1 {
		m, _ := strconv.ParseFloat(p[1], 64)
		f += m / 10
	}
	return f
}

var (
	hwPoolOnce sync.Once
	hwPoolMap  map[string][]hwCand // os -> candidates
)

func hwPool(osName string) []hwCand {
	hwPoolOnce.Do(func() {
		hwPoolMap = map[string][]hwCand{"windows": buildWinPool(), "macos": buildMacPool()}
	})
	return hwPoolMap[osName]
}

func addCand(by map[string]int, out *[]hwCand, c hwCand) {
	if i, ok := by[c.sig()]; ok {
		(*out)[i].Weight += c.Weight
		return
	}
	by[c.sig()] = len(*out)
	*out = append(*out, c)
}

func buildWinPool() []hwCand {
	var out []hwCand
	by := map[string]int{}
	for _, t := range hwWinTemplates {
		var tw float64
		for _, v := range t.vers {
			tw += v.w
		}
		denom := float64(len(t.cores) * len(t.mem) * len(t.screens))
		typ := "desktop"
		if t.laptop {
			typ = "laptop"
		}
		for _, v := range t.vers {
			w := t.weight * (v.w / tw) / denom
			for _, c := range t.cores {
				for _, m := range t.mem {
					for _, s := range t.screens {
						addCand(by, &out, hwCand{Label: "Windows · " + t.label, OS: "windows", OSVer: v.v, Type: typ, Vendor: t.vendor, Renderer: t.renderer, Cores: c, Memory: m, W: s.w, H: s.h, DPR: s.dpr, Weight: w})
					}
				}
			}
		}
	}
	return out
}

func buildMacPool() []hwCand {
	var out []hwCand
	by := map[string]int{}
	for _, t := range hwMacTemplates {
		var vers []verW
		var tw float64
		for _, v := range hwMacVers {
			if macMajorMinor(v.v) >= hwAppleMin[t.chip] {
				vers = append(vers, v)
				tw += v.w
			}
		}
		var variants int
		for _, ch := range t.chassis {
			variants += len(ch.cores) * len(ch.screens)
		}
		renderer := "ANGLE (Apple, ANGLE Metal Renderer: " + t.chip + ", Unspecified Version)"
		for _, v := range vers {
			w := t.weight * (v.w / tw) / float64(variants)
			for _, ch := range t.chassis {
				typ := "desktop"
				if ch.laptop {
					typ = "laptop"
				}
				for _, c := range ch.cores {
					for _, s := range ch.screens {
						addCand(by, &out, hwCand{Label: "macOS · " + t.chip, OS: "macos", OSVer: v.v, Type: typ, Vendor: "Google Inc. (Apple)", Renderer: renderer, Cores: c, Memory: 8, W: s.w, H: s.h, DPR: s.dpr, Weight: w})
					}
				}
			}
		}
	}
	return out
}

// hwUsedSignatures returns how many existing profiles use each signature; set
// by the app at startup (nil in tests = nothing used yet).
var hwUsedSignatures func() map[string]int

// hwBatch remembers signatures handed out in this process but maybe not yet
// saved, so a bulk create of N profiles does not draw the same machine twice.
var hwBatch = struct {
	sync.Mutex
	m map[string]int
}{m: map[string]int{}}

// hwPick draws one candidate for os and device type ("" = either) from the
// least-used tier, weighted by share. exhausted is true when every
// combination is already in use at least once.
func hwPick(r *rand.Rand, osName, devType string) (c hwCand, exhausted, ok bool) {
	pool := hwPool(osName)
	if devType == "desktop" || devType == "laptop" {
		var f []hwCand
		for _, x := range pool {
			if x.Type == devType {
				f = append(f, x)
			}
		}
		pool = f
	}
	if len(pool) == 0 {
		return hwCand{}, false, false
	}
	used := map[string]int{}
	if hwUsedSignatures != nil {
		for k, v := range hwUsedSignatures() {
			used[k] = v
		}
	}
	hwBatch.Lock()
	defer hwBatch.Unlock()
	for k, v := range hwBatch.m {
		if v > used[k] {
			used[k] = v
		}
	}
	minUse := -1
	for _, x := range pool {
		if u := used[x.sig()]; minUse < 0 || u < minUse {
			minUse = u
		}
	}
	var elig []hwCand
	var total float64
	for _, x := range pool {
		if used[x.sig()] == minUse {
			elig = append(elig, x)
			total += x.Weight
		}
	}
	pt := r.Float64() * total
	c = elig[len(elig)-1]
	for _, x := range elig {
		if pt -= x.Weight; pt <= 0 {
			c = x
			break
		}
	}
	hwBatch.m[c.sig()] = used[c.sig()] + 1
	return c, minUse > 0, true
}

// applyHW writes a candidate onto a fingerprint.
func applyHW(fp *Fingerprint, c hwCand) {
	fp.OS, fp.DeviceType = c.OS, c.Type
	fp.OSVersion, fp.PlatformVersion = splitHWVer(c.OSVer)
	fp.WebGLVendor, fp.WebGLRenderer = c.Vendor, c.Renderer
	fp.HardwareConc, fp.DeviceMemory = c.Cores, c.Memory
	fp.ScreenWidth, fp.ScreenHeight, fp.PixelRatio, fp.ColorDepth = c.W, c.H, c.DPR, 24
	fp.MaxTouchPoints = 0
	fp.DeviceName, fp.DeviceModel = "", ""
}

// HWPoolStats is shown in Settings → 新建环境模板.
type HWPoolStats struct {
	Windows     int `json:"windows"`
	Macos       int `json:"macos"`
	UsedWindows int `json:"usedWindows"`
	UsedMacos   int `json:"usedMacos"`
	Collisions  int `json:"collisions"` // profile pairs sharing one signature
}

func hwPoolStats(profiles []Profile) HWPoolStats {
	st := HWPoolStats{Windows: len(hwPool("windows")), Macos: len(hwPool("macos"))}
	in := map[string]map[string]bool{"windows": {}, "macos": {}}
	for _, c := range hwPool("windows") {
		in["windows"][c.sig()] = true
	}
	for _, c := range hwPool("macos") {
		in["macos"][c.sig()] = true
	}
	counts := map[string]int{}
	for _, p := range profiles {
		if s := fpHWSignature(p.Fingerprint); s != "" {
			counts[s]++
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		n := counts[k]
		st.Collisions += n * (n - 1) / 2
		if in["windows"][k] {
			st.UsedWindows++
		}
		if in["macos"][k] {
			st.UsedMacos++
		}
	}
	return st
}

// hwPoolEnabled: Settings.HWPoolOff turns the pool off (old device library).
var hwPoolEnabled = func() bool { return true }

// splitHWVer: "11:19.0.0" -> ("11", "19.0.0"); anything else -> (v, "").
func splitHWVer(v string) (string, string) {
	if a, b, ok := strings.Cut(v, ":"); ok {
		return a, b
	}
	return v, ""
}
