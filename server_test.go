package main

import (
	"os"
	"testing"
)

func TestServerSettings(t *testing.T) {
	o, err := parseServerArgs([]string{"--server", "--password", "secret-1", "--port", "26000", "--cf-token", "cloudflared.exe service install eyJhIjoiMTIzNDU2Nzg5MCIsInQiOiJhYmNkZWYiLCJzIjoiWFlaIn0abcdefgh", "--cf-host", "https://ghost.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := serverSettings(Settings{}, o)
	if err != nil {
		t.Fatal(err)
	}
	if !st.RemoteOn || st.RemotePort != 26000 || st.RemotePass != "secret-1" || st.RemoteTunnel != "cloudflared" || st.RemoteScope != "local" || st.RemoteCFHost != "ghost.example.com" || st.RemoteCFToken[:3] != "eyJ" {
		t.Fatalf("got %+v", st)
	}
	// no tunnel: reachable from anywhere; first run needs a password
	o2, _ := parseServerArgs([]string{"--server"})
	if _, err := serverSettings(Settings{}, o2); err == nil {
		t.Fatal("want password error")
	}
	st2, err := serverSettings(Settings{RemotePass: "kept-pass"}, o2)
	if err != nil || st2.RemoteScope != "any" || st2.RemotePass != "kept-pass" {
		t.Fatalf("got %+v %v", st2, err)
	}
	if _, err := parseServerArgs([]string{"--server", "--password", "123"}); err == nil {
		t.Fatal("short password accepted")
	}
	if _, err := parseServerArgs([]string{"--server", "--scope", "world"}); err == nil {
		t.Fatal("bad scope accepted")
	}
}

func TestServerFlags(t *testing.T) {
	if len(serverFlags()) != 0 {
		t.Fatal("desktop mode must add nothing")
	}
	headless = true
	defer func() { headless = false }()
	old := os.Getenv("DISPLAY")
	defer os.Setenv("DISPLAY", old)
	os.Setenv("DISPLAY", "")
	has := func(f string) bool {
		for _, x := range serverFlags() {
			if x == f {
				return true
			}
		}
		return false
	}
	if !has("--headless=new") {
		t.Fatal("no display: want --headless=new")
	}
	os.Setenv("DISPLAY", ":99")
	if has("--headless=new") {
		t.Fatal("Xvfb display: must run headed")
	}
}
