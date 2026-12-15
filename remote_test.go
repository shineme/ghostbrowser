package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRemoteScope(t *testing.T) {
	cases := []struct {
		scope, ip string
		ok        bool
	}{
		{"lan", "127.0.0.1", true}, {"lan", "192.168.1.9", true}, {"lan", "10.2.3.4", true},
		{"lan", "100.101.102.103", true}, {"lan", "8.8.8.8", false}, {"lan", "100.128.0.1", false},
		{"local", "127.0.0.1", true}, {"local", "192.168.1.9", false}, {"any", "8.8.8.8", true},
	}
	for _, c := range cases {
		if got := remoteAllowedPeer(c.scope, net.ParseIP(c.ip)); got != c.ok {
			t.Errorf("%s %s = %v", c.scope, c.ip, got)
		}
	}
	if remoteScope("") != "lan" || remoteScope("x") != "lan" || remoteScope("local") != "local" {
		t.Fatal("scope default")
	}
}

func remoteTestServer(t *testing.T, pass string) (*Store, string, func()) {
	t.Helper()
	s := testStore(t)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	s.Settings.RemoteOn, s.Settings.RemotePort, s.Settings.RemotePass, s.Settings.RemoteScope = true, port, pass, "local"
	remote.restart(s)
	st := remote.Status()
	if !st.Running {
		t.Fatalf("not running: %s", st.Error)
	}
	return s, fmt.Sprintf("http://127.0.0.1:%d", port), func() {
		s.Settings.RemoteOn = false
		remote.restart(s)
	}
}

func remoteLogin(t *testing.T, base, pass string) (*http.Client, int) {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	r, err := c.Post(base+"/api/login", "application/json", strings.NewReader(fmt.Sprintf(`{"password":%q}`, pass)))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return c, r.StatusCode
}

func TestRemoteLoginAndLockout(t *testing.T) {
	_, base, stop := remoteTestServer(t, "secret-123")
	defer stop()
	if r, _ := http.Get(base + "/api/list"); r.StatusCode != 401 {
		t.Fatalf("list without login: %d", r.StatusCode)
	}
	if r, _ := http.Get(base + "/"); r.StatusCode != 200 {
		t.Fatalf("page: %d", r.StatusCode)
	}
	c, code := remoteLogin(t, base, "secret-123")
	if code != 200 {
		t.Fatalf("login %d", code)
	}
	if r, _ := c.Get(base + "/api/list"); r.StatusCode != 200 {
		t.Fatalf("list after login: %d", r.StatusCode)
	}
	// cross-site request with the cookie is refused
	req, _ := http.NewRequest("GET", base+"/api/list", nil)
	req.Header.Set("Origin", "https://evil.example")
	if r, _ := c.Do(req); r.StatusCode != 403 {
		t.Fatalf("cross origin: %d", r.StatusCode)
	}
	// path traversal on downloads
	if r, _ := c.Get(base + "/api/download?id=x&name=..%2F..%2Fdata.json"); r.StatusCode != 400 {
		t.Fatalf("traversal: %d", r.StatusCode)
	}
	for i := 0; i < remoteMaxFails; i++ {
		if _, code := remoteLogin(t, base, "wrong"); code != 401 {
			t.Fatalf("wrong password %d: %d", i, code)
		}
	}
	if _, code := remoteLogin(t, base, "secret-123"); code != 429 {
		t.Fatalf("locked out expected, got %d", code)
	}
}

func TestRemoteRefusesShortPassword(t *testing.T) {
	s := testStore(t)
	s.Settings.RemoteOn, s.Settings.RemotePort, s.Settings.RemotePass = true, 0, "123"
	remote.restart(s)
	defer func() { s.Settings.RemoteOn = false; remote.restart(s) }()
	if st := remote.Status(); st.Running || st.Error == "" {
		t.Fatalf("short password started: %+v", st)
	}
}

// Live: a real Chromium, a remote session, typing, clicking and a download.
func TestRemoteLiveControl(t *testing.T) {
	bin := os.Getenv("GB_CHROME")
	if bin == "" {
		bin = "/usr/bin/chromium"
	}
	if _, err := os.Stat(bin); err != nil || os.Getenv("GB_LIVE") == "" {
		t.Skip("set GB_LIVE=1 (and GB_CHROME to a Chromium binary)")
	}
	s, base, stop := remoteTestServer(t, "secret-123")
	defer stop()

	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/file" {
			w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("a,b\n1,2\n"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<input id=q style="position:fixed;left:0;top:0;width:400px;height:60px"><button id=b style="position:fixed;left:0;top:100px;width:200px;height:60px" onclick="document.title='clicked'">go</button><a id=d href="/file" style="position:fixed;left:0;top:200px;width:200px;height:60px;display:block">dl</a>`))
	}))
	defer files.Close()

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cmd := exec.Command(bin, "--headless=new", "--no-sandbox", fmt.Sprintf("--remote-debugging-port=%d", port), "--user-data-dir="+t.TempDir(), "--window-size=1000,700", files.URL)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	ws, err := waitDebugger(port, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	p := s.PutProfile(Profile{ID: "live1", Name: "Live"})
	runReg.add(p.ID, &RunState{ProfileID: p.ID, DebugPort: port, WSURL: ws, Started: time.Now().Unix()}, nil)
	defer func() { runReg.mu.Lock(); delete(runReg.m, p.ID); runReg.mu.Unlock() }()
	time.Sleep(1500 * time.Millisecond)

	c, _ := remoteLogin(t, base, "secret-123")
	r, err := c.Get(base + "/api/thumb?id=live1")
	if err != nil || r.StatusCode != 200 || r.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("thumb: %v %v", err, r)
	}
	u := c.Jar.Cookies(r.Request.URL)[0]
	d := websocket.Dialer{}
	h := http.Header{"Cookie": {u.Name + "=" + u.Value}}
	conn, _, err := d.Dial(strings.Replace(base, "http", "ws", 1)+"/ws?id=live1", h)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var w, hgt float64
	gotTabs := false
	deadline := time.Now().Add(10 * time.Second)
	for (w == 0 || !gotTabs) && time.Now().Before(deadline) {
		var m map[string]any
		if err := conn.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		switch m["t"] {
		case "frame":
			w, hgt = m["w"].(float64), m["h"].(float64)
		case "tabs":
			gotTabs = true
		case "bye":
			t.Fatalf("bye: %v", m["msg"])
		}
	}
	if w == 0 {
		t.Fatal("no frame")
	}
	go func() { // keep draining
		for {
			var m map[string]any
			if conn.ReadJSON(&m) != nil {
				return
			}
			if m["t"] == "dl" {
				t.Logf("dl event %v %v", m["name"], m["state"])
			}
		}
	}()
	click := func(x, y float64) {
		rx, ry := x/w, y/hgt
		_ = conn.WriteJSON(map[string]any{"t": "mouse", "type": "mousePressed", "x": rx, "y": ry, "button": "left", "buttons": 1, "clickCount": 1})
		_ = conn.WriteJSON(map[string]any{"t": "mouse", "type": "mouseReleased", "x": rx, "y": ry, "button": "left", "buttons": 0, "clickCount": 1})
		time.Sleep(300 * time.Millisecond)
	}
	click(100, 30)
	for _, ch := range "hi" {
		k := string(ch)
		_ = conn.WriteJSON(map[string]any{"t": "key", "type": "keyDown", "key": k, "code": "Key" + strings.ToUpper(k), "keyCode": int(strings.ToUpper(k)[0]), "text": k})
		_ = conn.WriteJSON(map[string]any{"t": "key", "type": "keyUp", "key": k, "code": "Key" + strings.ToUpper(k), "keyCode": int(strings.ToUpper(k)[0])})
	}
	_ = conn.WriteJSON(map[string]any{"t": "text", "text": " 你好"})
	time.Sleep(500 * time.Millisecond)
	click(100, 130)
	time.Sleep(500 * time.Millisecond)

	pws, _, title, err := activePage(port)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := cdpCall(pws, "Runtime.evaluate", map[string]any{"expression": "document.getElementById('q').value", "returnByValue": true})
	if err != nil {
		t.Fatal(err)
	}
	var ev struct {
		Result struct{ Value string } `json:"result"`
	}
	_ = json.Unmarshal(raw, &ev)
	if ev.Result.Value != "hi 你好" {
		t.Fatalf("typed %q", ev.Result.Value)
	}
	if title != "clicked" {
		raw, _ = cdpCall(pws, "Runtime.evaluate", map[string]any{"expression": "document.title", "returnByValue": true})
		_ = json.Unmarshal(raw, &ev)
		if ev.Result.Value != "clicked" {
			t.Fatalf("click did not land: title %q", ev.Result.Value)
		}
	}

	click(100, 230) // download link
	dir := filepath.Join(s.ProfileDir("live1"), "remote-downloads")
	var got []byte
	for i := 0; i < 30 && got == nil; i++ {
		time.Sleep(300 * time.Millisecond)
		got, _ = os.ReadFile(filepath.Join(dir, "report.csv"))
	}
	if string(got) != "a,b\n1,2\n" {
		t.Fatalf("download not saved: %q", got)
	}
	r, err = c.Get(base + "/api/download?id=live1&name=report.csv")
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("fetch download: %v %v", err, r)
	}
	r.Body.Close()
}
