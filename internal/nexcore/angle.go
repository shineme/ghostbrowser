package nexcore

import (
	"regexp"
	"strconv"
	"strings"
)

// ANGLEInfo 是 ANGLE 渲染器串的结构化结果。
//
// 上游 /fingerprint_general 与内核自带池子里出现过的全部写法都被覆盖：
//
//	ANGLE (NVIDIA, NVIDIA GeForce RTX 4090 (0x00002684) Direct3D11 vs_5_0 ps_5_0, D3D11-32.0.15.8180)
//	ANGLE (NVIDIA, NVIDIA Quadro P1000 Direct3D9Ex vs_3_0 ps_3_0, nvldumdx.dll-23.21.13.9077)
//	ANGLE (NVIDIA, Vulkan 1.3.280 (NVIDIA GeForce RTX 4090 (0x00002684)), NVIDIA-560.35.03)
//	ANGLE (Apple, ANGLE Metal Renderer: Apple M3, Unspecified Version)
//
// Vulkan 那一行的括号是嵌套的，必须做括号配平，否则会把 renderApi 解析成 ")"。
type ANGLEInfo struct {
	Raw       string
	Vendor    string // ANGLE 第一字段：NVIDIA / Intel / AMD / Apple
	Model     string // 去掉 PCI id、后端、驱动后的可读型号名
	PCIID     string // 0x0000xxxx，可能缺失
	Backend   string // Direct3D11 / Direct3D9Ex / Direct3D11on12 / Vulkan / Metal
	FL        string // vs_5_0 ps_5_0 之类，可能为空
	Driver    string // 原始驱动段，如 D3D11-32.0.15.8180
	DriverVer string // 其中的版本号
	OK        bool
}

var (
	anglePCIRe     = regexp.MustCompile(`\((0x[0-9A-Fa-f]{8})\)`)
	angleFLRe      = regexp.MustCompile(`vs_\d+_\d+ ps_\d+_\d+`)
	angleBackendRe = regexp.MustCompile(`Direct3D\d+(?:Ex|on\d+)?|Vulkan|Metal|OpenGL`)
	angleDrvRe     = regexp.MustCompile(`([A-Za-z0-9_.]+)-((?:\d+\.){2,3}\d+)\)?$`)
	angleCutRe     = regexp.MustCompile(` ?(?:Direct3D\d|Vulkan |OpenGL|vs_\d|\(0x)`)
	angleMetalRe   = regexp.MustCompile(`ANGLE Metal Renderer: ([^,]+)`)
)

// ParseANGLEInfo 解析 ANGLE 渲染器串。无法识别时 OK=false，其余字段尽量填充。
func ParseANGLEInfo(raw string) ANGLEInfo {
	info := ANGLEInfo{Raw: strings.TrimSpace(raw)}
	s := info.Raw
	if !strings.HasPrefix(s, "ANGLE (") || !strings.HasSuffix(s, ")") {
		return info
	}
	inner := s[len("ANGLE (") : len(s)-1]
	i := strings.Index(inner, ", ")
	if i < 0 {
		return info
	}
	info.Vendor = inner[:i]
	rest := inner[i+2:]

	// Vulkan 形式：Vulkan 1.3.280 (<model> (<pci>)), <driver>
	if strings.HasPrefix(rest, "Vulkan") {
		info.Backend = "Vulkan"
		if open := strings.Index(rest, "("); open >= 0 {
			if close := matchParen(rest, open); close > open {
				body := rest[open+1 : close]
				// body 形如 "NVIDIA GeForce RTX 4090 (0x00002684)"，
				// 内层还有一层括号，必须把 PCI 段连同它前面的空格一起摘掉。
				if m := anglePCIRe.FindString(body); m != "" {
					info.PCIID = m[1 : len(m)-1]
					body = strings.ReplaceAll(body, " "+m, "")
				}
				info.Model = strings.TrimSpace(strings.TrimPrefix(body, "NVIDIA GeForce "))
			}
		}
		if c := strings.LastIndex(rest, ", "); c >= 0 {
			info.Driver = strings.TrimSpace(rest[c+2:])
			if m := angleDrvRe.FindStringSubmatch(info.Driver); m != nil {
				info.DriverVer = m[2]
			}
		}
		info.FL = angleFLRe.FindString(rest)
		info.OK = info.Model != ""
		return info
	}

	// Metal 形式
	if m := angleMetalRe.FindStringSubmatch(rest); m != nil {
		info.Model = strings.TrimSpace(m[1])
		info.Backend = "Metal"
		info.FL = angleFLRe.FindString(rest)
		info.Driver = rest
		info.OK = info.Model != ""
		return info
	}

	// D3D 形式：<model> [(<pci>)] <backend> [vs_x ps_y], <driver>
	info.PCIID = strings.Trim(anglePCIRe.FindString(rest), "()")
	info.Backend = angleBackendRe.FindString(rest)
	info.FL = angleFLRe.FindString(rest)
	if m := angleDrvRe.FindStringSubmatch(rest); m != nil {
		info.Driver = m[1] + "-" + m[2]
		info.DriverVer = m[2]
	}
	if loc := angleCutRe.FindStringIndex(rest); loc != nil {
		info.Model = strings.TrimSpace(rest[:loc[0]])
	} else {
		info.Model = strings.TrimSpace(rest)
	}
	info.Model = strings.TrimSpace(strings.TrimSuffix(info.Model, ","))
	info.OK = info.Model != ""
	return info
}

// matchParen 返回从 open 开始的 '(' 对应 ')' 的下标，找不到返回 -1。
func matchParen(s string, open int) int {
	depth := 0
	for j := open; j < len(s); j++ {
		switch s[j] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// FeatureLevel9 报告串是否声明 vs_3_0 ps_3_0（Feature Level 9_1，2009 年手机级）。
// 上游池子 13.6% 的条目这样，却配 RTX 4090 / RX 7900 XTX 这类 2022-23 旗舰。
func (a ANGLEInfo) FeatureLevel9() bool {
	return strings.HasPrefix(a.FL, "vs_3_0")
}

// DriverFamily 推断驱动家族，用于校验厂商与驱动号是否串味。
//
// 优先看驱动文件名前缀（这是强信号，不会误判）：
//
//	nvldumdx.dll-… / NVIDIA-…  -> nvidia（Vulkan 后端下是 Linux 驱动）
//	aticfx32.dll-…             -> amd
//	D3D11-…                    -> 无厂商信息，退回版本号启发式
//
// 版本号启发式：Intel=3x.0.101.x / 27.20.100.x、NVIDIA 新驱动=3x.0.15.x、
// NVIDIA 旧驱动=2x.21.x、AMD=3x.0.<5 位>.x、NVIDIA Linux=5xx.xx.xx。
func (a ANGLEInfo) DriverFamily() string {
	if a.DriverVer == "" {
		return ""
	}
	name := strings.ToLower(a.driverName())
	switch {
	case strings.Contains(name, "nvldumdx"), strings.EqualFold(name, "nvidia"):
		if a.Backend == "Vulkan" {
			return "linux"
		}
		return "nvidia"
	case strings.Contains(name, "aticfx"), strings.Contains(name, "atid"):
		return "amd"
	case strings.Contains(name, "nvoglv"), strings.Contains(name, "nvgpu"):
		return "nvidia"
	}
	p := strings.Split(a.DriverVer, ".")
	num := func(i int) int {
		if i >= len(p) {
			return -1
		}
		n, err := strconv.Atoi(p[i])
		if err != nil {
			return -1
		}
		return n
	}
	switch {
	case num(2) == 101 || num(0) == 27:
		return "intel"
	case num(2) == 15 || num(1) == 21:
		return "nvidia"
	case num(2) >= 10000:
		return "amd"
	case num(0) >= 400 && num(1) >= 0 && num(1) < 100:
		return "linux"
	default:
		return "unknown"
	}
}

// driverName 返回驱动段里版本号之前的文件名部分，例如
// "nvldumdx.dll-23.21.13.9077" -> "nvldumdx.dll"、"D3D11-32.0.15.8180" -> "D3D11"。
func (a ANGLEInfo) driverName() string {
	if a.Driver == "" {
		return ""
	}
	if i := strings.LastIndex(a.Driver, "-"); i > 0 {
		return a.Driver[:i]
	}
	return a.Driver
}

// ExpectedDriverFamily 返回该 ANGLE 厂商应有的驱动家族。
func (a ANGLEInfo) ExpectedDriverFamily() string {
	switch {
	case strings.Contains(a.Vendor, "NVIDIA"):
		return "nvidia"
	case strings.Contains(a.Vendor, "Intel"):
		return "intel"
	case strings.Contains(a.Vendor, "AMD"):
		return "amd"
	case strings.Contains(a.Vendor, "Apple"):
		return "metal"
	}
	return ""
}

// Coherent 判定一条画像内部是否自洽，用于建库时过滤。
// 已知上游池子的两类不自洽：FL 9_1 配桌面旗舰、Vulkan+Linux 驱动号出现在 Windows。
func (a ANGLEInfo) Coherent() (bool, string) {
	switch {
	case !a.OK:
		return false, "unparseable"
	case a.FeatureLevel9():
		return false, "feature_level_9_on_desktop_gpu"
	case a.PCIID == "" && a.Backend != "Metal":
		return false, "missing_pci_device_id"
	case a.Backend == "Vulkan":
		return false, "vulkan_backend_on_windows"
	}
	fam, exp := a.DriverFamily(), a.ExpectedDriverFamily()
	if fam != "" && exp != "" && fam != "unknown" && fam != exp {
		return false, "driver_vendor_mismatch"
	}
	return true, ""
}
