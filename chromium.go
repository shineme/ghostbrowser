package main

import (
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ghostbrowser/internal/undetectable"

	"github.com/gorilla/websocket"
)

// Open-source kernel: Chromium, Chrome for Testing, ungoogled-chromium, Edge,
// Chrome or a Chromium you built yourself. Fingerprints are applied through a
// CDP session GhostBrowser keeps open for the life of the browser: device
// emulation (UA + UA-CH, viewport, DPR, touch, orientation, timezone, locale,
// geolocation) plus a document-start script for GPU, noise, fonts and battery.
// The fingerprint itself needs no extension. Extensions the user assigns in the
// Extension Center are passed with --load-extension; on Chrome 137+ that switch
// only works with DisableLoadExtensionCommandLineSwitch added to the single
// --disable-features flag (branded Google Chrome may still ignore it).

func findChrome() string {
	var cands []string
	switch runtime.GOOS {
	case "windows":
		pf, pf86, local := os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")
		if w := os.Getenv("ProgramW6432"); w != "" {
			pf = w // a 32-bit process sees "Program Files (x86)" as ProgramFiles
		}
		// Unbranded first: Chromium / ungoogled-chromium installers use the
		// Chromium folder and keep --load-extension; branded Chrome 137+
		// ignores it, Edge brands its UA-CH as Microsoft Edge.
		for _, base := range []string{local, pf, pf86} {
			if base != "" {
				cands = append(cands, filepath.Join(base, "Chromium/Application/chrome.exe"))
			}
		}
		for _, base := range []string{pf, pf86, local} {
			if base != "" {
				cands = append(cands, filepath.Join(base, "Google/Chrome/Application/chrome.exe"))
			}
		}
		if local != "" {
			cands = append(cands,
				filepath.Join(local, "Google/Chrome Beta/Application/chrome.exe"),
				filepath.Join(local, "Google/Chrome Dev/Application/chrome.exe"),
				filepath.Join(local, "Google/Chrome SxS/Application/chrome.exe"))
		}
		for _, base := range []string{pf86, pf, local} {
			if base != "" {
				cands = append(cands, filepath.Join(base, "Microsoft/Edge/Application/msedge.exe"))
			}
		}
	case "darwin":
		cands = []string{
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	default:
		cands = []string{"/usr/bin/chromium", "/usr/bin/chromium-browser", "/usr/bin/google-chrome", "/snap/bin/chromium"}
	}
	for _, c := range cands {
		if fileExists(c) {
			return c
		}
	}
	return ""
}

// chromiumKernel returns the open-source kernel to launch, never the custom one.
func chromiumKernel(st Settings) string {
	k := strings.Trim(strings.TrimSpace(st.ChromiumPath), "\"")
	if k != "" && fileExists(k) && !strings.Contains(strings.ToLower(k), "undetectable-kit") {
		return k
	}
	return findChrome()
}

func (s *Store) launchChromium(p *Profile, st Settings) (*RunState, error) {
	kernel := chromiumKernel(st)
	if kernel == "" {
		return nil, fmt.Errorf("没有找到开源内核：请在「设置 → 开源内核」选择 chrome.exe（Chromium、Chrome 或你自己编译的内核）")
	}
	px, err := s.launchProxy(p) // core nodes: local mihomo listener
	if err != nil {
		return nil, err
	}
	fp, err := s.matchFP(p.Fingerprint, px)
	if err != nil {
		return nil, err
	}
	fp.DeviceType = normDevType(fp.DeviceType)
	fp.NoiseSeed = effectiveSeed(p.ID, fp.NoiseSeed, fp.RandomFingerprintOnLaunch)
	// The UA's Chrome major always follows the kernel, so UA, UA-CH and the
	// engine's real features agree. TVs keep their own fixed browser build.
	// (Re-checked against Browser.getVersion once CDP is up.)
	if err := kernelUnsupportedErr(kernel); err != nil {
		return nil, err
	}
	alignUAMajor(&fp, majorOf(kernelVersion(kernel)))
	s.noteFpExpect(p, fp, "chromium")

	userDir := s.ProfileDir(p.ID)
	_ = os.MkdirAll(userDir, 0o755)
	port := freePort()
	args := chromiumBaseArgs(userDir, port, fp, px, p)
	if err := writeChromiumPrefs(userDir, fp, px); err != nil {
		return nil, fmt.Errorf("写入内核配置失败（WebRTC 防泄漏无法保证），已取消启动：%w", err)
	}
	var relay *undetectable.Relay
	if px != nil && px.Type != "none" && px.Host != "" {
		pu := px.URL()
		if undetectable.NeedsRelay(pu.String()) {
			// Chromium can't take proxy credentials on the command line.
			if relay, err = undetectable.StartRelay(pu.String()); err != nil {
				return nil, fmt.Errorf("代理中转启动失败：%w", err)
			}
			args = append(args, "--proxy-server="+relay.URL())
		} else {
			scheme := px.Type
			if scheme == "https" {
				scheme = "http"
			}
			args = append(args, fmt.Sprintf("--proxy-server=%s://%s:%d", scheme, px.Host, px.Port))
		}
	}
	userArgs, rejectedArgs := parseStartupParams(fp.StartupParameters)
	args = mergeFlags(append(args, userArgs...))
	args = append(args, "about:blank")

	cmd := exec.Command(kernel, args...)
	logPath := filepath.Join(userDir, "launch.log")
	logf, _ := os.Create(logPath)
	if logf != nil {
		fmt.Fprintf(logf, "kernel: %s\nargs: %q\n\n", kernel, args)
		if len(rejectedArgs) > 0 {
			fmt.Fprintf(logf, "ignored start-up parameters: %q\n\n", rejectedArgs)
		}
		cmd.Stdout, cmd.Stderr = logf, logf
	}
	if err := cmd.Start(); err != nil {
		relay.Close()
		if logf != nil {
			logf.Close()
		}
		return nil, fmt.Errorf("无法启动内核 %s: %w", kernel, err)
	}
	rs := &RunState{ProfileID: p.ID, PID: cmd.Process.Pid, DebugPort: port, Started: time.Now().Unix()}
	exited := make(chan error, 1)
	runReg.add(p.ID, rs, cmd)
	go func() {
		err := cmd.Wait()
		runReg.remove(p.ID)
		relay.Close()
		if logf != nil {
			logf.Close()
		}
		exited <- err
	}()

	wsCh := make(chan string, 1)
	go func() { ws, _ := waitDebugger(port, 20*time.Second); wsCh <- ws }()
	var ws string
	select {
	case ws = <-wsCh:
	case err := <-exited:
		return nil, fmt.Errorf("浏览器启动后立即退出（%v）。内核：%s。若该环境已经打开，请先关闭它的窗口%s", err, kernel, logTail(logPath))
	}
	if ws == "" {
		runReg.stop(p.ID)
		return nil, fmt.Errorf("浏览器 20 秒内没有打开调试端口，已终止。内核：%s%s", kernel, logTail(logPath))
	}
	rs.WSURL = ws
	em, err := startEmulation(ws, fp, px, p.StartURLs)
	if err != nil {
		runReg.stop(p.ID)
		return nil, fmt.Errorf("指纹注入失败，已关闭浏览器以免裸奔：%w", err)
	}
	runReg.setCleanup(p.ID, func() { em.Close(); relay.Close() })
	if px != nil {
		go s.watchExit(*p, px, em, px.IP)
	}

	p.LastRun = time.Now().Unix()
	s.PutProfile(*p)
	if strings.TrimSpace(p.Cookies) != "" {
		if err := importCookies(ws, p.Cookies); err == nil {
			p.Cookies = ""
			s.PutProfile(*p)
		}
	}
	s.afterStart(p.ID, ws)
	return rs, nil
}

// chromiumBaseArgs is the kernel command line before the proxy and the
// user's own start-up parameters.
func chromiumBaseArgs(userDir string, port int, fp Fingerprint, px *Proxy, p *Profile) []string {
	args := []string{
		"--user-data-dir=" + userDir,
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-allow-origins=http://127.0.0.1",
		"--no-first-run", "--no-default-browser-check", "--disable-sync",
		"--disable-features=Translate,MediaRouter" + remoteFeatures(),
		"--lang=" + firstLang(fp.Languages),
		"--user-agent=" + fp.UserAgent, // workers and the very first request
	}
	args = append(args, launchFlags(fp)...)
	args = append(args, remoteFlags()...)
	if isMobileType(fp.DeviceType) || fp.DeviceType == "tablet" {
		args = append(args, "--touch-events=enabled")
	}
	if fp.WebRTC == "disabled" || (fp.WebRTC == "proxy" && px != nil) {
		args = append(args, "--force-webrtc-ip-handling-policy=disable_non_proxied_udp")
	}
	args = withExtensionArgs(args, extensionDirs(p))
	return args
}

// logTail returns the last few lines of a launch log for error messages.
func logTail(path string) string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	return "\n" + strings.Join(lines, "\n")
}

var chromeMajorTok = regexp.MustCompile(`Chrome/\d+\.\d+\.\d+\.\d+`)

type winSize struct {
	w, h  int
	scale float64
}

// windowFor sizes the browser window: desktops get 80% of the screen, emulated
// devices get their viewport (scaled down to fit a 1080p monitor) plus browser chrome.
func windowFor(fp Fingerprint) winSize {
	if !emulatedViewport(fp.DeviceType) {
		return winSize{fp.ScreenWidth * 8 / 10, fp.ScreenHeight * 8 / 10, 1}
	}
	const maxW, maxH, chromeW, chromeH = 1280, 900, 16, 120
	sc := math.Min(1, math.Min(float64(maxW-chromeW)/float64(fp.ScreenWidth), float64(maxH-chromeH)/float64(fp.ScreenHeight)))
	w := int(float64(fp.ScreenWidth)*sc) + chromeW
	if w < 520 { // Chromium's minimum window width
		w = 520
	}
	return winSize{w, int(float64(fp.ScreenHeight)*sc) + chromeH, sc}
}

// ---------- CDP session ----------

type cdpMsg struct {
	ID      int64           `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Session string          `json:"sessionId,omitempty"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type cdpConn struct {
	c       *websocket.Conn
	wmu     sync.Mutex
	next    int64
	mu      sync.Mutex
	pending map[int64]chan cdpMsg
	onEvent func(cdpMsg)
	done    chan struct{}
}

func dialCDP(ws string, onEvent func(cdpMsg)) (*cdpConn, error) {
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	c, _, err := d.Dial(ws, nil)
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(64 << 20)
	cc := &cdpConn{c: c, pending: map[int64]chan cdpMsg{}, onEvent: onEvent, done: make(chan struct{})}
	go cc.read()
	return cc, nil
}

func (c *cdpConn) read() {
	defer close(c.done)
	for {
		var m cdpMsg
		if err := c.c.ReadJSON(&m); err != nil {
			c.mu.Lock()
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
			c.mu.Unlock()
			return
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch := c.pending[m.ID]
			delete(c.pending, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		} else if m.Method != "" && c.onEvent != nil {
			go c.onEvent(m)
		}
	}
}

func (c *cdpConn) call(session, method string, params any) (json.RawMessage, error) {
	id := atomic.AddInt64(&c.next, 1)
	ch := make(chan cdpMsg, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	msg := map[string]any{"id": id, "method": method, "params": params}
	if params == nil {
		msg["params"] = map[string]any{}
	}
	if session != "" {
		msg["sessionId"] = session
	}
	c.wmu.Lock()
	err := c.c.WriteJSON(msg)
	c.wmu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case m, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("browser closed")
		}
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-c.done:
		// The read loop ended (browser gone); a request registered after it
		// cleared the pending map would otherwise wait the full timeout.
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("browser closed")
	case <-time.After(15 * time.Second):
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("%s: timeout", method)
	}
}

// ---------- device emulation ----------

type emulator struct {
	conn        *cdpConn
	fp          Fingerprint
	ua          map[string]any // Emulation.setUserAgentOverride params
	script      string
	existing    map[string]bool
	starts      []string
	startMu     sync.Mutex
	startTarget string
	net         *fpNet   // port-scan protection / video blocking (nil = off)
	workerPause sync.Map // worker session → chan signalled on Debugger.paused
	workerSess  sync.Map // worker session → true when it patches the worker, false when it only resumes it
	major       int      // kernel's Chrome major from Browser.getVersion (0 = unknown)
	ws          string   // CDP endpoint (UA guard registration, cdp_uaguard.go)
	fpMu        sync.Mutex
	pages       sync.Map // page/iframe session → true (exit watch re-targets them)
}

func (e *emulator) Close() {
	if e != nil && e.ws != "" {
		registerEmuUA(e.ws, nil)
	}
	if e != nil && e.conn != nil {
		e.conn.c.Close()
	}
}

// emuPerf switches emulator features off for the page-load benchmark
// (perf_live_test.go). The zero value is the production behaviour.
// legacySW restores the v0.8.1 worker handling (before/after comparison).
var emuPerf struct{ noWait, noScript, noChild, noWorker, legacySW bool }

func startEmulation(ws string, fp Fingerprint, px *Proxy, startURLs []string) (*emulator, error) {
	e := &emulator{fp: fp, existing: map[string]bool{}, net: newFpNet(fp)}
	for _, u := range startURLs {
		if u = strings.TrimSpace(u); u != "" {
			e.starts = append(e.starts, u)
		}
	}
	conn, err := dialCDP(ws, e.onEvent)
	if err != nil {
		return nil, err
	}
	e.conn = conn
	brands, full := e.kernelBrands()
	// The real kernel version is authoritative: the launch-time guess can miss
	// (wrapper scripts, renamed folders), and UA vs UA-CH must never disagree.
	alignUAMajor(&e.fp, e.major)
	fp = e.fp
	e.ua = uaOverride(fp, brands, full)
	e.script = pageScript(fp, px)
	e.ws = ws
	registerEmuUA(ws, e.ua)

	raw, err := conn.call("", "Target.getTargets", nil)
	if err != nil {
		conn.c.Close()
		return nil, err
	}
	var tl struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfos"`
	}
	_ = json.Unmarshal(raw, &tl)
	for _, t := range tl.TargetInfos {
		if t.Type == "page" {
			e.existing[t.TargetID] = true
		}
	}
	if _, err = conn.call("", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": !emuPerf.noWait, "flatten": true}); err != nil {
		conn.c.Close()
		return nil, err
	}
	// Top-level documents of every tab, including a new tab's first request
	// that is sent before its session attaches, get the emulated headers.
	_, _ = conn.call("", "Fetch.enable", map[string]any{"patterns": []map[string]any{{"urlPattern": "*", "resourceType": "Document", "requestStage": "Request"}}})
	// Extra start pages open as new targets: auto-attach pauses them until emulated.
	go func() {
		time.Sleep(600 * time.Millisecond)
		for i, u := range e.starts {
			if i > 0 {
				_, _ = conn.call("", "Target.createTarget", map[string]any{"url": u})
			}
		}
	}()
	return e, nil
}

// kernelBrands reads the kernel's real UA-CH brand list (Chrome vs Chromium vs
// Edge, and its GREASE entry), so the override never invents a brand set.
func (e *emulator) kernelBrands() ([]map[string]string, []map[string]string) {
	raw, err := e.conn.call("", "Browser.getVersion", nil)
	full := ""
	if err == nil {
		var v struct {
			Product string `json:"product"`
		}
		_ = json.Unmarshal(raw, &v)
		if _, after, ok := strings.Cut(v.Product, "/"); ok {
			full = after
		}
	}
	e.major = majorOf(full)
	// Computed rather than read from a page: about:blank is not a secure
	// context (no navigator.userAgentData), and a fallback list with the wrong
	// GREASE entry disagreed with the kernel's own first-request headers.
	return greaseBrands(e.major, full, uaClaimsChrome(e.fp.UserAgent))
}

// uaOverride builds Emulation.setUserAgentOverride params with UA-CH metadata
// that agrees with the fingerprint (platform, version, model, mobile).
func uaOverride(fp Fingerprint, brands, fullList []map[string]string) map[string]any {
	platform, pver, arch, bitness := "Windows", "15.0.0", "x86", "64"
	switch fp.OS {
	case "windows":
		if fp.OSVersion == "10" {
			pver = "10.0.0"
		} else if fp.PlatformVersion != "" {
			pver = fp.PlatformVersion
		}
	case "macos":
		platform, pver = "macOS", dotted(fp.OSVersion)
		if strings.Contains(fp.WebGLRenderer, "Apple M") {
			arch = "arm"
		}
	case "linux":
		platform, pver = "Linux", "6.8.0"
	case "android":
		platform, pver, arch, bitness = "Android", dotted(fp.OSVersion), "", ""
	case "chromeos":
		platform, pver = "Chrome OS", fp.OSVersion
		if strings.Contains(fp.Platform, "aarch64") || strings.Contains(fp.UserAgent, "aarch64") {
			arch = "arm"
		}
	case "tizen", "webos":
		platform, pver, arch, bitness = "Linux", "", "arm", "32"
	}
	// Keep the brand versions on the kernel's own numbers; the UA's major follows them.
	full := ""
	for _, b := range fullList {
		if !strings.Contains(b["brand"], "Not") {
			full = b["version"]
		}
	}
	meta := map[string]any{
		"brands": brands, "fullVersionList": fullList, "fullVersion": full,
		"platform": platform, "platformVersion": pver, "architecture": arch, "bitness": bitness,
		"model": fp.DeviceModel, "mobile": isMobileType(fp.DeviceType), "wow64": false,
	}
	return map[string]any{
		"userAgent":         fp.UserAgent,
		"acceptLanguage":    acceptLanguage(fp.Languages),
		"platform":          fp.Platform,
		"userAgentMetadata": meta,
	}
}

func dotted(v string) string {
	parts := strings.Split(v, ".")
	for len(parts) < 3 {
		parts = append(parts, "0")
	}
	return strings.Join(parts[:3], ".")
}

// acceptLanguage is the plain language list for the UA override. No q-values:
// Chromium splits this string for navigator.languages verbatim (a ";q=0.9"
// would leak into it) and adds the q-values to the Accept-Language header
// itself, exactly like a real browser's language settings.
func acceptLanguage(langs []string) string {
	out := []string{}
	for _, l := range langs {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, ",")
}

// autoAttachChildren makes a page or iframe session auto-attach (paused) its
// out-of-process iframes and dedicated workers. Service workers are left to
// the browser-level auto-attach: a second, page-level session on a service
// worker has to be released before the worker starts, which also starts it
// before the patch is armed (see the worker case in onEvent).
func autoAttachChildren(c *cdpConn, sid string, wait bool) {
	p := map[string]any{"autoAttach": true, "waitForDebuggerOnStart": wait, "flatten": true,
		"filter": []map[string]any{{"type": "service_worker", "exclude": true}, {"type": "browser", "exclude": true}, {"type": "tab", "exclude": true}, {}}}
	if emuPerf.legacySW {
		delete(p, "filter")
	}
	if _, err := c.call(sid, "Target.setAutoAttach", p); err != nil {
		delete(p, "filter") // kernels without TargetFilter support
		_, _ = c.call(sid, "Target.setAutoAttach", p)
	}
}

// patchWorker runs the page script in a worker before the worker's own code.
// A worker waiting for the debugger has no context to evaluate in yet, so it
// is resumed with an instrumentation breakpoint that pauses right before its
// first script; the patch is evaluated there and the debugger detached again.
func (e *emulator) patchWorker(sid string) {
	c := e.conn
	paused := make(chan struct{}, 1)
	e.workerPause.Store(sid, paused)
	defer e.workerPause.Delete(sid)
	ok := false
	if _, err := c.call(sid, "Debugger.enable", nil); err == nil {
		raw, err := c.call(sid, "Debugger.setInstrumentationBreakpoint", map[string]any{"instrumentation": "beforeScriptExecution"})
		var bp struct {
			BreakpointID string `json:"breakpointId"`
		}
		_ = json.Unmarshal(raw, &bp)
		if err == nil && bp.BreakpointID != "" {
			_, _ = c.call(sid, "Runtime.runIfWaitingForDebugger", nil)
			select {
			case <-paused:
				_, _ = c.call(sid, "Runtime.evaluate", map[string]any{"expression": e.script, "silent": true})
				ok = true
			case <-time.After(3 * time.Second):
			}
			_, _ = c.call(sid, "Debugger.removeBreakpoint", map[string]any{"breakpointId": bp.BreakpointID})
		}
		_, _ = c.call(sid, "Debugger.disable", nil) // also resumes a paused worker
		if ok {
			return
		}
	}
	_, _ = c.call(sid, "Runtime.runIfWaitingForDebugger", nil)
	_, _ = c.call(sid, "Runtime.evaluate", map[string]any{"expression": e.script, "silent": true})
}

func (e *emulator) onEvent(m cdpMsg) {
	if m.Method == "Fetch.requestPaused" && m.Session == "" {
		e.onBrowserFetch(m)
		return
	}
	if m.Method == "Debugger.paused" {
		if ch, ok := e.workerPause.Load(m.Session); ok {
			select {
			case ch.(chan struct{}) <- struct{}{}:
			default:
			}
		}
		return
	}
	if e.net.onEvent(e.conn, m) {
		return
	}
	switch m.Method {
	case "Inspector.targetReloadedAfterCrash":
		// A service worker that was stopped (idle) and starts again keeps its
		// sessions, so no new attachedToTarget arrives: it waits for the
		// debugger on the existing session. Without this the navigation or
		// fetch that woke it up hangs (indefinitely: DevTools disables the
		// service worker start timeouts).
		if patch, ok := e.workerSess.Load(m.Session); ok {
			if patch.(bool) && !emuPerf.noWorker {
				_, _ = e.conn.call(m.Session, "Network.setUserAgentOverride", e.ua)
				e.patchWorker(m.Session)
			} else {
				_, _ = e.conn.call(m.Session, "Runtime.runIfWaitingForDebugger", nil)
			}
		}
		return
	case "Target.detachedFromTarget":
		var d struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(m.Params, &d) == nil {
			e.workerSess.Delete(d.SessionID)
			e.pages.Delete(d.SessionID)
		}
		return
	}
	if m.Method != "Target.attachedToTarget" {
		return
	}
	var ev struct {
		SessionID  string `json:"sessionId"`
		TargetInfo struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			URL      string `json:"url"`
		} `json:"targetInfo"`
		Waiting bool `json:"waitingForDebugger"`
	}
	if json.Unmarshal(m.Params, &ev) != nil {
		return
	}
	sid, c := ev.SessionID, e.conn
	resume := func() {
		if ev.Waiting {
			_, _ = c.call(sid, "Runtime.runIfWaitingForDebugger", nil)
		}
	}
	switch ev.TargetInfo.Type {
	case "page", "iframe":
		if emuPerf.noChild && ev.TargetInfo.Type == "iframe" {
			resume()
			return
		}
		e.pages.Store(sid, true)
		e.emulate(sid, ev.TargetInfo.Type == "page")
		e.net.attach(c, sid, ev.TargetInfo.TargetID, ev.TargetInfo.Type == "page")
		autoAttachChildren(c, sid, !emuPerf.noWait)
		resume()
		if ev.TargetInfo.Type == "page" && ev.Waiting && e.major > 0 && e.major < chromiumLegacyBelow {
			go e.ensureScript(sid)
		}
		// The kernel's initial about:blank tab can register after our getTargets
		// snapshot, so a blank page attaching first counts as the start tab too.
		blank := ev.TargetInfo.URL == "" || ev.TargetInfo.URL == "about:blank"
		if ev.TargetInfo.Type == "page" && (e.existing[ev.TargetInfo.TargetID] || blank) {
			// Pages that were already open loaded before the overrides: load them again.
			// The start tab can attach twice (auto-attach racing the initial
			// target list); the navigation follows that one target until it
			// has left about:blank.
			navigated := false
			e.startMu.Lock()
			if len(e.starts) > 0 && (e.startTarget == "" || (e.startTarget == ev.TargetInfo.TargetID && blank)) {
				e.startTarget = ev.TargetInfo.TargetID
				navigated = true
			}
			e.startMu.Unlock()
			if navigated {
				_, _ = c.call(sid, "Page.navigate", map[string]any{"url": e.starts[0]})
			}
			if !navigated && strings.HasPrefix(ev.TargetInfo.URL, "http") {
				_, _ = c.call(sid, "Page.reload", map[string]any{"ignoreCache": false})
			}
		}
	case "worker", "shared_worker", "service_worker":
		if emuPerf.noWorker {
			e.workerSess.Store(sid, false)
			resume()
			return
		}
		_, _ = c.call(sid, "Network.setUserAgentOverride", e.ua)
		// Service and shared workers also attach to the auto-attach of each
		// page they serve (on kernels that ignore the filter, see
		// autoAttachChildren). Any session's runIfWaitingForDebugger starts
		// the worker and a page-level session must be released before the
		// worker runs at all, so the patch is driven from the browser-level
		// session only and page-level sessions just let go. (Driving it from
		// both left the worker stuck before activation: pages that wait on
		// their service worker never finished loading.)
		if ev.TargetInfo.Type != "worker" && m.Session != "" && !emuPerf.legacySW {
			e.workerSess.Store(sid, false)
			resume()
			return
		}
		if !emuPerf.legacySW {
			e.workerSess.Store(sid, true)
		}
		// Patch the worker before its own script runs so navigator and
		// OffscreenCanvas values match the page's (see patchWorker).
		if ev.Waiting {
			e.patchWorker(sid)
		} else {
			_, _ = c.call(sid, "Runtime.evaluate", map[string]any{"expression": e.script, "silent": true})
		}
	default:
		resume()
	}
}

func (e *emulator) emulate(sid string, top bool) {
	e.fpMu.Lock()
	c, fp := e.conn, e.fp
	e.fpMu.Unlock()
	_, _ = c.call(sid, "Page.enable", nil)
	if !emuPerf.noScript {
		_, _ = c.call(sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": e.script, "runImmediately": true})
	}
	_, _ = c.call(sid, "Emulation.setUserAgentOverride", e.ua)
	_, _ = c.call(sid, "Network.setUserAgentOverride", e.ua)
	if fp.Timezone != "" {
		_, _ = c.call(sid, "Emulation.setTimezoneOverride", map[string]any{"timezoneId": fp.Timezone})
	}
	if l := firstLang(fp.Languages); l != "" {
		_, _ = c.call(sid, "Emulation.setLocaleOverride", map[string]any{"locale": l})
	}
	if fp.Latitude != 0 || fp.Longitude != 0 {
		_, _ = c.call(sid, "Emulation.setGeolocationOverride", map[string]any{"latitude": fp.Latitude, "longitude": fp.Longitude, "accuracy": 30 + float64(fp.NoiseSeed%50)})
	}
	if fp.HardwareConc > 0 {
		_, _ = c.call(sid, "Emulation.setHardwareConcurrencyOverride", map[string]any{"hardwareConcurrency": fp.HardwareConc})
	}
	if fp.MaxTouchPoints > 0 {
		_, _ = c.call(sid, "Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": fp.MaxTouchPoints})
		if isMobileType(fp.DeviceType) || fp.DeviceType == "tablet" {
			_, _ = c.call(sid, "Emulation.setEmitTouchEventsForMouse", map[string]any{"enabled": true, "configuration": "mobile"})
		}
	}
	if top && emulatedViewport(fp.DeviceType) {
		orient := map[string]any{"type": "portraitPrimary", "angle": 0}
		if fp.ScreenWidth > fp.ScreenHeight {
			orient = map[string]any{"type": "landscapePrimary", "angle": 0}
		}
		if fp.DeviceType == "phone" || fp.DeviceType == "foldable" || fp.DeviceType == "tablet" {
			if fp.ScreenWidth > fp.ScreenHeight {
				orient["angle"] = 90
			}
		}
		_, _ = c.call(sid, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": fp.ScreenWidth, "height": fp.ScreenHeight, "deviceScaleFactor": fp.PixelRatio,
			"mobile": fp.DeviceType != "tv", "screenWidth": fp.ScreenWidth, "screenHeight": fp.ScreenHeight,
			"scale": windowFor(fp).scale, "screenOrientation": orient,
		})
	}
}

// pageScript is evaluated in every frame before the page's own scripts. It
// covers what CDP emulation does not: GPU strings, memory, screen (desktops),
// noise, fonts, WebRTC, media devices and battery.
func pageScript(fp Fingerprint, px *Proxy) string {
	cfg := map[string]any{
		"t": normDevType(fp.DeviceType), "os": fp.OS, "vp": emulatedViewport(normDevType(fp.DeviceType)),
		"sw": fp.ScreenWidth, "sh": fp.ScreenHeight, "dpr": fp.PixelRatio, "cd": fp.ColorDepth,
		"hc": fp.HardwareConc, "mem": fp.DeviceMemory, "gv": fp.WebGLVendor, "gr": fp.WebGLRenderer,
		"cn": fp.CanvasNoise, "an": fp.AudioNoise, "wn": fp.WebGLNoise, "rn": fp.ClientRectNoise,
		"seed": fp.NoiseSeed, "rtc": fp.WebRTC, "fonts": fp.Fonts, "dnt": fp.DoNotTrack, "media": fp.HideMedia,
		"cm": fpMode(fp.CanvasMode, fp.CanvasNoise), "wm": fpMode(fp.WebGLImageMode, fp.WebGLNoise),
		"am": fpMode(fp.AudioMode, fp.AudioNoise), "rm": fpMode(fp.ClientRectsMode, fp.ClientRectNoise),
		"md": mediaMode(fp), "mic": clampInt(fp.MediaMics, 0, 8), "spk": clampInt(fp.MediaSpeakers, 0, 8), "cam": clampInt(fp.MediaCameras, 0, 8),
		"sv": fp.SpeechVoices, "gpu": fp.WebGPU, "ps": fp.PortScanProtection, "wl": whitelistJS(fp.ScanWhitelist), "bv": fp.BlockVideo,
		"mida": fp.MediaIDAlias, "plat": fp.Platform,
	}
	if gp, gx := softGLLimits(fp.WebGLRenderer); gp != nil {
		cfg["gp"], cfg["gx"] = gp, gx
	}
	if blk := blockedFonts(fp.Fonts); len(blk) > 0 {
		cfg["fblk"], cfg["fe"] = blk, emptyFontB64
	}
	if cfg["sv"] == "" {
		cfg["sv"] = "real"
	}
	// k: per-launch secret the script uses to recognise itself (so it never
	// patches a context twice) without leaving a global the page could see.
	var kb [9]byte
	_, _ = crand.Read(kb[:])
	cfg["k"] = "gb" + hex.EncodeToString(kb[:])
	if fp.SpeechVoices == "custom" {
		cfg["voices"] = speechVoicesFor(fp.OS, fp.Languages)
	}
	if px != nil && fp.WebRTC == "proxy" {
		cfg["pip"] = px.IP // the proxy's last checked exit IP
	}
	b, _ := json.Marshal(cfg)
	// The sourceURL names our frames in error stacks so clean() can drop them.
	return strings.Replace(pageJS, "__CFG__", string(b), 1) + "\n//# sourceURL=" + cfg["k"].(string) + ".js\n"
}

const pageJS = `(() => {
const C = __CFG__;
// Already patched? Our toString answers the secret key; the native one throws.
try { if (Function.prototype.toString.call(C.k) === C.k) return; } catch (e) {}
let s = (C.seed % 2147483647) || 1;
const rnd = () => (s = s * 16807 % 2147483647) / 2147483647;
const hide = new WeakMap();
const nts = Function.prototype.toString;
// Errors thrown through our hooks must look like the native ones: drop the
// frames of this script (named by its sourceURL) from their stacks.
const SRC = C.k + ".js";
const clean = (e) => { try { const st = e && e.stack; if (typeof st === "string" && st.includes(SRC)) e.stack = st.split("\n").filter(l => !l.includes(SRC)).join("\n"); } catch (x) {} return e; };
// Same-origin frames each run this script with their own "hide" map, so one
// realm's toString would print another realm's hooks as source. The topmost
// reachable realm keeps a registry of every realm's lookup; a function from
// a foreign realm is resolved there (the secret key gates the channel).
const realms = [];
const own = (f) => hide.get(f);
let root = null;
try {
  let w = self;
  for (;;) { let p; try { p = w.parent; if (!p || p === w) break; void p.Function.prototype.toString; } catch (e) { break; } w = p; }
  if (w !== self) root = w.Function.prototype.toString;
} catch (e) {}
const find = (f) => {
  if (root) { try { return root.call(C.k, "find", f); } catch (e) { return undefined; } }
  for (const l of realms) { const v = l(f); if (v !== undefined) return v; }
  return undefined;
};
const pts = { toString() {
  "use strict";
  if (this === C.k) {
    const a = arguments;
    if (a[0] === "reg" && typeof a[1] === "function") realms.push(a[1]);
    else if (a[0] === "find") { for (const l of realms) { const v = l(a[1]); if (v !== undefined) return v; } return undefined; }
    return C.k;
  }
  if (hide.has(this)) return hide.get(this);
  if (typeof this === "function" && !(this instanceof Function)) { const v = find(this); if (v !== undefined) return v; }
  try { return nts.call(this); } catch (e) { throw clean(e); }
} }.toString;
hide.set(pts, "function toString() { [native code] }");
Function.prototype.toString = pts;
if (root) { try { root.call(C.k, "reg", own); } catch (e) { realms.push(own); } } else realms.push(own);
const def = (obj, prop, getter) => {
  const d = Object.getOwnPropertyDescriptor(obj, prop) || {};
  const og = d.get;
  // The native getter still runs first: a wrong "this" (Navigator.prototype.platform,
  // get.call({})) throws "Illegal invocation" exactly like an untouched browser.
  const g = { get [prop]() { if (og) { try { og.call(this); } catch (e) { throw clean(e); } } return getter(); } };
  const fn = Object.getOwnPropertyDescriptor(g, prop).get;
  hide.set(fn, "function get " + prop + "() { [native code] }");
  Object.defineProperty(obj, prop, { get: fn, configurable: true, enumerable: d.enumerable !== false });
};
const wrap = (obj, name, impl) => {
  const orig = obj && obj[name]; if (!orig) return;
  const w = { [name](...a) { try { return impl.call(this, orig, a); } catch (e) { throw clean(e); } } }[name];
  hide.set(w, "function " + name + "() { [native code] }");
  Object.defineProperty(w, "length", { value: orig.length });
  obj[name] = w;
};
const N = (self.Navigator || self.WorkerNavigator).prototype;
if (C.hc) def(N, "hardwareConcurrency", () => C.hc);
// deviceMemory only exists in secure contexts; don't add it elsewhere.
if (C.mem && "deviceMemory" in N) def(N, "deviceMemory", () => C.mem);
def(N, "webdriver", () => false);
// navigator.platform: current kernels ignore the platform of the UA override.
if (C.plat && "platform" in N) def(N, "platform", () => C.plat);
if (C.dnt) def(N, "doNotTrack", () => "1");

// Desktop screen (phones, tablets and TVs get theirs from device emulation)
if (!C.vp && self.Screen && self.window) {
  const S = Screen.prototype, bar = C.os === "windows" ? 48 : C.os === "macos" ? 25 : 0;
  def(S, "width", () => C.sw); def(S, "height", () => C.sh);
  def(S, "availWidth", () => C.sw); def(S, "availHeight", () => C.sh - bar);
  def(S, "colorDepth", () => C.cd); def(S, "pixelDepth", () => C.cd);
  def(window, "devicePixelRatio", () => C.dpr);
}

// Deterministic hash of the seed and a few integers (stable per profile).
const H = (...v) => { let h = C.seed | 0; for (const x of v) { h = Math.imul(h ^ (x | 0), 0x9E3779B1); h ^= h >>> 15; h = Math.imul(h, 0x85EBCA77); h ^= h >>> 13; } return h >>> 0; };
// Accessor override that keeps "this": fn(origGetter) runs with the instance.
const getter = (obj, prop, fn) => {
  const d = obj && Object.getOwnPropertyDescriptor(obj, prop); if (!d || !d.get) return;
  const og = d.get;
  const g = { get [prop]() { try { return fn.call(this, og); } catch (e) { throw clean(e); } } };
  const f = Object.getOwnPropertyDescriptor(g, prop).get;
  hide.set(f, "function get " + prop + "() { [native code] }");
  Object.defineProperty(obj, prop, { get: f, configurable: true, enumerable: d.enumerable });
};
// Fake host objects (media devices, voices): real prototype, values from a WeakMap.
const fakes = new WeakMap();
const fakeProto = (P, props) => { for (const k of props) getter(P, k, function (og) { return fakes.has(this) ? fakes.get(this)[k] : og.call(this); }); };
const mkFake = (P, vals) => { const o = Object.create(P); fakes.set(o, vals); return o; };

// WebGL
const glc = new WeakSet(), twoD = new WeakMap();
if (self.HTMLCanvasElement) wrap(HTMLCanvasElement.prototype, "getContext", function (orig, a) {
  const t = String(a[0]);
  const gl = t === "webgl" || t === "webgl2" || t === "experimental-webgl";
  if (gl && C.wm === "off") return null;
  const r = orig.apply(this, a);
  if (gl && r) glc.add(this);
  if (t === "2d" && r) twoD.set(this, r);
  return r;
});
if (self.OffscreenCanvas && C.cm === "noise") wrap(OffscreenCanvas.prototype, "getContext", function (orig, a) {
  const r = orig.apply(this, a);
  if (String(a[0]) === "2d" && r) twoD.set(this, r);
  return r;
});
if (C.wm === "off" && self.OffscreenCanvas) wrap(OffscreenCanvas.prototype, "getContext", function (orig, a) {
  const t = String(a[0]); if (t === "webgl" || t === "webgl2") return null; return orig.apply(this, a);
});
for (const P of [self.WebGLRenderingContext, self.WebGL2RenderingContext]) {
  if (!P) continue;
  wrap(P.prototype, "getParameter", function (orig, a) {
    // The native call still runs so the GPU strings cost what they cost
    // natively: checkers time thousands of reads, and an instant cached
    // answer (>100 reads/ms) gives the override away.
    if (a[0] === 37445 && C.gv) { orig.apply(this, a); return C.gv; }
    if (a[0] === 37446 && C.gr) { orig.apply(this, a); return C.gr; }
    // gp: limits of the GPU the fingerprint claims, used where the real
    // renderer is a software one (server mode, SwiftShader).
    if (C.gp && C.gp[a[0]] !== undefined) {
      const v = C.gp[a[0]];
      if (!Array.isArray(v)) return v;
      const r = orig.apply(this, a);
      return r instanceof Float32Array ? new Float32Array(v) : new Int32Array(v);
    }
    return orig.apply(this, a);
  });
  if (C.gx) {
    wrap(P.prototype, "getSupportedExtensions", function (orig, a) {
      const r = orig.apply(this, a); return r ? r.filter(x => !C.gx.includes(x)) : r;
    });
    wrap(P.prototype, "getExtension", function (orig, a) {
      return C.gx.includes(String(a[0])) ? null : orig.apply(this, a);
    });
  }
  if (C.wm === "noise") wrap(P.prototype, "readPixels", function (orig, a) {
    const r = orig.apply(this, a); const px = a[6];
    if (px && px.length) for (let i = H(1, 9) % 31; i < px.length; i += 31) if ((i & 3) !== 3) px[i] = px[i] ^ (H(i, 9) & 1);
    return r;
  });
}
// Canvas 2D: noise goes into a copy, keyed by pixel position, so the page's own
// canvas is untouched and every read of the same drawing returns the same image.
const C2 = self.CanvasRenderingContext2D && CanvasRenderingContext2D.prototype;
const gid = C2 && C2.getImageData, pid = C2 && C2.putImageData;
const noiseImg = (img, ox, oy) => {
  const d = img.data, w = img.width;
  for (let i = 0, p = 0; i < d.length; i += 4, p++) {
    if (d[i + 3] !== 255) continue;
    const h = H(ox + p % w, oy + (p / w | 0), 7);
    if (h % 19) continue;
    d[i + (h >>> 8) % 3] ^= 1;
  }
  return img;
};
// noisePut writes the noise into a copy pixel by pixel: only the opaque
// pixels it changes are put back, so semi-transparent edges never go through
// a getImageData/putImageData round trip (premultiplied alpha rounds
// differently on GPU and CPU canvases, and a canvas whose export differs from
// the same drawing on an OffscreenCanvas reads as tampered).
const noisePut = (x, get, put, w, h) => {
  const img = get.call(x, 0, 0, w, h), d = img.data;
  if (w * h > 1 << 20) { put.call(x, noiseImg(img, 0, 0), 0, 0); return; } // big canvases: one put
  const px = new ImageData(1, 1), q = px.data;
  for (let i = 0, p = 0; i < d.length; i += 4, p++) {
    if (d[i + 3] !== 255) continue;
    const hh = H(p % w, p / w | 0, 7);
    if (hh % 19) continue;
    q[0] = d[i]; q[1] = d[i + 1]; q[2] = d[i + 2]; q[3] = 255;
    q[(hh >>> 8) % 3] ^= 1;
    put.call(x, px, p % w, p / w | 0);
  }
};
// noiseInPlace puts the noise on the canvas itself just for the export and
// returns the undo: only opaque pixels change (exact both ways), the rest of
// the bitmap is never copied, so the export is byte-identical to what Chrome
// would write for the same drawing anywhere else (an OffscreenCanvas).
const noiseInPlace = (x, get, put, w, h) => {
  if (!w || !h || w * h > 1 << 20) return null;
  const d = get.call(x, 0, 0, w, h).data, undo = [];
  const px = new ImageData(1, 1), q = px.data;
  for (let i = 0, p = 0; i < d.length; i += 4, p++) {
    if (d[i + 3] !== 255) continue;
    const hh = H(p % w, p / w | 0, 7);
    if (hh % 19) continue;
    undo.push(p, d[i], d[i + 1], d[i + 2]);
    q[0] = d[i]; q[1] = d[i + 1]; q[2] = d[i + 2]; q[3] = 255;
    q[(hh >>> 8) % 3] ^= 1;
    put.call(x, px, p % w, p / w | 0);
  }
  return () => {
    for (let k = 0; k < undo.length; k += 4) {
      q[0] = undo[k + 1]; q[1] = undo[k + 2]; q[2] = undo[k + 3]; q[3] = 255;
      put.call(x, px, undo[k] % w, undo[k] / w | 0);
    }
  };
};
const exportNoised = (cv, get, put, orig, a) => {
  const x = twoD.get(cv); if (!x) return undefined;
  let undo = null;
  try { undo = noiseInPlace(x, get, put, cv.width, cv.height); } catch (e) {}
  if (!undo) return undefined;
  try { return { r: orig.apply(cv, a) }; } finally { undo(); }
};
const copyOf = (cv, noisy) => {
  const w = cv.width, h = cv.height;
  const c = document.createElement("canvas"); c.width = w; c.height = h;
  if (!noisy || !w || !h) return c;
  try {
    const x = c.getContext("2d"); x.drawImage(cv, 0, 0);
    noisePut(x, gid, pid, w, h);
  } catch (e) { return null; }
  return c;
};
const modeOf = (cv) => glc.has(cv) ? (C.wm === "noise" ? "noise" : "real") : C.cm;
if (self.HTMLCanvasElement && gid) for (const name of ["toDataURL", "toBlob"]) {
  wrap(HTMLCanvasElement.prototype, name, function (orig, a) {
    // Anything that is not a real canvas goes to the native method, which
    // throws exactly as it would without the patch.
    if (!(this instanceof HTMLCanvasElement)) return orig.apply(this, a);
    const m = modeOf(this);
    if (m === "real") return orig.apply(this, a);
    if (m === "noise") { const e = exportNoised(this, gid, pid, orig, a); if (e) return e.r; }
    let c = null;
    try { c = copyOf(this, m === "noise"); } catch (e) {}
    return orig.apply(c || this, a);
  });
}
// OffscreenCanvas.convertToBlob reads through a (noised or blank) copy too.
const OC2 = self.OffscreenCanvasRenderingContext2D && OffscreenCanvasRenderingContext2D.prototype;
const ogid = OC2 && OC2.getImageData, opid = OC2 && OC2.putImageData;
if (self.OffscreenCanvas && ogid && C.cm !== "real") wrap(OffscreenCanvas.prototype, "convertToBlob", function (orig, a) {
  if (!(this instanceof OffscreenCanvas)) return orig.apply(this, a);
  if (C.cm === "noise") { const e = exportNoised(this, ogid, opid, orig, a); if (e) return e.r; }
  try {
    const w = this.width, h = this.height, c = new OffscreenCanvas(w, h);
    if (C.cm === "noise" && w && h) { const x = c.getContext("2d"); x.drawImage(this, 0, 0); noisePut(x, ogid, opid, w, h); }
    return orig.apply(c, a);
  } catch (e) { return orig.apply(this, a); }
});
if (C.cm !== "real") {
  for (const P of [C2, self.OffscreenCanvasRenderingContext2D && OffscreenCanvasRenderingContext2D.prototype]) {
    if (!P) continue;
    wrap(P, "getImageData", function (orig, a) {
      if (C.cm === "off") return new ImageData(Math.max(1, Math.abs(a[2] | 0)), Math.max(1, Math.abs(a[3] | 0)));
      return noiseImg(orig.apply(this, a), a[0] | 0, a[1] | 0);
    });
  }
}
// Audio
if (C.am === "off") {
  for (const k of ["AudioContext", "webkitAudioContext", "OfflineAudioContext", "webkitOfflineAudioContext"]) { try { delete self[k]; } catch (e) {} }
} else if (C.am === "noise" && self.AudioBuffer) {
  const done = new WeakSet(), gcd = AudioBuffer.prototype.getChannelData;
  wrap(AudioBuffer.prototype, "getChannelData", function (orig, a) {
    const d = orig.apply(this, a);
    if (!done.has(d)) { done.add(d); const ch = a[0] | 0; for (let i = H(ch, 3) % 50; i < d.length; i += 50) if (d[i] !== 0) d[i] += ((H(i, ch, 3) % 2001) - 1000) * 1e-10; } // silence stays exact silence
    return d;
  });
  wrap(AudioBuffer.prototype, "copyFromChannel", function (orig, a) {
    try { this.getChannelData(a[1] | 0); } catch (e) {}
    return orig.apply(this, a);
  });
}
// Client rects: a small offset per element, the same on every call.
if (C.rm === "noise" && self.Element) {
  const ek = (el) => {
    const s = (el.tagName || "") + "#" + (el.id || "") + "." + (typeof el.className === "string" ? el.className : "") + ":" + ((el.textContent || "").length);
    let h = 0; for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
    return H(h, 5);
  };
  const jit = (r, k) => { const o = ((k % 2001) - 1000) * 1e-7, o2 = (((k >>> 11) % 2001) - 1000) * 1e-7; return new DOMRect(r.x + o, r.y + o2, r.width + o2, r.height + o); };
  wrap(Element.prototype, "getBoundingClientRect", function (orig, a) { return jit(orig.apply(this, a), ek(this)); });
  if (self.Range) wrap(Range.prototype, "getBoundingClientRect", function (orig, a) {
    const n = this.startContainer; return jit(orig.apply(this, a), H(this.startOffset, this.endOffset, (n && n.textContent || "").length));
  });
} else if (C.rm === "off" && self.Element) {
  wrap(Element.prototype, "getBoundingClientRect", function () { return new DOMRect(0, 0, 0, 0); });
}
// WebRTC
if (C.rtc === "disabled") {
  for (const k of ["RTCPeerConnection", "webkitRTCPeerConnection", "RTCDataChannel", "RTCSessionDescription", "RTCIceCandidate"]) { try { delete self[k]; } catch (e) {} }
} else if (C.rtc === "proxy" && C.pip && self.RTCPeerConnection) {
  const P = C.pip;
  const cand = (l) => String(l).replace(/^((?:a=)?candidate:\S+ \d+ \S+ \d+ )(\S+)/i, (m, a, ip) => a + (/\.local$/i.test(ip) ? ip : P))
    .replace(/( raddr )(\S+)/, (m, a, ip) => a + (ip === "0.0.0.0" || ip === "::" ? ip : P));
  const sdp = (s) => typeof s !== "string" ? s : s.split(/\r\n/).map(l => /^a=candidate:/i.test(l) ? cand(l) : l.replace(/^c=IN IP4 (?!0\.0\.0\.0)\S+/, "c=IN IP4 " + P)).join("\r\n");
  if (self.RTCIceCandidate) {
    const I = RTCIceCandidate.prototype;
    getter(I, "candidate", function (og) { const v = og.call(this); return v ? cand(v) : v; });
    getter(I, "address", function (og) { const v = og.call(this); return v && !/\.local$/i.test(v) ? P : v; });
    wrap(I, "toJSON", function (orig, a) { const j = orig.apply(this, a); if (j && j.candidate) j.candidate = cand(j.candidate); return j; });
  }
  if (self.RTCSessionDescription) {
    getter(RTCSessionDescription.prototype, "sdp", function (og) { return sdp(og.call(this)); });
    wrap(RTCSessionDescription.prototype, "toJSON", function (orig, a) { const j = orig.apply(this, a); if (j) j.sdp = sdp(j.sdp); return j; });
  }
  for (const n of ["createOffer", "createAnswer"]) wrap(RTCPeerConnection.prototype, n, function (orig, a) {
    return orig.apply(this, a).then(d => { if (d && typeof d.sdp === "string" && !(d instanceof RTCSessionDescription)) d.sdp = sdp(d.sdp); return d; });
  });
}
// Media devices. Device and group IDs are stable per profile seed and origin
// (like Chrome's own per-origin salt, but tied to the profile seed).
const oh = (() => { let h = 0x811c9dc5; const o = String((self.location && self.location.origin) || ""); for (let i = 0; i < o.length; i++) h = Math.imul(h ^ o.charCodeAt(i), 16777619); return h >>> 0; })();
const shash = (str) => { let h = 0x811c9dc5; for (let i = 0; i < str.length; i++) h = Math.imul(h ^ str.charCodeAt(i), 16777619); return h >>> 0; };
const hex64 = (...k) => { let s = ""; for (let j = 0; j < 8; j++) s += H(oh, ...k, j, 11).toString(16).padStart(8, "0"); return s; };
if (self.MediaDevices && C.md !== "real") {
  let list = [];
  if (C.md === "custom") {
    const MP = self.MediaDeviceInfo && MediaDeviceInfo.prototype, IP = self.InputDeviceInfo ? InputDeviceInfo.prototype : MP;
    if (MP) {
      fakeProto(MP, ["deviceId", "kind", "label", "groupId"]);
      wrap(MP, "toJSON", function (orig, a) { return fakes.has(this) ? Object.assign({}, fakes.get(this)) : orig.apply(this, a); });
      const add = (kind, n, P) => { for (let i = 0; i < n; i++) list.push(mkFake(P, { deviceId: hex64(kind.length * 100 + i), kind, label: "", groupId: hex64(kind.length * 100 + i + 50) })); };
      add("audioinput", C.mic, IP); add("videoinput", C.cam, IP); add("audiooutput", C.spk, MP);
    }
  }
  wrap(MediaDevices.prototype, "enumerateDevices", function () { return Promise.resolve(list.slice()); });
} else if (self.MediaDevices && C.mida && self.MediaDeviceInfo) {
  // Real devices under aliases. "" (no permission yet), "default" and
  // "communications" are not identifying and stay as they are.
  const keep = (id) => !id || id === "default" || id === "communications";
  const back = new Map(), real = new WeakMap();
  const al = (id, salt) => { if (keep(id)) return id; const a = hex64(shash(id), salt); back.set(a, id); return a; };
  const unal = (id) => typeof id === "string" && back.has(id) ? back.get(id) : id;
  const MP = MediaDeviceInfo.prototype, IDI = self.InputDeviceInfo && InputDeviceInfo.prototype;
  fakeProto(MP, ["deviceId", "kind", "label", "groupId"]);
  wrap(MP, "toJSON", function (orig, a) { return fakes.has(this) ? Object.assign({}, fakes.get(this)) : orig.apply(this, a); });
  const fixIds = (o) => { if (o && typeof o === "object") { if ("deviceId" in o) o.deviceId = al(o.deviceId, 1); if ("groupId" in o) o.groupId = al(o.groupId, 2); } return o; };
  if (IDI) wrap(IDI, "getCapabilities", function (orig, a) { return fixIds(orig.apply(real.has(this) ? real.get(this) : this, a)); });
  const ed = MediaDevices.prototype.enumerateDevices;
  const enumAll = (md) => ed.call(md).then(l => l.map(d => {
    const o = mkFake(Object.getPrototypeOf(d), { deviceId: al(d.deviceId, 1), kind: d.kind, label: d.label, groupId: al(d.groupId, 2) });
    real.set(o, d); return o;
  }));
  wrap(MediaDevices.prototype, "enumerateDevices", function (orig, a) { return enumAll(this); });
  // Constraints: translate aliases back to the real IDs (string, array,
  // {exact, ideal} and the advanced list).
  const tv = (v) => typeof v === "string" ? unal(v) : Array.isArray(v) ? v.map(unal) : v && typeof v === "object" ? Object.assign({}, v, "exact" in v ? { exact: tv(v.exact) } : {}, "ideal" in v ? { ideal: tv(v.ideal) } : {}) : v;
  const tset = (c) => { if (!c || typeof c !== "object") return c; const o = Object.assign({}, c); if ("deviceId" in o) o.deviceId = tv(o.deviceId); if ("groupId" in o) o.groupId = tv(o.groupId); if (Array.isArray(o.advanced)) o.advanced = o.advanced.map(tset); return o; };
  const tcon = (c) => { if (!c || typeof c !== "object") return c; const o = Object.assign({}, c); for (const k of ["audio", "video"]) if (o[k] && typeof o[k] === "object") o[k] = tset(o[k]); return o; };
  const ids = (c) => { const out = []; const walk = (v) => { if (typeof v === "string") out.push(v); else if (Array.isArray(v)) v.forEach(walk); else if (v && typeof v === "object") { walk(v.exact); walk(v.ideal); } }; const ws = (x) => { if (x && typeof x === "object") { walk(x.deviceId); walk(x.groupId); (x.advanced || []).forEach(ws); } }; if (c && typeof c === "object") { ws(c.audio); ws(c.video); ws(c); } return out; };
  // An alias saved earlier (e.g. in localStorage) is unknown until the list
  // is read once, so read it first when the request carries one we don't know.
  const ready = (md, c) => ids(c).some(x => !keep(x) && !back.has(x) && /^[0-9a-f]{64}$/.test(x)) ? enumAll(md).catch(() => 0) : Promise.resolve();
  wrap(MediaDevices.prototype, "getUserMedia", function (orig, a) { const md = this; return ready(md, a[0]).then(() => orig.apply(md, [tcon(a[0])].concat(a.slice(1)))); });
  const T = self.MediaStreamTrack && MediaStreamTrack.prototype;
  if (T) {
    for (const n of ["getSettings", "getCapabilities"]) wrap(T, n, function (orig, a) { return fixIds(orig.apply(this, a)); });
    const fw = (v, salt) => typeof v === "string" ? al(v, salt) : Array.isArray(v) ? v.map(x => fw(x, salt)) : v && typeof v === "object" ? Object.assign({}, v, "exact" in v ? { exact: fw(v.exact, salt) } : {}, "ideal" in v ? { ideal: fw(v.ideal, salt) } : {}) : v;
    const fset = (c) => { if (!c || typeof c !== "object") return c; if ("deviceId" in c) c.deviceId = fw(c.deviceId, 1); if ("groupId" in c) c.groupId = fw(c.groupId, 2); if (Array.isArray(c.advanced)) c.advanced.forEach(fset); return c; };
    wrap(T, "getConstraints", function (orig, a) { return fset(orig.apply(this, a)); });
    wrap(T, "applyConstraints", function (orig, a) { return orig.apply(this, [tset(a[0])].concat(a.slice(1))); });
  }
  const HM = self.HTMLMediaElement && HTMLMediaElement.prototype;
  if (HM && HM.setSinkId) {
    wrap(HM, "setSinkId", function (orig, a) { return orig.apply(this, [unal(a[0])].concat(a.slice(1))); });
    getter(HM, "sinkId", function (og) { return al(og.call(this), 1); });
  }
}
// Speech voices
if (self.speechSynthesis && C.sv !== "real") {
  let voices = [];
  const VK = ["voiceURI", "name", "lang", "localService", "default"];
  if (C.sv === "custom" && self.SpeechSynthesisVoice) {
    const VP = SpeechSynthesisVoice.prototype;
    fakeProto(VP, VK);
    voices = (C.voices || []).map(v => mkFake(VP, v));
  } else if (C.sv === "custom") {
    // Some kernels (Chromium 120 and older Linux builds) expose no
    // SpeechSynthesisVoice interface: voices get a private look-alike prototype.
    const VP = {};
    for (const k of VK) {
      const g = { get [k]() { return fakes.has(this) ? fakes.get(this)[k] : undefined; } };
      const f = Object.getOwnPropertyDescriptor(g, k).get;
      hide.set(f, "function get " + k + "() { [native code] }");
      Object.defineProperty(VP, k, { get: f, configurable: true, enumerable: true });
    }
    Object.defineProperty(VP, Symbol.toStringTag, { value: "SpeechSynthesisVoice", configurable: true });
    voices = (C.voices || []).map(v => mkFake(VP, v));
  }
  wrap(Object.getPrototypeOf(speechSynthesis), "getVoices", function () { return voices.slice(); });
}
// WebGPU
if (C.gpu === "off") {
  try { delete Navigator.prototype.gpu; } catch (e) {}
  try { if (self.WorkerNavigator) delete WorkerNavigator.prototype.gpu; } catch (e) {}
  for (const k of Object.getOwnPropertyNames(self)) if (/^GPU[A-Z]/.test(k) || k === "GPU") { try { delete self[k]; } catch (e) {} }
}
// Port-scan protection: WebSockets to local addresses look like closed ports.
if (C.ps && self.WebSocket) {
  const localHost = (h) => { h = h.replace(/^\[|\]$/g, "").toLowerCase(); return h === "localhost" || h.endsWith(".localhost") || /^127\./.test(h) || h === "::1" || h === "0.0.0.0" || h === "::"; };
  if (!localHost(location.hostname)) {
    const WS = WebSocket, wl = new Set(C.wl || []), moved = new WeakMap();
    const W = function WebSocket(url) {
      const protocols = arguments[1];
      if (!new.target) return WS(url, protocols);
      let shown = null;
      try {
        const u = new URL(url, location.href), port = u.port || (u.protocol === "wss:" || u.protocol === "https:" ? "443" : "80"), h = u.hostname.replace(/^\[|\]$/g, "").toLowerCase();
        if (localHost(u.hostname) && !wl.has(port) && !wl.has(h + ":" + port) && !wl.has(h)) { shown = u.href.replace(/^http/, "ws"); url = "ws://127.0.0.1:1/"; }
      } catch (e) {}
      const sock = arguments.length > 1 ? Reflect.construct(WS, [url, protocols], new.target) : Reflect.construct(WS, [url], new.target);
      if (shown) moved.set(sock, shown);
      return sock;
    };
    getter(WS.prototype, "url", function (og) { return moved.has(this) ? moved.get(this) : og.call(this); });
    hide.set(W, "function WebSocket() { [native code] }");
    Object.defineProperty(W, "prototype", { value: WS.prototype, writable: false });
    for (const k of ["CONNECTING", "OPEN", "CLOSING", "CLOSED"]) Object.defineProperty(W, k, { value: WS[k], enumerable: true });
    Object.defineProperty(WS.prototype, "constructor", { value: W, writable: true, configurable: true });
    Object.setPrototypeOf(W, Object.getPrototypeOf(WS));
    Object.defineProperty(self, "WebSocket", { value: W, writable: true, configurable: true, enumerable: false });
  }
}
// Video blocking (network side is done over CDP): videos refuse to play.
if (C.bv && self.HTMLVideoElement) {
  wrap(HTMLMediaElement.prototype, "play", function (orig, a) {
    if (this instanceof HTMLVideoElement) return Promise.reject(new DOMException("play() failed because the user didn't interact with the document first.", "NotAllowedError"));
    return orig.apply(this, a);
  });
}
if (C.fonts && C.fonts.length && self.FontFaceSet) {
  const set = new Set(C.fonts.map(f => f.toLowerCase()));
  wrap(FontFaceSet.prototype, "check", function (orig, a) {
    const real = orig.apply(this, a); // validates "this" and the font string natively
    const m = /(?:\d+px\s+)?["']?([^"',]+)/.exec(a[0] || ""); const fam = m ? m[1].trim().toLowerCase() : "";
    if (["serif", "sans-serif", "monospace", "system-ui"].includes(fam)) return real;
    return set.has(fam);
  });
}
// Fonts installed on this computer but not in the profile's list: an empty
// web font of the same name shadows each one, so element and canvas
// measurement probes fall through to the next family (as if not installed).
// The shadow faces are hidden from document.fonts.
if (C.fblk && C.fblk.length && self.FontFace && self.FontFaceSet) {
  const ours = new WeakSet();
  try {
    const bin = Uint8Array.from(atob(C.fe), c => c.charCodeAt(0));
    const fs = self.document ? document.fonts : self.fonts;
    for (const n of C.fblk) { try { const f = new FontFace(n, bin); ours.add(f); fs.add(f); } catch (e) {} }
    const FS = FontFaceSet.prototype;
    const vis = (set) => { const a = []; for (const f of fsIter.call(set)) if (!ours.has(f)) a.push(f); return a; };
    const fsIter = FS.values;
    wrap(FS, "values", function (orig, a) { return vis(this)[Symbol.iterator](); });
    wrap(FS, "keys", function (orig, a) { return vis(this)[Symbol.iterator](); });
    wrap(FS, "entries", function (orig, a) { return vis(this).map(f => [f, f])[Symbol.iterator](); });
    wrap(FS, "forEach", function (orig, a) { for (const f of vis(this)) a[0].call(a[1], f, f, this); });
    wrap(FS, "has", function (orig, a) { return ours.has(a[0]) ? false : orig.apply(this, a); });
    const vfn = FS.values; try { Object.defineProperty(FS, Symbol.iterator, { value: vfn, configurable: true, writable: true }); } catch (e) {}
    getter(FS, "size", function (og) { return vis(this).length; });
  } catch (e) {}
}
// Storage quota is ~60% of the disk: a small sandbox/VM disk reads as an
// incognito window. Report a disk size that fits the device (stable per profile).
if (self.StorageManager) {
  const port = C.t === "phone" || C.t === "foldable" || C.t === "tablet";
  const disks = port ? [127865454592, 255731957760, 511463915520] : [255953301504, 511101235200, 1000186310656, 2000396234752];
  const quota = Math.floor(disks[H(9173) % disks.length] * 0.6);
  wrap(StorageManager.prototype, "estimate", function (orig, a) {
    return orig.apply(this, a).then(r => { try { if (r && typeof r.quota === "number" && r.quota < quota) r.quota = quota; } catch (e) {} return r; });
  });
  // navigator.webkitTemporaryStorage's class is not exposed as a global.
  let DQ = null; try { DQ = self.navigator && navigator.webkitTemporaryStorage && Object.getPrototypeOf(navigator.webkitTemporaryStorage); } catch (e) {}
  if (DQ && DQ.queryUsageAndQuota) wrap(DQ, "queryUsageAndQuota", function (orig, a) {
    const cb = a[0]; if (typeof cb !== "function") return orig.apply(this, a);
    return orig.call(this, function (u, q) { return cb.call(this, u, Math.max(q, quota)); }, a[1]);
  });
}
// Battery: desktops and TVs are on mains power; portable devices discharge.
if (N.getBattery) {
  const mains = C.t === "desktop" || C.t === "tv";
  const level = mains ? 1 : Math.round((0.35 + rnd() * 0.6) * 100) / 100;
  wrap(N, "getBattery", function (orig, a) {
    return orig.apply(this, a).then(b => {
      try {
        def(b, "charging", () => mains); def(b, "level", () => level);
        def(b, "chargingTime", () => mains ? 0 : Infinity);
        def(b, "dischargingTime", () => mains ? Infinity : Math.round(7200 + level * 20000));
      } catch (e) {}
      return b;
    });
  });
}
})();`
