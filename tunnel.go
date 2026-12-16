package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// 公网访问 for 远程访问 without a public IP. Two providers, both dial out
// from this computer:
//
//   cloudflared — a single portable program from Cloudflare's official GitHub
//   release, kept in %APPDATA%\GhostBrowser\tools. Quick tunnel (random
//   https://*.trycloudflare.com address, no account) or a named tunnel token
//   from Cloudflare Zero Trust (fixed domain). Runs as our child process with
//   --protocol http2, since QUIC/UDP is often blocked on Chinese networks.
//
//   Tailscale — installed with the official installer (Windows asks for
//   administrator approval), signed in once in the browser. Visitors on the
//   same tailnet open http://<100.x>:<port>; `tailscale serve` adds an https
//   *.ts.net address through loopback.
//
// Both reach the remote server from loopback or 100.64/10, which the default
// "lan" scope already accepts; the access password still applies.

type TunnelStatus struct {
	Provider string `json:"provider"` // "" | cloudflared | tailscale

	CFInstalled bool   `json:"cfInstalled"`
	CFPath      string `json:"cfPath,omitempty"`
	CFVersion   string `json:"cfVersion,omitempty"`

	TSInstalled bool     `json:"tsInstalled"`
	TSState     string   `json:"tsState,omitempty"` // NeedsLogin | Running | Stopped | NoState | Starting
	TSIPs       []string `json:"tsIPs,omitempty"`
	TSName      string   `json:"tsName,omitempty"` // machine.tailnet.ts.net
	TSServe     bool     `json:"tsServe"`
	TSAuthURL   string   `json:"tsAuthURL,omitempty"` // login page while signing in

	Running bool     `json:"running"` // tunnel up and reachable
	URLs    []string `json:"urls"`
	Busy    string   `json:"busy,omitempty"` // what is happening now
	Percent int      `json:"percent"`
	Error   string   `json:"error,omitempty"`
	Log     []string `json:"log"`
}

type tunnelMgr struct {
	mu      sync.Mutex
	store   *Store
	cmd     *exec.Cmd
	want    bool // cloudflared should be running
	cfURL   string
	cfUp    bool
	cfKey   string // what the running process was started with
	cfLast  string // last output line
	authURL string
	busy    string
	pct     int
	err     string
	log     []string
	tsCache TunnelStatus
	tsAt    time.Time
}

var tunnel = &tunnelMgr{}

func toolsDir() string { return filepath.Join(appDataDir(), "tools") }

func cfAsset() string {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "windows/amd64":
		return "cloudflared-windows-amd64.exe"
	case "windows/386":
		return "cloudflared-windows-386.exe"
	case "linux/amd64":
		return "cloudflared-linux-amd64"
	case "linux/arm64":
		return "cloudflared-linux-arm64"
	}
	return ""
}

func cfLocal() string {
	name := "cloudflared"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(toolsDir(), name)
}

// cfFind: our own copy first, then one the user installed.
func cfFind() string {
	if fi, err := os.Stat(cfLocal()); err == nil && fi.Size() > 1<<20 {
		return cfLocal()
	}
	if p, err := exec.LookPath("cloudflared"); err == nil {
		return p
	}
	if runtime.GOOS == "windows" {
		for _, p := range []string{`C:\Program Files (x86)\cloudflared\cloudflared.exe`, `C:\Program Files\cloudflared\cloudflared.exe`} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

func tsFind() string {
	if runtime.GOOS == "windows" {
		for _, p := range []string{`C:\Program Files\Tailscale\tailscale.exe`, `C:\Program Files (x86)\Tailscale\tailscale.exe`} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p
	}
	return ""
}

func runQuiet(timeout time.Duration, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	hideConsole(cmd)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (t *tunnelMgr) logf(format string, a ...any) {
	line := time.Now().Format("15:04:05 ") + fmt.Sprintf(format, a...)
	t.log = append(t.log, line)
	if len(t.log) > 60 {
		t.log = t.log[len(t.log)-60:]
	}
}

func (t *tunnelMgr) setBusy(b string, pct int) {
	t.mu.Lock()
	t.busy, t.pct = b, pct
	t.mu.Unlock()
}

func (t *tunnelMgr) fail(err error) error {
	t.mu.Lock()
	t.busy, t.pct, t.err = "", 0, err.Error()
	t.logf("错误：%v", err)
	t.mu.Unlock()
	return err
}

// ---------------- status ----------------

type tsJSON struct {
	BackendState string `json:"BackendState"`
	AuthURL      string `json:"AuthURL"`
	Self         struct {
		DNSName      string   `json:"DNSName"`
		TailscaleIPs []string `json:"TailscaleIPs"`
	} `json:"Self"`
}

func (t *tunnelMgr) tsStatus(force bool) TunnelStatus {
	t.mu.Lock()
	if !force && time.Since(t.tsAt) < 4*time.Second {
		c := t.tsCache
		t.mu.Unlock()
		return c
	}
	t.mu.Unlock()
	var st TunnelStatus
	bin := tsFind()
	st.TSInstalled = bin != ""
	if bin != "" {
		out, _ := runQuiet(6*time.Second, bin, "status", "--json")
		var j tsJSON
		if i := strings.Index(out, "{"); i >= 0 && json.Unmarshal([]byte(out[i:]), &j) == nil {
			st.TSState = j.BackendState
			for _, ip := range j.Self.TailscaleIPs {
				if !strings.Contains(ip, ":") {
					st.TSIPs = append(st.TSIPs, ip)
				}
			}
			st.TSName = strings.TrimSuffix(j.Self.DNSName, ".")
			if j.BackendState != "Running" {
				st.TSAuthURL = j.AuthURL
			}
		} else if strings.Contains(strings.ToLower(out), "not running") || strings.Contains(out, "failed to connect") {
			st.TSState = "Stopped"
		}
		if st.TSState == "Running" {
			if sv, err := runQuiet(5*time.Second, bin, "serve", "status", "--json"); err == nil {
				st.TSServe = strings.Contains(sv, "127.0.0.1") || strings.Contains(sv, "localhost")
			}
		}
	}
	t.mu.Lock()
	t.tsCache, t.tsAt = st, time.Now()
	t.mu.Unlock()
	return st
}

func (t *tunnelMgr) Status() TunnelStatus {
	st := t.store.GetSettings()
	ts := t.tsStatus(false)
	out := TunnelStatus{Provider: st.RemoteTunnel, TSInstalled: ts.TSInstalled, TSState: ts.TSState, TSIPs: ts.TSIPs, TSName: ts.TSName, TSServe: ts.TSServe, TSAuthURL: ts.TSAuthURL, URLs: []string{}}
	if p := cfFind(); p != "" {
		out.CFInstalled, out.CFPath = true, p
		out.CFVersion = cfVersion(p)
	}
	port := remotePortOf(st)
	t.mu.Lock()
	if st.RemoteTunnel == "tailscale" && ts.TSState == "Running" && strings.HasPrefix(t.err, "Tailscale 没有连上") {
		t.err = ""
		t.logf("Tailscale 已连接：%s", strings.Join(ts.TSIPs, ", "))
	}
	if ts.TSAuthURL != "" && t.authURL == "" {
		t.authURL = ts.TSAuthURL
	}
	out.Busy, out.Percent, out.Error = t.busy, t.pct, t.err
	out.Log = append([]string{}, t.log...)
	cfUp, cfURL := t.cfUp, t.cfURL
	t.mu.Unlock()
	switch st.RemoteTunnel {
	case "cloudflared":
		out.Running = cfUp
		if cfUp {
			if cfURL != "" {
				out.URLs = append(out.URLs, cfURL)
			} else if h := strings.TrimSpace(st.RemoteCFHost); h != "" {
				if !strings.Contains(h, "://") {
					h = "https://" + h
				}
				out.URLs = append(out.URLs, h)
			}
		}
	case "tailscale":
		out.Running = ts.TSState == "Running" && remoteActive()
		if out.Running {
			if ts.TSServe && ts.TSName != "" {
				out.URLs = append(out.URLs, "https://"+ts.TSName)
			}
			for _, ip := range ts.TSIPs {
				out.URLs = append(out.URLs, fmt.Sprintf("http://%s:%d", ip, port))
			}
		}
	}
	return out
}

var cfVerCache sync.Map

func cfVersion(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return ""
	}
	key := fmt.Sprintf("%s|%d|%d", p, fi.Size(), fi.ModTime().Unix())
	if v, ok := cfVerCache.Load(key); ok {
		return v.(string)
	}
	out, _ := runQuiet(8*time.Second, p, "--version")
	v := ""
	if m := regexp.MustCompile(`version (\S+)`).FindStringSubmatch(out); m != nil {
		v = m[1]
	}
	cfVerCache.Store(key, v)
	return v
}

func remotePortOf(st Settings) int {
	if st.RemotePort > 0 && st.RemotePort <= 65535 {
		return st.RemotePort
	}
	return remoteDefaultPort
}

// ---------------- install ----------------

var dlHTTP = &http.Client{Timeout: 15 * time.Minute}

// download fetches url into dst through a temp file, reporting progress.
func (t *tunnelMgr) download(url, dst, label string) (string, error) {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "GhostBrowser/"+mcpAppVersion())
	resp, err := dlHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	var got int64
	total := resp.ContentLength
	buf := make([]byte, 256<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				return "", werr
			}
			h.Write(buf[:n])
			got += int64(n)
			if total > 0 {
				t.setBusy(label, int(got*100/total))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return "", rerr
		}
	}
	f.Close()
	if total > 0 && got != total {
		return "", fmt.Errorf("下载不完整（%d/%d 字节）", got, total)
	}
	_ = os.Remove(dst)
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// cfReleaseHash reads the asset's SHA-256 from the release notes of
// cloudflare/cloudflared (they list "<asset>: <sha256>").
func cfReleaseHash(asset string) (tag, sum string) {
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/cloudflare/cloudflared/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	var rel struct {
		Tag  string `json:"tag_name"`
		Body string `json:"body"`
	}
	if json.NewDecoder(resp.Body).Decode(&rel) != nil {
		return "", ""
	}
	re := regexp.MustCompile(regexp.QuoteMeta(asset) + `:\s*([0-9a-fA-F]{64})`)
	if m := re.FindStringSubmatch(rel.Body); m != nil {
		return rel.Tag, strings.ToLower(m[1])
	}
	return rel.Tag, ""
}

func (t *tunnelMgr) installCloudflared() error {
	asset := cfAsset()
	if asset == "" {
		return t.fail(fmt.Errorf("这个系统没有可用的 cloudflared 程序"))
	}
	t.mu.Lock()
	t.err = ""
	t.logf("下载 cloudflared（Cloudflare 官方 GitHub 发布）")
	t.mu.Unlock()
	t.setBusy("正在查询 cloudflared 最新版本", 0)
	tag, want := cfReleaseHash(asset)
	urls := []string{"https://github.com/cloudflare/cloudflared/releases/latest/download/" + asset}
	if tag != "" {
		urls[0] = "https://github.com/cloudflare/cloudflared/releases/download/" + tag + "/" + asset
	}
	if m := strings.TrimSpace(t.store.GetSettings().RemoteGHMirror); m != "" {
		urls = append(urls, strings.TrimRight(m, "/")+"/"+urls[0])
	}
	var lastErr error
	for i, u := range urls {
		label := "正在下载 cloudflared"
		if i > 0 {
			label += "（加速地址）"
		}
		t.setBusy(label, 0)
		sum, err := t.download(u, cfLocal(), label)
		if err != nil {
			lastErr = err
			t.mu.Lock()
			t.logf("下载失败：%v", err)
			t.mu.Unlock()
			continue
		}
		if want != "" && sum != want {
			_ = os.Remove(cfLocal())
			return t.fail(fmt.Errorf("cloudflared 校验失败（SHA-256 不匹配），已删除"))
		}
		_ = os.Chmod(cfLocal(), 0o755)
		v := cfVersion(cfLocal())
		if v == "" {
			_ = os.Remove(cfLocal())
			return t.fail(fmt.Errorf("下载的 cloudflared 无法运行"))
		}
		t.mu.Lock()
		if want != "" {
			t.logf("cloudflared %s 安装完成，SHA-256 校验通过", v)
		} else {
			t.logf("cloudflared %s 安装完成（未能取得官方校验值）", v)
		}
		t.busy, t.pct = "", 0
		t.mu.Unlock()
		return nil
	}
	return t.fail(fmt.Errorf("下载 cloudflared 失败：%v。可以在下方填一个 GitHub 加速前缀后重试", lastErr))
}

func (t *tunnelMgr) installTailscale() error {
	if runtime.GOOS != "windows" {
		return t.fail(fmt.Errorf("请用系统的包管理器安装 Tailscale"))
	}
	t.mu.Lock()
	t.err = ""
	t.logf("下载 Tailscale 官方安装包（pkgs.tailscale.com）")
	t.mu.Unlock()
	t.setBusy("正在下载 Tailscale 安装包", 0)
	// resolve "latest" to the versioned file so its .sha256 can be checked
	url := "https://pkgs.tailscale.com/stable/tailscale-setup-latest.exe"
	if resp, err := (&http.Client{Timeout: 15 * time.Second}).Head(url); err == nil {
		resp.Body.Close()
		url = resp.Request.URL.String()
	}
	dst := filepath.Join(os.TempDir(), "ghost-tailscale-setup.exe")
	sum, err := t.download(url, dst, "正在下载 Tailscale 安装包")
	if err != nil {
		return t.fail(fmt.Errorf("下载 Tailscale 失败：%v", err))
	}
	if !strings.HasSuffix(url, "latest.exe") {
		if resp, err := (&http.Client{Timeout: 15 * time.Second}).Get(url + ".sha256"); err == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			if f := strings.Fields(string(b)); resp.StatusCode == 200 && len(f) > 0 && len(f[0]) == 64 {
				if !strings.EqualFold(f[0], sum) {
					_ = os.Remove(dst)
					return t.fail(fmt.Errorf("Tailscale 安装包校验失败（SHA-256 不匹配），已删除"))
				}
				t.mu.Lock()
				t.logf("安装包 SHA-256 校验通过")
				t.mu.Unlock()
			}
		}
	}
	t.setBusy("等待你在系统弹窗里允许安装…", 100)
	t.mu.Lock()
	t.logf("启动安装程序（需要管理员授权）")
	t.mu.Unlock()
	ps := fmt.Sprintf("$p = Start-Process -FilePath '%s' -ArgumentList '/passive','/norestart' -Verb RunAs -Wait -PassThru; exit $p.ExitCode", strings.ReplaceAll(dst, "'", "''"))
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
	hideConsole(cmd)
	out, err := cmd.CombinedOutput()
	_ = os.Remove(dst)
	if err != nil && tsFind() == "" {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "canceled") || strings.Contains(msg, "取消") {
			return t.fail(fmt.Errorf("安装被取消了"))
		}
		return t.fail(fmt.Errorf("Tailscale 安装失败：%v %s", err, msg))
	}
	for i := 0; i < 20 && tsFind() == ""; i++ {
		time.Sleep(500 * time.Millisecond)
	}
	if tsFind() == "" {
		return t.fail(fmt.Errorf("安装程序结束了，但没找到 tailscale.exe"))
	}
	t.mu.Lock()
	t.logf("Tailscale 安装完成")
	t.busy, t.pct = "", 0
	t.mu.Unlock()
	t.tsStatus(true)
	return nil
}

// ---------------- cloudflared process ----------------

var cfURLRe = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

func cfKeyOf(st Settings) string {
	return fmt.Sprintf("%d|%s", remotePortOf(st), cfTokenOf(st.RemoteCFToken))
}

func (t *tunnelMgr) startCF() error {
	bin := cfFind()
	if bin == "" {
		return t.fail(errors.New("还没有安装 cloudflared"))
	}
	st := t.store.GetSettings()
	key := cfKeyOf(st)
	t.mu.Lock()
	if t.cmd != nil && t.cfKey == key {
		t.want = true
		t.mu.Unlock()
		return nil
	}
	old := t.cmd
	t.cmd, t.want, t.cfUp, t.cfURL, t.err, t.cfKey = nil, true, false, "", "", key
	t.mu.Unlock()
	if old != nil && old.Process != nil {
		_ = old.Process.Kill()
	}
	args := []string{"tunnel", "--no-autoupdate", "--protocol", "http2"}
	tok := cfTokenOf(st.RemoteCFToken)
	if tok != "" {
		args = append(args, "run", "--token", tok)
	} else {
		args = append(args, "--url", fmt.Sprintf("http://127.0.0.1:%d", remotePortOf(st)))
	}
	cmd := exec.Command(bin, args...)
	hideConsole(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return t.fail(fmt.Errorf("启动 cloudflared 失败：%v", err))
	}
	t.mu.Lock()
	t.cmd = cmd
	if tok != "" {
		t.logf("cloudflared 已启动（命名隧道）")
	} else {
		t.logf("cloudflared 已启动（临时地址），正在连接 Cloudflare…")
	}
	t.mu.Unlock()
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			t.mu.Lock()
			t.cfLast = line
			if t.cmd == cmd {
				if u := cfURLRe.FindString(line); u != "" && t.cfURL == "" {
					t.cfURL = u
					t.logf("公网地址：%s", u)
				}
				if strings.Contains(line, "Registered tunnel connection") || strings.Contains(line, "Connection registered") {
					if !t.cfUp {
						t.logf("隧道已连通")
					}
					t.cfUp = true
				}
				if strings.Contains(line, " ERR ") {
					if i := strings.Index(line, " ERR "); i >= 0 {
						t.logf("cloudflared：%s", strings.TrimSpace(line[i+5:]))
					}
				}
			}
			t.mu.Unlock()
		}
	}()
	go func() {
		err := cmd.Wait()
		pw.Close()
		t.mu.Lock()
		mine := t.cmd == cmd
		again := mine && t.want
		if mine {
			t.cmd, t.cfUp, t.cfURL = nil, false, ""
			if again {
				t.logf("cloudflared 意外退出（%v）：%s，5 秒后重启", err, cfTrim(t.cfLast))
			}
		}
		t.mu.Unlock()
		if again {
			time.Sleep(5 * time.Second)
			t.mu.Lock()
			still := t.want && t.cmd == nil
			t.mu.Unlock()
			if still {
				_ = t.startCF()
			}
		}
	}()
	return nil
}

func (t *tunnelMgr) stopCF() {
	t.mu.Lock()
	cmd := t.cmd
	t.want, t.cmd, t.cfUp, t.cfURL, t.cfKey = false, nil, false, "", ""
	if cmd != nil {
		t.logf("cloudflared 已停止")
	}
	t.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// sync brings the tunnel in line with the settings; called after every
// settings save (remote.restart) and at start-up.
func (t *tunnelMgr) sync(store *Store) {
	t.mu.Lock()
	t.store = store
	t.mu.Unlock()
	st := store.GetSettings()
	if remoteActive() && st.RemoteTunnel == "cloudflared" && cfFind() != "" {
		go t.startCF()
	} else {
		t.stopCF()
	}
}

// ---------------- tailscale actions ----------------

var tsURLRe = regexp.MustCompile(`https://login\.tailscale\.com/\S+`)

func (t *tunnelMgr) tsUp(ctx context.Context) error {
	bin := tsFind()
	if bin == "" {
		return t.fail(errors.New("还没有安装 Tailscale"))
	}
	t.mu.Lock()
	t.err = ""
	t.logf("连接 Tailscale…")
	t.mu.Unlock()
	t.setBusy("正在连接 Tailscale", 0)
	// 10 minutes: logging in from China can be slow; if it still runs out,
	// the login page stays valid and the panel turns green once it is done.
	cmd := exec.Command(bin, "up", "--timeout=600s")
	hideConsole(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return t.fail(err)
	}
	go func() { _ = cmd.Wait(); pw.Close() }()
	sc := bufio.NewScanner(pr)
	opened := false
	var tail []string
	for sc.Scan() {
		line := sc.Text()
		tail = append(tail, line)
		if u := tsURLRe.FindString(line); u != "" && !opened {
			opened = true
			t.mu.Lock()
			t.authURL = u
			t.mu.Unlock()
			t.mu.Lock()
			t.logf("请在打开的网页里登录 Tailscale")
			t.mu.Unlock()
			t.setBusy("请在浏览器里完成 Tailscale 登录…", 0)
			if ctx != nil && !headless {
				wruntime.BrowserOpenURL(ctx, u)
			}
		}
	}
	st := t.tsStatus(true)
	if st.TSState != "Running" {
		msg := strings.TrimSpace(strings.Join(tail, " "))
		if strings.Contains(msg, "Access is denied") || strings.Contains(msg, "拒绝访问") {
			msg = "没有权限，请在 Tailscale 托盘图标里登录"
		} else if strings.Contains(msg, "timeout waiting") {
			msg = "等待登录超时。登录页仍然有效：在网页里登录完会自动变成已连通；也可以点「重新登录」再来一次"
		} else if i := strings.Index(msg, "To authenticate, visit:"); i >= 0 {
			msg = "还没有完成网页登录"
		}
		return t.fail(fmt.Errorf("Tailscale 没有连上：%s", msg))
	}
	t.mu.Lock()
	t.logf("Tailscale 已连接：%s", strings.Join(st.TSIPs, ", "))
	t.busy = ""
	t.mu.Unlock()
	return nil
}

var tsServeRe = regexp.MustCompile(`https://login\.tailscale\.com/\S+|https://\S+\.ts\.net\S*`)

func (t *tunnelMgr) tsServe(ctx context.Context, on bool) error {
	bin := tsFind()
	if bin == "" {
		return t.fail(errors.New("还没有安装 Tailscale"))
	}
	port := remotePortOf(t.store.GetSettings())
	if !on {
		out, err := runQuiet(15*time.Second, bin, "serve", "--https=443", "off")
		t.mu.Lock()
		t.logf("已关闭 Tailscale https 地址 %s", strings.TrimSpace(out))
		t.mu.Unlock()
		t.tsStatus(true)
		return err
	}
	t.setBusy("正在开启 Tailscale https 地址", 0)
	out, err := runQuiet(40*time.Second, bin, "serve", "--bg", "--yes", fmt.Sprintf("http://127.0.0.1:%d", port))
	if err != nil || strings.Contains(out, "not enabled") || strings.Contains(out, "enable") && strings.Contains(out, "login.tailscale.com") {
		if u := tsURLRe.FindString(out); u != "" && ctx != nil {
			if !headless {
				wruntime.BrowserOpenURL(ctx, u)
			}
			return t.fail(errors.New("你的 Tailscale 网络还没开启 HTTPS：已打开网页，点「启用」后再试一次"))
		}
		return t.fail(fmt.Errorf("开启失败：%s", strings.TrimSpace(out)))
	}
	t.mu.Lock()
	t.logf("Tailscale https 地址已开启")
	t.busy = ""
	t.mu.Unlock()
	t.tsStatus(true)
	return nil
}

// ---------------- Wails bindings ----------------

func (a *App) TunnelStatus() TunnelStatus { tunnel.store = a.store; return tunnel.Status() }

// TunnelInstall installs cloudflared or Tailscale in the background.
func (a *App) TunnelInstall(provider string) error {
	tunnel.mu.Lock()
	tunnel.store = a.store
	if tunnel.busy != "" {
		tunnel.mu.Unlock()
		return errors.New("正在进行中，请稍候")
	}
	tunnel.busy = "准备中"
	tunnel.mu.Unlock()
	go func() {
		switch provider {
		case "cloudflared":
			if tunnel.installCloudflared() == nil {
				tunnel.sync(a.store)
			}
		case "tailscale":
			if tunnel.installTailscale() == nil {
				_ = tunnel.tsUp(a.ctx)
			}
		default:
			_ = tunnel.fail(errors.New("未知的方式"))
		}
	}()
	return nil
}

func (a *App) TailscaleLogin() error {
	tunnel.store = a.store
	go func() { _ = tunnel.tsUp(a.ctx) }()
	return nil
}

func (a *App) TailscaleServe(on bool) error {
	tunnel.store = a.store
	go func() { _ = tunnel.tsServe(a.ctx, on) }()
	return nil
}

// TunnelRestart reconnects cloudflared (a quick tunnel gets a new address).
func (a *App) TunnelRestart() {
	tunnel.stopCF()
	tunnel.sync(a.store)
}

func cfTrim(s string) string {
	if i := strings.Index(s, " ERR "); i >= 0 {
		s = s[i+5:]
	} else if i := strings.Index(s, " INF "); i >= 0 {
		s = s[i+5:]
	}
	s = strings.TrimSpace(s)
	if len([]rune(s)) > 160 {
		s = string([]rune(s)[:160]) + "…"
	}
	return s
}

// cfTokenOf accepts either the bare tunnel token or the whole command the
// Cloudflare dashboard shows ("cloudflared.exe service install eyJ...",
// "cloudflared tunnel run --token eyJ..."), and returns the token alone.
func cfTokenOf(raw string) string {
	raw = strings.TrimSpace(raw)
	for _, f := range strings.Fields(raw) {
		f = strings.Trim(f, "\"'`")
		if strings.HasPrefix(f, "eyJ") && len(f) > 40 {
			return f
		}
	}
	return raw
}
