package nexcore

import (
	"bufio"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// 画像池种子来源（全部来自上一轮实测产出的 TSV，不是拍脑袋编的）：
//
//	kernel_gpu_table.tsv     内核 seed 池穷举结果：45 型号 / 57 完整串，PCI id 全对，
//	                         但驱动版本号 0/57 全缺 —— 这是它唯一的破绽。
//	gpu_model_driver_map.tsv 用上游真实驱动号 + 发售年代双重约束合成出来的
//	                         型号 -> 候选驱动号映射，专门用来补上面那个洞。
//	upstream_gpu_table.tsv   上游 2000 次穷举结果：43 串 / 12 型号，驱动号全有，
//	                         而且提供内核池完全缺失的 AMD。
//
// 策略：以内核池为底座（型号多、PCI 变体真、含 2024-2025 新卡），
// 用驱动映射补号，AMD 从上游借。不自洽的条目（FL9 配旗舰、Vulkan+Linux 驱动号）
// 由 angle.Coherent() 在入库前拒掉。

// ImportPoolTSV 读取 cmd/analyze 产出的池子统计表。
// 列：model vendor pciDeviceId(s) backends driverVersions fl9Share sampleShare samples
// 会做笛卡尔展开（型号 x PCI 变体 x 后端 x 驱动号），产出真实完整 ANGLE 串。
func ImportPoolTSV(path, source string) ([]GPUEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma = '\t'
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	for i, h := range header {
		idx[strings.TrimSpace(h)] = i
	}
	col := func(name string) int {
		if i, ok := idx[name]; ok {
			return i
		}
		for k, i := range idx { // 兼容单/复数列名
			if strings.TrimSuffix(k, "s") == strings.TrimSuffix(name, "s") {
				return i
			}
		}
		return -1
	}
	ci, vi, pi, bi, di := col("model"), col("vendor"), col("pciDeviceIds"), col("backends"), col("driverVersions")
	if ci < 0 || vi < 0 {
		return nil, fmt.Errorf("%s: 缺少 model/vendor 列", path)
	}
	var out []GPUEntry
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, err
		}
		get := func(i int) string {
			if i >= 0 && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		model, vendor := get(ci), get(vi)
		if model == "" || vendor == "" {
			continue
		}
		pcis := splitList(get(pi))
		if len(pcis) == 0 {
			pcis = []string{""}
		}
		backends := splitList(get(bi))
		if len(backends) == 0 {
			backends = []string{"Direct3D11"}
		}
		drivers := splitList(get(di))
		if len(drivers) == 0 {
			drivers = []string{""}
		}
		for _, pci := range pcis {
			for _, be := range backends {
				for _, drv := range drivers {
					e := ComposeANGLE(vendor, model, pci, be, drv, source)
					if e.Angle == "" {
						continue
					}
					out = append(out, e)
				}
			}
		}
	}
	return out, nil
}

// ImportDriverMapTSV 读取 cmd/gpumap 产出的型号->驱动候选表。
// 列：model vendor pciDeviceIds backend driverCandidates driverSource kernelSamples
func ImportDriverMapTSV(path string) (map[string][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	_ = line
	m := map[string][]string{}
	csvr := csv.NewReader(r)
	csvr.Comma = '\t'
	csvr.FieldsPerRecord = -1
	for {
		rec, err := csvr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return m, err
		}
		if len(rec) < 5 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(rec[0]))
		cands := strings.FieldsFunc(rec[4], func(r rune) bool { return r == ',' || r == '|' })
		var clean []string
		for _, c := range cands {
			if c = strings.TrimSpace(c); c != "" {
				clean = append(clean, c)
			}
		}
		if len(clean) > 0 {
			m[key] = clean
		}
	}
	return m, nil
}

// ComposeANGLE 拼出完整 ANGLE 串，并用自洽性判定过滤。
// 不合法（无法解析 / FL9 / 缺 PCI / 驱动号厂商串味）时返回零值。
//
// 实测目标形态（驱动段前缀跟后端走，不能直接写裸版本号）：
//
//	ANGLE (NVIDIA, NVIDIA GeForce RTX 4090 (0x00002684) Direct3D11 vs_5_0 ps_5_0, D3D11-32.0.15.8180)
//	ANGLE (Intel, Intel(R) Iris(R) Xe Graphics (0x00009A49) Direct3D11 vs_5_0 ps_5_0, D3D11-32.0.101.6460)
//	ANGLE (AMD, AMD Radeon RX 7800 XT (0x00007470) Direct3D11 vs_5_0 ps_5_0, D3D11-31.0.14057.5006)
//	ANGLE (NVIDIA, NVIDIA Quadro P1000 Direct3D9Ex vs_3_0 ps_3_0, nvldumdx.dll-23.21.13.9077)
func ComposeANGLE(vendor, model, pci, backend, driver, source string) GPUEntry {
	if vendor == "" || model == "" {
		return GPUEntry{}
	}
	if backend == "" {
		backend = "Direct3D11"
	}
	fl := featureLevelFor(backend, model)
	pciPart := ""
	if pci != "" {
		pciPart = " (" + pci + ")"
	}
	drvPart := strings.TrimSpace(driver)
	if drvPart == "" {
		// 缺驱动号是内核池的原始缺陷。这里不伪造 —— 直接标记为不可用，
		// 让调用方去查驱动映射表；否则等于把已知破绽原样带进新库。
		return GPUEntry{}
	}
	angle := fmt.Sprintf("ANGLE (%s, %s%s %s %s, %s)", vendor, model, pciPart, backend, fl,
		driverSegment(backend, vendor, drvPart))
	a := ParseANGLEString(angle)
	if ok, _ := a.Coherent(); !ok {
		return GPUEntry{}
	}
	// 年代交叉约束：驱动号不能早于硬件发售年份。
	// 上游 cmd/gpumap 的 vendor-era 兜底会把 2018 年的 23.21.13.9077 配给
	// 2020 年的 RTX 3080，这类组合在真实世界里不存在，必须在入库前拒掉。
	year := releaseYearFromModel(model)
	if year == 0 {
		year = AngleReleaseYear(a)
	}
	if dy := driverReleaseYear(a.DriverFamily(), a.DriverVer); dy > 0 && year > 0 && dy < year {
		return GPUEntry{}
	}
	if e := releaseYearFromModel(model); e != 0 {
		return GPUEntry{Vendor: vendor, Model: model, PCIID: pci, Backend: backend, FL: fl,
			DriverVer: drvPart, Angle: angle, ReleaseY: e, Source: source}
	}
	return GPUEntry{
		Vendor: vendor, Model: model, PCIID: pci, Backend: backend, FL: fl,
		DriverVer: drvPart, Angle: angle,
		ReleaseY: year, Source: source,
	}
}

// driverReleaseYear 给出驱动版本号大致对应的年份。0 表示不确定，不施加约束。
// 依据实测样本里出现过的真实号段：
//
//	NVIDIA 23.21.x=2018  31.0.15.x=2022  32.0.15.x=2023  5xx.xx=Linux 分支
//	Intel  27.20.100.x=2019  31.0.101.x=2022  32.0.101.x=2023
//	AMD    30.0.13xxx=2021  31.0.14xxx/22xxx=2022-23  32.0.11xxx/21xxx=2022-23
func driverReleaseYear(family, ver string) int {
	if ver == "" {
		return 0
	}
	p := strings.Split(ver, ".")
	if len(p) < 2 {
		return 0
	}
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
	major, minor := num(0), num(1)
	switch family {
	case "nvidia":
		switch {
		case major >= 500:
			return 2023
		case major == 32:
			return 2023
		case major == 31:
			return 2022
		case major == 30:
			return 2021
		case major == 27:
			return 2020
		case major == 23:
			return 2018
		case major == 400 || major == 450:
			return 2021
		}
	case "intel":
		switch {
		case major >= 32:
			return 2023
		case major == 31:
			return 2022
		case major == 30:
			return 2021
		case major == 27:
			return 2019
		}
	case "amd":
		third := num(2)
		switch {
		case major >= 32:
			return 2023
		case major == 31:
			if third >= 21000 {
				return 2023
			}
			return 2022
		case major == 30:
			return 2021
		case major == 27:
			return 2019
		case major == 26:
			return 2018
		}
	case "linux":
		if major >= 500 {
			return 2023
		}
		return 2021
	}
	_ = minor
	return 0
}

// driverSegment 按真实惯例给驱动号加前缀。
// D3D11 / D3D11on12 一律 `D3D11-<版本>`；D3D9Ex 用厂商 DLL 名。
func driverSegment(backend, vendor, ver string) string {
	if strings.Contains(ver, "-") {
		return ver // 素材里已经带前缀
	}
	switch backend {
	case "Direct3D9Ex":
		switch {
		case strings.Contains(vendor, "NVIDIA"):
			return "nvldumdx.dll-" + ver
		case strings.Contains(vendor, "AMD"):
			return "aticfx32.dll-" + ver
		}
		return "D3D9-" + ver
	default:
		return "D3D11-" + ver
	}
}

// releaseYearFromModel 从型号名直接判断硬件年代，比从驱动号反推准得多。
// 返回 0 表示不确定，交给驱动号启发式兜底。
// releaseYearFromModel 从型号名判断硬件大致年代。0 表示不确定（不施加年代约束）。
//
// 必须按「系列 + SKU 号段」解析，不能用关键词子串表：型号名互相包含，
// RTX 3050 既含 "rtx 30" 又含 "rtx 3050"，而 30 系内部 3080=2020 / 3060=2021 /
// 3050=2022 跨三年。实测纯子串表把三者全判成同一年，导致驱动年代约束失效。
func releaseYearFromModel(model string) int {
	m := strings.ToLower(model)
	for _, mt := range modelNumRe.FindAllStringSubmatch(m, -1) {
		n := 0
		for _, ch := range mt[2] {
			n = n*10 + int(ch-'0')
		}
		if y := yearFromSeries(mt[1], n); y > 0 {
			return y
		}
	}
	// 无可解析数字的系列名
	switch {
	case strings.Contains(m, "arc 130t"), strings.Contains(m, "arc 140t"), strings.Contains(m, "130t gpu"), strings.Contains(m, "140t gpu"):
		return 2025
	case strings.Contains(m, "rtx a"), strings.Contains(m, "rtx 6000 ada"):
		return 2021
	case strings.Contains(m, "arc graphics"), strings.Contains(m, "iris xe max"):
		return 2022
	case strings.Contains(m, "iris xe"), strings.Contains(m, "iriser xe"):
		return 2021
	case strings.Contains(m, "iris plus"), strings.Contains(m, "iriser plus"):
		return 2020
	case strings.Contains(m, "vega"):
		return 2017
	case strings.Contains(m, "arc a3"), strings.Contains(m, "arc a5"), strings.Contains(m, "arc a7"):
		return 2022
	}
	return 0
}

// modelNumRe 抓「字母系列 + 3~4 位数字」，例如 rtx 3080 / a770 / graphics 630 / p1000。
var modelNumRe = regexp.MustCompile(`([a-z]+)[- ]?(\d{3,4})`)

// yearFromSeries 把系列名 + SKU 映射到发售年份。0 表示不认识。
func yearFromSeries(fam string, n int) int {
	switch fam {
	case "rtx":
		switch {
		case n >= 5000:
			return 2024 // RTX 50 系；RTX 5000 Ada 略早一年，不影响年代下界判定
		case n >= 4000:
			return 2022
		case n >= 3050 && n <= 3059:
			return 2022 // 3050 是 30 系里最晚的入门卡
		case n >= 3060 && n <= 3069:
			return 2021
		case n >= 3000:
			return 2020
		case n >= 2050 && n <= 2059:
			return 2022 // RTX 2050 实际是 2022 年的入门卡，不属 20 系首发
		case n >= 2000:
			return 2018
		case n >= 100 && n < 1000: // RTX A2000/A4000/A5000
			return 2021
		}
	case "gtx":
		switch {
		case n >= 1600:
			return 2019
		case n >= 1000:
			return 2016
		case n >= 650:
			return 2014
		}
	case "rx":
		switch {
		case n >= 9000:
			return 2024
		case n >= 7000:
			return 2022
		case n >= 6000:
			return 2020
		case n >= 5000:
			return 2017
		case n >= 400 && n < 600:
			return 2016
		}
	case "a": // Intel Arc A310..A770
		if n >= 300 && n < 800 {
			return 2022
		}
	case "graphics": // Intel UHD/HD Graphics NNN
		switch {
		case n >= 700 && n < 800:
			return 2021
		case n >= 600 && n < 700:
			return 2017
		case n >= 500 && n < 600:
			return 2015
		case n >= 400 && n < 500:
			return 2014
		case n >= 4000:
			return 2013
		}
	case "p": // NVIDIA Quadro P 系
		if n >= 300 && n < 3000 {
			return 2017
		}
	case "t": // NVIDIA T400/T600/T1000
		if n >= 100 && n < 3000 {
			return 2019
		}
	case "ultra": // Intel Core Ultra 集显（Arc B 世）
		if n >= 100 {
			return 2024
		}
	}
	return 0
}

// featureLevelFor 给出该后端/型号应有的 shader model。
// 实测上游 13.6% 的条目声明 vs_3_0 ps_3_0（FL 9_1，2009 手机级）却配旗舰卡，
// 这是它 20.8% 不自洽的主要来源。自建池一律按硬件年代给正确的 FL，
// 不再产生这类矛盾。
func featureLevelFor(backend, model string) string {
	if backend == "Direct3D9Ex" {
		return "vs_3_0 ps_3_0"
	}
	low := strings.ToLower(model)
	switch {
	case strings.Contains(low, "hd graphics 4"), strings.Contains(low, "uhd graphics 6"),
		strings.Contains(low, "iris"), strings.Contains(low, "arc"),
		strings.Contains(low, "geforce gtx"), strings.Contains(low, "geforce rtx"),
		strings.Contains(low, "radeon rx"), strings.Contains(low, "quadro rtx"),
		strings.Contains(low, "tesla"):
		return "vs_5_0 ps_5_0"
	default:
		return "vs_5_0 ps_5_0"
	}
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '|' || r == ',' || r == ' ' })
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}


// GPUEntry is one complete ANGLE renderer string with its parsed parts.
type GPUEntry struct {
	Vendor    string `json:"vendor"`
	Model     string `json:"model"`
	PCIID     string `json:"pciId"`
	Backend   string `json:"backend"`
	FL        string `json:"fl"`
	DriverVer string `json:"driverVersion"`
	Angle     string `json:"angle"`
	ReleaseY  int    `json:"releaseYear"`
	Source    string `json:"source"`
}
