package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// 远程访问: an opt-in web server for watching and driving the running
// windows from another device. A visitor signs in with the access password,
// sees the preview wall, picks a window and controls it with mouse, keyboard
// and text input (CDP screencast + Input.*). Files the window downloads
// during a session land in a per-profile folder the visitor can fetch.
//
// Reachability: scope "lan" (default) binds every interface but only answers
// loopback, private LAN and Tailscale (100.64.0.0/10) peers, so it works
// behind Tailscale and behind a local cloudflared tunnel without a public
// IP. "local" binds 127.0.0.1 only (tunnel on the same machine). "any"
// answers everyone and should only be used behind a tunnel with its own
// access policy.

//go:embed remote_page.html
var remotePage []byte

const remoteDefaultPort = 25330

type RemoteStatus struct {
	Running  bool     `json:"running"`
	Port     int      `json:"port"`
	Scope    string   `json:"scope"`
	URLs     []string `json:"urls"`
	Error    string   `json:"error,omitempty"`
	Sessions int      `json:"sessions"`
}

type remoteServer struct {
	mu       sync.Mutex
	srv      *http.Server
	store    *Store
	port     int
	scope    string
	pass     string
	err      string
	sessions map[string]int64 // token -> expiry (unix s)
	fails    map[string][]int64
	live     int // open control sockets
}

var remote = &remoteServer{sessions: map[string]int64{}, fails: map[string][]int64{}}

func remoteScope(s string) string {
	switch s {
	case "local", "any":
		return s
	}
	return "lan"
}

func (r *remoteServer) restart(store *Store) {
	st := store.GetSettings()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.store = store
	port := st.RemotePort
	if port <= 0 || port > 65535 {
		port = remoteDefaultPort
	}
	scope := remoteScope(st.RemoteScope)
	same := r.srv != nil && st.RemoteOn && port == r.port && scope == r.scope
	if st.RemotePass != r.pass {
		r.sessions = map[string]int64{} // password changed: sign everyone out
	}
	r.pass = st.RemotePass
	if same {
		return
	}
	if r.srv != nil {
		_ = r.srv.Close()
		r.srv = nil
	}
	r.port, r.scope, r.err = port, scope, ""
	if !st.RemoteOn {
		return
	}
	if len([]rune(st.RemotePass)) < 6 {
		r.err = "访问密码至少 6 位，服务没有启动"
		return
	}
	host := "0.0.0.0"
	if scope == "local" {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, port))
	if err != nil {
		r.err = fmt.Sprintf("端口 %d 无法使用：%v", port, err)
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", r.handlePage)
	mux.HandleFunc("/api/login", r.handleLogin)
	mux.HandleFunc("/api/logout", r.handleLogout)
	mux.HandleFunc("/api/list", r.authed(r.handleList))
	mux.HandleFunc("/api/thumb", r.authed(r.handleThumb))
	mux.HandleFunc("/api/downloads", r.authed(r.handleDownloads))
	mux.HandleFunc("/api/download", r.authed(r.handleDownload))
	mux.HandleFunc("/ws", r.authed(r.handleWS))
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/app", r.handleApp)
	mux.HandleFunc("/app/", r.handleApp)
	mux.HandleFunc("/app/bridge.js", r.authed(r.handleBridge))
	mux.HandleFunc("/assets/", r.authed(r.handleAsset))
	mux.HandleFunc("/api/call", r.authed(r.handleCall))
	mux.HandleFunc("/api/events", r.authed(r.handleEvents))
	srv := &http.Server{Handler: r.gate(mux), ReadHeaderTimeout: 10 * time.Second}
	r.srv = srv
	go func() { _ = srv.Serve(ln) }()
}

func (r *remoteServer) Status() RemoteStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := RemoteStatus{Running: r.srv != nil, Port: r.port, Scope: r.scope, Error: r.err, Sessions: r.live}
	if r.srv != nil {
		if r.scope == "local" {
			st.URLs = []string{fmt.Sprintf("http://127.0.0.1:%d", r.port)}
		} else {
			for _, ip := range localIPv4s() {
				st.URLs = append(st.URLs, fmt.Sprintf("http://%s:%d", ip, r.port))
			}
		}
	}
	return st
}

func localIPv4s() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, it := range ifs {
		if it.Flags&net.FlagUp == 0 || it.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := it.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				if ip := n.IP.To4(); ip != nil && !ip.IsLinkLocalUnicast() {
					out = append(out, ip.String())
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return remoteIPRank(out[i]) < remoteIPRank(out[j]) })
	return out
}

// LAN first, then Tailscale, then anything else.
func remoteIPRank(s string) int {
	ip := net.ParseIP(s)
	switch {
	case ip.IsPrivate():
		return 0
	case tailnet.Contains(ip):
		return 1
	}
	return 2
}

var tailnet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func remoteAllowedPeer(scope string, ip net.IP) bool {
	if scope == "any" {
		return true
	}
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	if scope == "local" {
		return false
	}
	return ip.IsPrivate() || tailnet.Contains(ip) || ip.IsLinkLocalUnicast()
}

func peerIP(req *http.Request) net.IP {
	h, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		h = req.RemoteAddr
	}
	return net.ParseIP(h)
}

// clientIP is the visitor's address for lockout and the audit log. Headers set
// by a tunnel are trusted only when the connection itself comes from this
// machine (cloudflared / tailscale serve).
func clientIP(req *http.Request) string {
	ip := peerIP(req)
	if ip != nil && ip.IsLoopback() {
		if v := strings.TrimSpace(req.Header.Get("CF-Connecting-IP")); v != "" {
			return v
		}
		if v := req.Header.Get("X-Forwarded-For"); v != "" {
			return strings.TrimSpace(strings.Split(v, ",")[0])
		}
	}
	if ip == nil {
		return req.RemoteAddr
	}
	return ip.String()
}

func (r *remoteServer) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		scope := r.scope
		r.mu.Unlock()
		if !remoteAllowedPeer(scope, peerIP(req)) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, req)
	})
}

func (r *remoteServer) handlePage(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/" {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self' ws: wss:")
	_, _ = w.Write(remotePage)
}

const remoteCookie = "gb_remote"

func (r *remoteServer) token(req *http.Request) bool {
	c, err := req.Cookie(remoteCookie)
	if err != nil || c.Value == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	exp, ok := r.sessions[c.Value]
	if !ok || exp < time.Now().Unix() {
		delete(r.sessions, c.Value)
		return false
	}
	return true
}

func (r *remoteServer) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !r.token(req) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// cross-site requests (another page driving this one) are refused
		if o := req.Header.Get("Origin"); o != "" && !sameOrigin(o, req.Host) {
			http.Error(w, "bad origin", http.StatusForbidden)
			return
		}
		h(w, req)
	}
}

func sameOrigin(origin, host string) bool {
	o := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	return strings.EqualFold(o, host)
}

const (
	remoteMaxFails = 5
	remoteLockFor  = 10 * 60 // seconds
	remoteSession  = 12 * 3600
)

func (r *remoteServer) locked(ip string, now int64) bool {
	n := 0
	keep := r.fails[ip][:0]
	for _, t := range r.fails[ip] {
		if now-t < remoteLockFor {
			keep = append(keep, t)
			n++
		}
	}
	r.fails[ip] = keep
	return n >= remoteMaxFails
}

func (r *remoteServer) handleLogin(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet { // "am I signed in?"
		writeJSON(w, map[string]any{"ok": r.token(req)})
		return
	}
	if req.Method != http.MethodPost {
		http.Error(w, "POST required", 405)
		return
	}
	if o := req.Header.Get("Origin"); o != "" && !sameOrigin(o, req.Host) {
		http.Error(w, "bad origin", http.StatusForbidden)
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&in)
	ip := clientIP(req)
	now := time.Now().Unix()
	r.mu.Lock()
	if r.locked(ip, now) {
		r.mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
		writeJSON(w, map[string]any{"ok": false, "error": "密码错误次数过多，请 10 分钟后再试"})
		return
	}
	pass, store := r.pass, r.store
	good := pass != "" && subtle.ConstantTimeCompare([]byte(in.Password), []byte(pass)) == 1
	var tok string
	if good {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		tok = hex.EncodeToString(b)
		r.sessions[tok] = now + remoteSession
		delete(r.fails, ip)
	} else {
		r.fails[ip] = append(r.fails[ip], now)
	}
	r.mu.Unlock()
	if store != nil {
		var err error
		if !good {
			err = errors.New("密码错误")
		}
		store.auditNamed("remote", "remote.login", "", ip, err, req.UserAgent())
	}
	if !good {
		time.Sleep(600 * time.Millisecond)
		w.WriteHeader(http.StatusUnauthorized)
		writeJSON(w, map[string]any{"ok": false, "error": "密码不对"})
		return
	}
	http.SetCookie(w, &http.Cookie{Name: remoteCookie, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: req.TLS != nil || strings.EqualFold(req.Header.Get("X-Forwarded-Proto"), "https"), MaxAge: remoteSession})
	writeJSON(w, map[string]any{"ok": true})
}

func (r *remoteServer) handleLogout(w http.ResponseWriter, req *http.Request) {
	if c, err := req.Cookie(remoteCookie); err == nil {
		r.mu.Lock()
		delete(r.sessions, c.Value)
		r.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: remoteCookie, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, map[string]any{"ok": true})
}

type remoteRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	OS      string `json:"os"`
	Group   string `json:"group"`
	Kernel  string `json:"kernel"`
	Started int64  `json:"startedAt"`
	OK      bool   `json:"ok"` // can be viewed / controlled
}

func (r *remoteServer) handleList(w http.ResponseWriter, req *http.Request) {
	out := []remoteRow{}
	for _, rs := range runReg.list() {
		row := remoteRow{ID: rs.ProfileID, Kernel: rs.Kernel, Started: rs.Started, OK: rs.DebugPort != 0 && (rs.Kernel != "firefox" || getFirefoxRun(rs.ProfileID) != nil)}
		if p, ok := r.store.GetProfile(rs.ProfileID); ok {
			row.Name, row.OS, row.Group = p.Name, p.Fingerprint.OS, p.Group
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started < out[j].Started })
	writeJSON(w, map[string]any{"data": out})
}

func (r *remoteServer) handleThumb(w http.ResponseWriter, req *http.Request) {
	rs, ok := runReg.get(req.URL.Query().Get("id"))
	if !ok || rs.DebugPort == 0 {
		http.Error(w, "not running", 404)
		return
	}
	var data string
	var err error
	if rs.Kernel == "firefox" {
		data, err = ffThumb(rs.ProfileID, 40)
	} else {
		var ws string
		if ws, _, _, err = activePage(rs.DebugPort); err != nil {
			http.Error(w, err.Error(), 404)
			return
		}
		data, err = liveCapture(ws, 40)
	}
	if err != nil {
		http.Error(w, err.Error(), 504)
		return
	}
	b, err := decodeDataURL(data)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = w.Write(b)
}

func (r *remoteServer) downloadDir(id string) string {
	return filepath.Join(r.store.ProfileDir(id), "remote-downloads")
}

func (r *remoteServer) handleDownloads(w http.ResponseWriter, req *http.Request) {
	id := req.URL.Query().Get("id")
	if _, ok := r.store.GetProfile(id); !ok {
		http.Error(w, "no such profile", 404)
		return
	}
	type f struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		Time int64  `json:"time"`
	}
	out := []f{}
	ents, _ := os.ReadDir(r.downloadDir(id))
	for _, e := range ents {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".crdownload") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			out = append(out, f{e.Name(), fi.Size(), fi.ModTime().UnixMilli()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	writeJSON(w, map[string]any{"data": out})
}

func (r *remoteServer) handleDownload(w http.ResponseWriter, req *http.Request) {
	id, name := req.URL.Query().Get("id"), req.URL.Query().Get("name")
	if _, ok := r.store.GetProfile(id); !ok || name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		http.Error(w, "bad request", 400)
		return
	}
	p := filepath.Join(r.downloadDir(id), name)
	fh, err := os.Open(p)
	if err != nil {
		http.Error(w, "not found", 404)
		return
	}
	defer fh.Close()
	fi, _ := fh.Stat()
	r.store.auditNamed("remote", "remote.download", id, name, nil, clientIP(req))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlPathEscape(name))
	http.ServeContent(w, req, name, fi.ModTime(), fh)
}

func urlPathEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// RemoteStatus / RemoteKickAll are the app's Wails bindings.
func (a *App) RemoteStatus() RemoteStatus { return remote.Status() }

func (a *App) RemoteKickAll() {
	remote.mu.Lock()
	remote.sessions = map[string]int64{}
	remote.mu.Unlock()
	remoteKick()
}

// RemoteGenPassword returns a fresh random access password.
func (a *App) RemoteGenPassword() string {
	const al = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = al[int(b[i])%len(al)]
	}
	return string(b)
}

var remoteUpgrader = websocket.Upgrader{
	ReadBufferSize: 4096, WriteBufferSize: 1 << 16,
	CheckOrigin: func(r *http.Request) bool {
		o := r.Header.Get("Origin")
		return o == "" || sameOrigin(o, r.Host)
	},
}
