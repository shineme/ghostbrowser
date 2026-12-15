package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"
)

// GB_REMOTE_DEMO=1: serve the remote page on :25399 (password demo-123) with
// two live headless windows for screenshots, for 70 s.
func TestRemoteDemo(t *testing.T) {
	if os.Getenv("GB_REMOTE_DEMO") == "" {
		t.Skip("demo only")
	}
	s := testStore(t)
	s.Settings.RemoteOn, s.Settings.RemotePort, s.Settings.RemotePass, s.Settings.RemoteScope = true, 25399, "demo-123", "local"
	remote.restart(s)
	for i, u := range []string{"https://example.com", "data:text/html,<body style='font:32px sans-serif;background:%23101826;color:white;padding:40px'><h1>Seller dashboard</h1><input placeholder=search style='font-size:24px'>"} {
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		cmd := exec.Command("/usr/bin/chromium", "--headless=new", "--no-sandbox", fmt.Sprintf("--remote-debugging-port=%d", port), "--user-data-dir="+t.TempDir(), "--window-size=1280,800", u)
		_ = cmd.Start()
		defer cmd.Process.Kill()
		ws, err := waitDebugger(port, 15*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("demo%d", i)
		s.PutProfile(Profile{ID: id, Name: []string{"TK-美区-01", "Amazon-Seller-EU"}[i], Group: "广告投放", Fingerprint: Fingerprint{OS: "windows"}})
		runReg.add(id, &RunState{ProfileID: id, DebugPort: port, WSURL: ws, Started: time.Now().Unix() + int64(i)}, nil)
	}
	time.Sleep(70 * time.Second)
}
