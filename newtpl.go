package main

import (
	"math/rand"
	"strings"
	"time"
)

// NewProfileTemplate is the global 新建环境模板: one place to set how new
// environments are made, used by quick create, bulk create, table import and
// the MCP create tool. A batch picked with system "按模板" (os "tpl") rolls
// the system per environment from OSMode, and every environment then takes
// the fixed anti-association recipe below.
type NewProfileTemplate struct {
	// OSMode: "" / windows = Windows, macos, mixed = Windows or macOS by share (76/24).
	OSMode     string   `json:"osMode,omitempty"`
	DeviceType string   `json:"deviceType,omitempty"` // "" = desktop | laptop | any
	Kernel     string   `json:"kernel,omitempty"`     // "" = default | chromium | nexcore | firefox
	WebRTC     string   `json:"webrtc,omitempty"`     // "" = proxy | disabled | real
	NoNoise    bool     `json:"noNoise,omitempty"`    // turn Canvas / Audio / WebGL / ClientRects noise off
	BlockImgs  bool     `json:"blockImages,omitempty"`
	StartURLs  []string `json:"startUrls,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Group      string   `json:"group,omitempty"` // used when the caller names none
}

var tplRand = rand.New(rand.NewSource(time.Now().UnixNano()))

// tplOS resolves the system and device type a template-driven create uses.
func (t NewProfileTemplate) tplOS() (devType, osName string) {
	devType = t.DeviceType
	switch devType {
	case "laptop", "desktop":
	case "any":
		devType = "desktop"
		if tplRand.Intn(100) < 45 {
			devType = "laptop"
		}
	default:
		devType = "desktop"
	}
	switch t.OSMode {
	case "macos":
		osName = "macos"
	case "mixed":
		osName = "windows"
		if tplRand.Intn(100) < 24 {
			osName = "macos"
		}
	default:
		osName = "windows"
	}
	if osName == "macos" && devType == "desktop" && t.DeviceType == "" {
		devType = "laptop" // most Macs in the wild are MacBooks
	}
	return
}

// applyTemplate writes the fixed recipe onto a new profile.
func applyTemplate(p *Profile, t NewProfileTemplate) {
	fp := &p.Fingerprint
	switch t.WebRTC {
	case "disabled", "real", "proxy":
		fp.WebRTC = t.WebRTC
	}
	if t.NoNoise {
		fp.CanvasNoise, fp.AudioNoise, fp.WebGLNoise, fp.ClientRectNoise = false, false, false, false
		fp.CanvasMode, fp.AudioMode, fp.WebGLImageMode, fp.ClientRectsMode = "real", "real", "real", "real"
	}
	if t.BlockImgs {
		fp.BlockImages = true
	}
	if len(p.StartURLs) == 0 && len(t.StartURLs) > 0 {
		p.StartURLs = append([]string{}, t.StartURLs...)
	}
	for _, tag := range t.Tags {
		if tag = strings.TrimSpace(tag); tag != "" && !containsStr(p.Tags, tag) {
			p.Tags = append(p.Tags, tag)
		}
	}
	if p.Group == "" {
		p.Group = t.Group
	}
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// HWPoolStats reports the hardware pool size and how much of it is in use.
func (a *App) HWPoolStats() HWPoolStats { return hwPoolStats(a.store.ListProfiles()) }
