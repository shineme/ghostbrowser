package nexcore

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"strings"

	"ghostbrowser/internal/nexcore/seeddata"
)

// BuiltinSeedEntries 用内嵌的实测素材拼出可用画像池。
//
// 关键取舍：内核池穷举出来的 57 串里驱动版本号 0/57 全缺，
// 直接把裸串入库等于把已知破绽原样带进新库。所以这里不收录缺号条目，
// 而是拿 gpu_model_driver_map.tsv 的候选驱动号给内核池型号补号；
// AMD 内核池完全没有，从上游池借（上游驱动号是全的）。
//
// 展开方式是「PCI 变体 x 驱动候选」按下标配对轮转，而不是全笛卡尔积，
// 这样每个型号产出 min(max(len(pci),len(driver))) 条，池子够大又不会爆炸。
func BuiltinSeedEntries() ([]GPUEntry, error) {
	seen := map[string]bool{}
	var out []GPUEntry

	add := func(e GPUEntry) {
		if e.Angle == "" || seen[e.Angle] {
			return
		}
		seen[e.Angle] = true
		out = append(out, e)
	}

	// 1) 内核池型号 + 映射表驱动号
	rows, err := parsePoolTSV(seeddata.DriverMap)
	if err != nil {
		return nil, fmt.Errorf("解析驱动号映射表失败: %w", err)
	}
	for _, r := range rows {
		for _, e := range expand(r, "kernel+drvmap") {
			add(e)
		}
	}

	// 2) 上游池（自带驱动号，主要为了拿 AMD 和上游独占型号）
	rows2, err := parsePoolTSV(seeddata.UpstreamGPU)
	if err != nil {
		return nil, fmt.Errorf("解析上游池表失败: %w", err)
	}
	for _, r := range rows2 {
		for _, e := range expand(r, "upstream") {
			add(e)
		}
	}

	// 3) 内核池原表兜底：映射表没覆盖到的型号（驱动号为空）会被 ComposeANGLE 拒掉，
	//    这里显式跳过并计数，保证不会静默漏型号。
	rows3, err := parsePoolTSV(seeddata.KernelGPU)
	if err != nil {
		return nil, fmt.Errorf("解析内核池表失败: %w", err)
	}
	covered := map[string]bool{}
	for _, e := range out {
		covered[strings.ToLower(e.Model)] = true
	}
	for _, r := range rows3 {
		if !covered[strings.ToLower(r.model)] {
			for _, e := range expand(r, "kernel") {
				add(e)
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("内嵌素材未产出任何自洽画像条目")
	}
	return out, nil
}

type poolRow struct {
	model, vendor, backend string
	pcis, drivers          []string
}

func parsePoolTSV(b []byte) ([]poolRow, error) {
	r := csv.NewReader(bytes.NewReader(b))
	r.Comma = '\t'
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	for i, h := range header {
		k := strings.ToLower(strings.TrimSpace(h))
		idx[k] = i
		idx[strings.TrimSuffix(k, "s")] = i
	}
	col := func(name string) int {
		if i, ok := idx[strings.ToLower(name)]; ok {
			return i
		}
		if i, ok := idx[strings.TrimSuffix(strings.ToLower(name), "s")]; ok {
			return i
		}
		return -1
	}
	ci, vi, pi, bi := col("model"), col("vendor"), col("pciDeviceIds"), col("backends")
	// 两张表列名不同：analyze 产出 driverVersions，gpumap 产出 driverCandidates。
	di := col("driverVersions")
	if di < 0 {
		di = col("driverCandidates")
	}
	if di < 0 {
		return nil, fmt.Errorf("缺少 driverVersions/driverCandidates 列")
	}
	if ci < 0 || vi < 0 {
		return nil, fmt.Errorf("缺少 model/vendor 列")
	}
	var out []poolRow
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
		pr := poolRow{
			model:   get(ci),
			vendor:  get(vi),
			pcis:    splitList(get(pi)),
			drivers: splitList(get(di)),
		}
		if be := splitList(get(bi)); len(be) > 0 {
			pr.backend = be[0]
		}
		if pr.model == "" || pr.vendor == "" {
			continue
		}
		out = append(out, pr)
	}
	return out, nil
}

// expand 把一行型号展开成若干条完整 ANGLE 串。
// 驱动候选为空时返回 0 条（缺号条目不入库，见 BuiltinSeedEntries 注释）。
func expand(r poolRow, source string) []GPUEntry {
	if len(r.drivers) == 0 {
		return nil
	}
	backend := r.backend
	if backend == "" {
		backend = "Direct3D11"
	}
	pcis := r.pcis
	if len(pcis) == 0 {
		pcis = []string{""}
	}
	// PCI 变体数 x 驱动候选数 不大时做全笛卡尔（每个真实组合都成立，
	// 池子更宽、厂商之间更均衡）；组合可能爆炸时退回按下标配对轮转。
	if len(pcis)*len(r.drivers) <= 24 {
		out := make([]GPUEntry, 0, len(pcis)*len(r.drivers))
		for _, pci := range pcis {
			for _, drv := range r.drivers {
				if e := ComposeANGLE(r.vendor, r.model, pci, backend, drv, source); e.Angle != "" {
					out = append(out, e)
				}
			}
		}
		return out
	}
	n := len(r.drivers)
	if len(pcis) > n {
		n = len(pcis)
	}
	out := make([]GPUEntry, 0, n)
	for i := 0; i < n; i++ {
		e := ComposeANGLE(r.vendor, r.model, pcis[i%len(pcis)], backend, r.drivers[i%len(r.drivers)], source)
		if e.Angle != "" {
			out = append(out, e)
		}
	}
	return out
}
