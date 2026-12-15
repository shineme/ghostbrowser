package main

import (
	"os"
	"testing"
	"time"
)

// GB_BRIDGE_DEMO=1: serve the 管理后台 on :25398 (password demo-123) for 90 s.
func TestRemoteBridgeDemo(t *testing.T) {
	if os.Getenv("GB_BRIDGE_DEMO") == "" {
		t.Skip("GB_BRIDGE_DEMO=1")
	}
	s := testStore(t)
	remoteApp = &App{store: s}
	remoteApp.CreateProfiles("店铺", "windows", 4, "", "电商")
	remoteApp.CreateProfiles("社媒", "macos", 2, "", "社媒")
	s.Settings.RemoteOn, s.Settings.RemotePort, s.Settings.RemotePass, s.Settings.RemoteScope = true, 25398, "demo-123", "local"
	remote.restart(s)
	d := 90 * time.Second
	if v, _ := time.ParseDuration(os.Getenv("GB_BRIDGE_DEMO_FOR")); v > 0 {
		d = v
	}
	time.Sleep(d)
}
