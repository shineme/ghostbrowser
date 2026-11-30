package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"ghostbrowser/internal/undetectable"
)

// GHOST_CHROME=/usr/bin/chromium go test -run TestNativeRetargetLive .
// The Undetectable kernel's overrider moves timezone and geolocation for open
// and new pages when the exit IP changes region.
func TestNativeRetargetLive(t *testing.T) {
	bin := os.Getenv("GHOST_CHROME")
	if bin == "" {
		t.Skip("set GHOST_CHROME to a Chromium binary")
	}
	port := freePort()
	cmd := exec.Command(bin, "--headless=new", "--no-sandbox", "--no-proxy-server", "--user-data-dir="+liveUserDataDir(t), fmt.Sprintf("--remote-debugging-port=%d", port), "about:blank")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	ws, err := waitDebugger(port, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &undetectable.Config{Override: &undetectable.Expected{UA: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36", Platform: "Win32", UADPlatform: "Windows"}}
	ov := undetectable.NewOverrider(cfg)
	stop, err := ov.Start(port)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	c, err := dialCDP(ws, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.c.Close()
	open := func() string {
		raw, _ := c.call("", "Target.createTarget", map[string]any{"url": "about:blank"})
		var ct struct{ TargetID string }
		_ = json.Unmarshal(raw, &ct)
		r, _ := c.call("", "Target.attachToTarget", map[string]any{"targetId": ct.TargetID, "flatten": true})
		var at struct{ SessionID string }
		_ = json.Unmarshal(r, &at)
		time.Sleep(500 * time.Millisecond)
		return at.SessionID
	}
	tz := func(sid string) string {
		r, _ := c.call(sid, "Runtime.evaluate", map[string]any{"expression": "Intl.DateTimeFormat().resolvedOptions().timeZone", "returnByValue": true})
		var ev struct{ Result struct{ Value string } }
		_ = json.Unmarshal(r, &ev)
		return ev.Result.Value
	}
	first := open()
	ne := &nativeExit{ov: ov, tz: "UTC", seed: 7}
	ne.retarget("Asia/Tokyo", 35.68, 139.69, true)
	time.Sleep(300 * time.Millisecond)
	if got := tz(first); got != "Asia/Tokyo" {
		t.Fatalf("open page timezone %q", got)
	}
	if got := tz(open()); got != "Asia/Tokyo" {
		t.Fatalf("new page timezone %q", got)
	}
	if ne.currentTZ() != "Asia/Tokyo" {
		t.Fatal("currentTZ not updated")
	}
}

func TestWriteChromiumPrefsNativeRTC(t *testing.T) {
	dir := t.TempDir()
	px := &Proxy{Type: "socks5", Host: "p.example", Port: 1080}
	read := func() map[string]any {
		b, _ := os.ReadFile(filepath.Join(dir, "Default", "Preferences"))
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m
	}
	if err := writeChromiumPrefs(dir, Fingerprint{WebRTC: "proxy", Languages: []string{"en-GB", "en"}}, px, true); err != nil {
		t.Fatal(err)
	}
	m := read()
	if rtc, _ := m["webrtc"].(map[string]any); rtc["ip_handling_policy"] != nil {
		t.Fatal("kernel-handled proxy WebRTC must not be forced:", rtc)
	}
	if pr, _ := m["profile"].(map[string]any); pr["cookie_controls_mode"] != float64(0) {
		t.Fatal("third-party cookies not allowed:", pr)
	}
	if err := writeChromiumPrefs(dir, Fingerprint{WebRTC: "disabled"}, px, true); err != nil {
		t.Fatal(err)
	}
	if rtc, _ := read()["webrtc"].(map[string]any); rtc["ip_handling_policy"] != "disable_non_proxied_udp" {
		t.Fatal("disabled WebRTC not enforced:", rtc)
	}
	// a user's own cookie choice survives the next launch
	m = read()
	m["profile"].(map[string]any)["cookie_controls_mode"] = 1
	b, _ := json.Marshal(m)
	_ = os.WriteFile(filepath.Join(dir, "Default", "Preferences"), b, 0o644)
	_ = writeChromiumPrefs(dir, Fingerprint{}, nil, true)
	if pr, _ := read()["profile"].(map[string]any); pr["cookie_controls_mode"] != float64(1) {
		t.Fatal("user cookie choice overwritten")
	}
}
