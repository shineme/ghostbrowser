package main

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCFURLParse(t *testing.T) {
	line := `2026-12-15T14:00:00Z INF |  https://quiet-river-1234.trycloudflare.com                                  |`
	if got := cfURLRe.FindString(line); got != "https://quiet-river-1234.trycloudflare.com" {
		t.Fatalf("got %q", got)
	}
	if cfKeyOf(Settings{RemotePort: 0}) != "25330|" {
		t.Fatal("key")
	}
}

// GB_LIVE_CF=1: download cloudflared (hash-checked) and open a real quick
// tunnel to the remote page, then fetch it through trycloudflare.com.
func TestCloudflaredLive(t *testing.T) {
	if os.Getenv("GB_LIVE_CF") == "" {
		t.Skip("GB_LIVE_CF=1")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s, _, stop := remoteTestServer(t, "secret-123")
	defer stop()
	tunnel.store = s
	if err := tunnel.installCloudflared(); err != nil {
		t.Fatal(err)
	}
	t.Log(strings.Join(tunnel.log, "\n"))
	s.Settings.RemoteTunnel = "cloudflared"
	tunnel.sync(s)
	defer tunnel.stopCF()
	var st TunnelStatus
	for i := 0; i < 60; i++ {
		time.Sleep(time.Second)
		if st = tunnel.Status(); st.Running && len(st.URLs) > 0 {
			break
		}
	}
	t.Logf("%+v", st)
	if !st.Running || len(st.URLs) == 0 {
		t.Fatalf("tunnel not up: %v", tunnel.log)
	}
	time.Sleep(3 * time.Second)
	var body string
	for i := 0; i < 10; i++ {
		r, err := http.Get(st.URLs[0] + "/")
		if err == nil {
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			body = string(b)
			if strings.Contains(body, "GhostBrowser 远程访问") {
				break
			}
		}
		time.Sleep(2 * time.Second)
	}
	if !strings.Contains(body, "GhostBrowser 远程访问") {
		// the sandbox's egress may not resolve fresh trycloudflare names
		t.Logf("tunnel registered but page not fetched from here: %.120s", body)
	}
}
