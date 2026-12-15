package main

import (
	"fmt"
	"strings"
	"time"
)

// 启动前检查: a fast, offline subset of the environment self-check shown in the
// profile drawer before launch (no exit-IP probe, no clock query), plus the
// hardware-pool uniqueness and screen sanity items.

func checkScreen(fp Fingerprint) EnvItem {
	it := EnvItem{Key: "screen", Label: "屏幕", Actual: fmt.Sprintf("%d×%d @%g", fp.ScreenWidth, fp.ScreenHeight, fp.PixelRatio)}
	desktop := fp.DeviceType == "" || fp.DeviceType == "desktop" || fp.DeviceType == "laptop"
	switch {
	case fp.ScreenWidth == 0 || fp.ScreenHeight == 0:
		it.Status, it.Detail = "warn", "未设置屏幕尺寸，网站会看到本机真实屏幕"
	case desktop && (fp.ScreenWidth < 1024 || fp.ScreenHeight < 600):
		it.Status, it.Detail = "warn", "桌面设备的屏幕偏小，不像真实电脑"
	case fp.OS == "macos" && fp.PixelRatio < 2 && fp.DeviceType == "laptop":
		it.Status, it.Detail = "warn", "MacBook 的屏幕缩放通常是 2 倍"
	case fp.PixelRatio <= 0:
		it.Status, it.Detail = "warn", "缺少设备像素比"
	default:
		it.Status, it.Detail = "pass", "尺寸与设备类型相符"
	}
	it.Expected = "与设备类型相符"
	return it
}

func checkWebGLSet(fp Fingerprint) EnvItem {
	it := EnvItem{Key: "webgl", Label: "WebGL 显卡", Actual: gpuShort(fp.WebGLRenderer), Expected: "已设置，且与系统相符"}
	r := strings.ToLower(fp.WebGLRenderer)
	switch {
	case fp.WebGLRenderer == "":
		it.Status, it.Detail = "warn", "未设置显卡，网站会看到本机真实显卡"
	case fp.OS == "windows" && (strings.Contains(r, "metal") || strings.Contains(r, "apple m")):
		it.Status, it.Detail = "fail", "Windows 环境用了 Apple 显卡"
	case fp.OS == "macos" && (strings.Contains(r, "direct3d") || strings.Contains(r, "d3d11")):
		it.Status, it.Detail = "fail", "macOS 环境用了 Direct3D 显卡"
	default:
		it.Status, it.Detail = "pass", fp.WebGLVendor
	}
	return it
}

func checkHWUnique(fp Fingerprint, shared int) EnvItem {
	it := EnvItem{Key: "hwunique", Label: "硬件组合唯一性", Expected: "不与其他环境重复"}
	switch {
	case fpHWSignature(fp) == "":
		it.Status, it.Actual, it.Detail = "pass", "—", "移动/自定义设备不参与硬件池"
	case shared == 0:
		it.Status, it.Actual, it.Detail = "pass", "唯一", "显卡、系统版本、核数、内存、屏幕的组合没有其他环境在用"
	default:
		it.Status, it.Actual = "warn", fmt.Sprintf("与 %d 个环境相同", shared)
		it.Detail = "同一组硬件参数出现在多个环境里，平台可能据此关联；可在编辑里「换一台设备」"
	}
	return it
}

func checkProxyBound(p Profile, px *Proxy) EnvItem {
	it := EnvItem{Key: "proxy", Label: "代理", Expected: "已绑定可用代理"}
	switch {
	case px == nil:
		it.Status, it.Actual, it.Detail = "warn", "未绑定", "未绑定代理，出口 IP 与本机一致"
	case px.Status == "fail":
		it.Status, it.Actual, it.Detail = "fail", px.Name, "上次检测不可用："+px.Error
	case px.Status == "ok":
		it.Status, it.Actual = "pass", px.Name
		it.Detail = strings.TrimSpace(fmt.Sprintf("%s %s %s · %dms", px.IP, px.Country, px.City, px.Latency))
	default:
		it.Status, it.Actual, it.Detail = "warn", px.Name, "还没有检测过这个代理"
	}
	return it
}

// PreflightProfile runs the offline pre-launch checklist for one environment.
func (a *App) PreflightProfile(id string) (EnvReport, error) {
	p, ok := a.store.GetProfile(id)
	if !ok {
		return EnvReport{}, fmt.Errorf("环境不存在")
	}
	fp := p.Fingerprint
	px := profileProxy(a.store, p)
	r := EnvReport{ProfileID: p.ID, ProfileName: p.Name, Kernel: "custom", CheckedAt: time.Now().Unix()}
	switch {
	case p.useFirefox():
		r.Kernel = "firefox"
	case p.useNex():
		r.Kernel = "nexcore"
	case p.useChromium():
		r.Kernel = "chromium"
	}
	shared := 0
	if sig := fpHWSignature(fp); sig != "" {
		for _, o := range a.store.ListProfiles() {
			if o.ID != p.ID && fpHWSignature(o.Fingerprint) == sig {
				shared++
			}
		}
	}
	r.Items = []EnvItem{checkUA(fp), checkScreen(fp), checkWebGLSet(fp), checkHWUnique(fp, shared), checkProxyBound(*p, px), checkWebRTC(fp, px != nil), checkFonts(fp)}
	if r.Kernel == "firefox" {
		r.Items = r.Items[:5]
	}
	for _, it := range r.Items {
		switch it.Status {
		case "pass":
			r.Pass++
		case "warn":
			r.Warn++
		case "fail":
			r.Fail++
		}
	}
	return r, nil
}
