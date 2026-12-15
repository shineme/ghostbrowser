package main

// NexBrowser kernel ("nexcore"): NexBrowser's custom Chromium, driven only by
// its --fingerprint-* command-line switches (internal/nexcore). No page script
// is injected; CDP stays open for RPA, the syncer and cookie import only.
// Kernels live in a nex-runtime folder with NexBrowser's layout
// (core-libs/<major>, nexcore-libs/<major>), so a NexBrowser install is reused
// as is, and missing kernels download from NexBrowser's own update manifest.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"ghostbrowser/internal/nexcore"
	"ghostbrowser/internal/undetectable"
)

const nexClientVersion = "1.0.0"

// nexRuntimeDir: the setting, else NexBrowser's own nex-runtime, else ours.
func nexRuntimeDir(st Settings) string {
	if d := strings.Trim(strings.TrimSpace(st.NexRuntime), "\""); d != "" {
		return d
	}
	if base, err := os.UserConfigDir(); err == nil && runtime.GOOS == "windows" {
		shared := filepath.Join(base, "NexBrowser", "nex-runtime")
		if fi, e := os.Stat(shared); e == nil && fi.IsDir() {
			return shared
		}
	}
	return filepath.Join(appDataDir(), "nex-runtime")
}

func nexChannel(st Settings) string {
	if st.NexChannel == "nexcore" {
		return "nexcore"
	}
	return "chrome"
}

type nexManager struct {
	mu      sync.Mutex
	km      *nexcore.KernelManager
	root    string
	prog    NexProgress
	cancel  context.CancelFunc
	emit    func(NexProgress)
	running map[string]string // profile id -> kernel dir
}

// NexProgress is the download state shown on the settings card.
type NexProgress struct {
	Running  bool    `json:"running"`
	CoreType string  `json:"coreType"`
	Major    string  `json:"major"`
	Stage    string  `json:"stage"` // downloading | extracting | installing | done | error | cancelled
	Pct      float64 `json:"pct"`
	Done     int64   `json:"done"`
	Total    int64   `json:"total"`
	Mirror   string  `json:"mirror,omitempty"`
	Error    string  `json:"error,omitempty"`
}

var nexMgr = &nexManager{running: map[string]string{}}

func init() {
	nexcore.FileVersionFunc = func(exe string) string { return chromeFullFrom(filepath.Dir(exe)) }
}

// manager returns the kernel manager for the runtime dir in st (rebuilt when it changes).
func (m *nexManager) manager(st Settings) *nexcore.KernelManager {
	root := nexRuntimeDir(st)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.km == nil || m.root != root {
		m.km = nexcore.NewKernelManager(nexcore.Paths{Runtime: root, Tmp: filepath.Join(root, ".ghost-tmp")})
		m.root = root
		m.km.OnMirror = func(u string) {
			if i := strings.Index(u, "://"); i >= 0 {
				u = u[i+3:]
			}
			if i := strings.IndexByte(u, '/'); i > 0 {
				u = u[:i]
			}
			m.mu.Lock()
			m.prog.Mirror = u
			m.mu.Unlock()
		}
		m.km.OnProgress = func(major string, pct float64, stage string, done, total int64) {
			m.mu.Lock()
			m.prog.Major, m.prog.Pct, m.prog.Stage, m.prog.Done, m.prog.Total = major, pct, stage, done, total
			p, emit := m.prog, m.emit
			m.mu.Unlock()
			if emit != nil {
				emit(p)
			}
		}
	}
	return m.km
}

func (m *nexManager) snapshot() NexProgress { m.mu.Lock(); defer m.mu.Unlock(); return m.prog }

func (m *nexManager) runningDirs() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	for id, d := range m.running {
		if _, ok := runReg.get(id); ok {
			out[d] = true
		}
	}
	return out
}

// NexKernelRow is one kernel on the settings card.
type NexKernelRow struct {
	nexcore.KernelStatus
	InUse bool `json:"inUse"`
}

// NexKernelState is everything the settings card shows.
type NexKernelState struct {
	Runtime     string         `json:"runtime"`
	RuntimeAuto bool           `json:"runtimeAuto"`
	Channel     string         `json:"channel"`
	Major       string         `json:"major"`   // chosen major ("" = newest installed)
	Active      string         `json:"active"`  // major launches will use now
	Version     string         `json:"version"` // its full version
	Kernels     []NexKernelRow `json:"kernels"`
	BelowLine   bool           `json:"belowLine"` // active major is under the mandatory line
	Line        string         `json:"line,omitempty"`
	Online      bool           `json:"online"`
	Error       string         `json:"error,omitempty"`
	Progress    NexProgress    `json:"progress"`
}

func (s *Store) nexState(ctx context.Context, online bool) NexKernelState {
	st := s.GetSettings()
	km := nexMgr.manager(st)
	out := NexKernelState{Runtime: nexRuntimeDir(st), RuntimeAuto: strings.TrimSpace(st.NexRuntime) == "", Channel: nexChannel(st), Major: st.NexMajor, Progress: nexMgr.snapshot()}
	var list []nexcore.KernelStatus
	if online {
		l, err := km.Status(ctx, nexClientVersion, nil)
		list = l
		if m, e := km.FetchManifest(ctx, nexClientVersion, nil); e == nil {
			out.Online = true
			if out.Active = s.nexActiveMajor(st); out.Active != "" {
				out.BelowLine, out.Line = nexcore.IsMandatoryUpgrade(out.Active, m.CoresFor(out.Channel))
			}
		} else if err == nil {
			out.Error = e.Error()
		}
	} else {
		list = km.InstalledKernels()
	}
	if out.Active == "" {
		out.Active = s.nexActiveMajor(st)
	}
	if out.Active != "" {
		if _, exe, err := km.Resolve(out.Channel, out.Active); err == nil {
			out.Version = kernelVersion(exe)
		}
	}
	busy := nexMgr.runningDirs()
	for _, k := range list {
		out.Kernels = append(out.Kernels, NexKernelRow{KernelStatus: k, InUse: k.Installed && busy[k.Dir]})
	}
	return out
}

// nexActiveMajor: the chosen major when installed, else the newest installed.
func (s *Store) nexActiveMajor(st Settings) string {
	km := nexMgr.manager(st)
	ch := nexChannel(st)
	if st.NexMajor != "" {
		if _, _, err := km.Resolve(ch, st.NexMajor); err == nil {
			return st.NexMajor
		}
	}
	return km.PreferredMajor(ch)
}

// nexDownload installs one kernel from NexBrowser's manifest in the background.
func (s *Store) nexDownload(coreType, major string) (NexProgress, error) {
	st := s.GetSettings()
	km := nexMgr.manager(st)
	nexMgr.mu.Lock()
	if nexMgr.prog.Running {
		nexMgr.mu.Unlock()
		return NexProgress{}, fmt.Errorf("已有内核正在下载")
	}
	nexMgr.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	m, err := km.FetchManifest(ctx, nexClientVersion, nil)
	cancel()
	if err != nil {
		return NexProgress{}, fmt.Errorf("读取 NexBrowser 内核清单失败：%w", err)
	}
	var entry *nexcore.CoreEntry
	for _, c := range m.CoresFor(coreType) {
		if c.Major() == major && (c.OS == "" || strings.EqualFold(c.OS, "Windows")) {
			c := c
			entry = &c
			break
		}
	}
	if entry == nil {
		return NexProgress{}, fmt.Errorf("清单里没有 %s 通道的 %s 版本", coreType, major)
	}
	dctx, dcancel := context.WithCancel(context.Background())
	nexMgr.mu.Lock()
	nexMgr.prog = NexProgress{Running: true, CoreType: coreType, Major: major, Stage: "downloading"}
	nexMgr.cancel = dcancel
	p := nexMgr.prog
	nexMgr.mu.Unlock()
	go func() {
		_, err := km.Download(dctx, *entry, true)
		km.InvalidateCache()
		nexMgr.mu.Lock()
		nexMgr.prog.Running = false
		switch {
		case err == nil:
			nexMgr.prog.Stage, nexMgr.prog.Pct = "done", 100
		case dctx.Err() != nil:
			nexMgr.prog.Stage, nexMgr.prog.Error = "cancelled", "已取消"
		default:
			nexMgr.prog.Stage, nexMgr.prog.Error = "error", err.Error()
		}
		nexMgr.cancel = nil
		fin, emit := nexMgr.prog, nexMgr.emit
		nexMgr.mu.Unlock()
		dcancel()
		if emit != nil {
			emit(fin)
		}
	}()
	return p, nil
}

func (s *Store) nexCancel() {
	nexMgr.mu.Lock()
	c := nexMgr.cancel
	nexMgr.mu.Unlock()
	if c != nil {
		c()
	}
}

func (s *Store) nexDelete(coreType, major string) error {
	km := nexMgr.manager(s.GetSettings())
	if err := km.DeleteKernel(coreType, major, nexMgr.runningDirs()); err != nil {
		return err
	}
	km.InvalidateCache()
	return nil
}

// ---- fingerprint -> kernel switches ----

// nexSpec maps a profile's fingerprint onto the kernel's switches.
func nexSpec(p *Profile, fp Fingerprint, st Settings, fullVersion string, major int, exitIP string) nexcore.Spec {
	win := fp.OS != "macos"
	sp := nexcore.Spec{
		Seed:        nexcore.SeedFrom(fp.NoiseSeed),
		Platform:    "windows",
		Cores:       fp.HardwareConc,
		MemoryGB:    fp.DeviceMemory,
		ScreenW:     fp.ScreenWidth,
		ScreenH:     fp.ScreenHeight,
		TouchPoints: fp.MaxTouchPoints,
		Timezone:    nexcore.KernelTZ(fp.Timezone),
		Locale:      firstLang(fp.Languages),
		KernelMajor: major,
	}
	if fullVersion == "" && major > 0 {
		fullVersion = strconv.Itoa(major) + ".0.0.0"
	}
	sp.BrandVersion = fullVersion
	if win {
		sp.PlatformVersion = "15.0.0"
		if fp.OSVersion == "10" {
			sp.PlatformVersion = "10.0.0"
		} else if fp.PlatformVersion != "" {
			sp.PlatformVersion = fp.PlatformVersion
		}
	} else {
		sp.Platform, sp.PlatformVersion = "macos", dotted(fp.OSVersion)
	}
	if r := strings.TrimSpace(fp.WebGLRenderer); r != "" {
		if !st.NexDriverVer {
			r = nexcore.StripDriver(r)
		}
		sp.GPURenderer = r
		sp.GPUVendor = nexcore.VendorOf(fp.WebGLVendor, r)
	}
	sp.StorageQuotaGB = fp.NexStorageQuota
	if sp.StorageQuotaGB <= 0 {
		sp.StorageQuotaGB = 64 + sp.Seed%96
	}
	if win {
		sp.TaskbarHeight = fp.NexTaskbarHeight
		if sp.TaskbarHeight <= 0 {
			sp.TaskbarHeight = 48
		}
		sp.SapiVoices = fp.NexSapiVoices == nil || *fp.NexSapiVoices
		sp.FontMetrics = fp.NexFontMetrics == nil || *fp.NexFontMetrics
	}
	if fp.WebRTC == "proxy" && exitIP != "" {
		sp.WebRTCIP = exitIP
	}
	sp.SearchEngine = strings.TrimSpace(st.NexSearchEngine)
	return sp
}

// nexArgs is the full command line before the start URL. Shared by the launch
// and the 预览命令行 button.
func (s *Store) nexArgs(p *Profile, fp Fingerprint, px *Proxy, st Settings, fullVersion string, port int, relayURL string) (args, rejected []string) {
	major := majorOf(fullVersion)
	exitIP := ""
	if px != nil {
		exitIP = px.IP
	}
	args = []string{
		"--user-data-dir=" + s.ProfileDir(p.ID),
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-allow-origins=http://127.0.0.1",
		"--no-first-run", "--no-default-browser-check", "--disable-sync",
		"--disable-features=Translate,MediaRouter" + remoteFeatures(),
		"--lang=" + firstLang(fp.Languages),
	}
	args = append(args, nexSpec(p, fp, st, fullVersion, major, exitIP).Flags()...)
	if fp.NexUAMode == "custom" && strings.TrimSpace(fp.UserAgent) != "" {
		args = append(args, "--user-agent="+fp.UserAgent)
	}
	args = append(args, launchFlags(fp)...)
	args = append(args, remoteFlags()...)
	switch {
	case fp.WebRTC == "disabled":
		args = append(args, "--force-webrtc-ip-handling-policy=disable_non_proxied_udp")
	case fp.WebRTC == "proxy" && px != nil && exitIP == "":
		// exit IP unknown: keep WebRTC on the proxy rather than leak the real IP
		args = append(args, "--force-webrtc-ip-handling-policy=disable_non_proxied_udp")
	}
	args = withExtensionArgs(args, extensionDirs(p))
	if px != nil && px.Type != "none" && px.Host != "" {
		if relayURL != "" {
			args = append(args, "--proxy-server="+relayURL)
		} else {
			scheme := px.Type
			if scheme == "https" {
				scheme = "http"
			}
			args = append(args, fmt.Sprintf("--proxy-server=%s://%s:%d", scheme, px.Host, px.Port))
		}
	}
	userArgs, rejected := parseStartupParams(fp.StartupParameters)
	return mergeFlags(append(args, userArgs...)), rejected
}

func (s *Store) nexKernel(st Settings) (dir, exe, full string, err error) {
	km := nexMgr.manager(st)
	major := s.nexActiveMajor(st)
	if major == "" {
		return "", "", "", fmt.Errorf("没有找到 NexBrowser 内核：请在「设置 → NexBrowser 内核」一键下载，或选择已安装 NexBrowser 的 nex-runtime 目录")
	}
	dir, exe, err = km.Resolve(nexChannel(st), major)
	if err != nil {
		return "", "", "", fmt.Errorf("NexBrowser 内核 %s/%s 不可用：%w", nexChannel(st), major, err)
	}
	return dir, exe, kernelVersion(exe), nil
}

// nexFP prepares the fingerprint a launch or preview uses.
func (s *Store) nexFP(p *Profile, px *Proxy, full string) (Fingerprint, error) {
	fp, err := s.matchFP(p.Fingerprint, px)
	if err != nil {
		return fp, err
	}
	fp.DeviceType = normDevType(fp.DeviceType)
	fp.NoiseSeed = effectiveSeed(p.ID, fp.NoiseSeed, fp.RandomFingerprintOnLaunch)
	if m := majorOf(full); m > 0 {
		alignUAMajor(&fp, m)
	}
	fp.Timezone = nexcore.KernelTZ(fp.Timezone)
	return fp, nil
}

// nexAutoMajor picks what a launch installs when no kernel is present:
// the chosen version if the manifest lists it, else the highest mandatory one, else the highest.
func nexAutoMajor(st Settings, cores []nexcore.CoreEntry) string {
	best, bestN, mand, mandN := "", 0, "", 0
	for _, c := range cores {
		if c.OS != "" && !strings.EqualFold(c.OS, "Windows") {
			continue
		}
		mj := c.Major()
		if st.NexMajor != "" && mj == st.NexMajor {
			return mj
		}
		n, err := strconv.Atoi(mj)
		if err != nil {
			continue
		}
		if n > bestN {
			best, bestN = mj, n
		}
		if c.Mandatory() && n > mandN {
			mand, mandN = mj, n
		}
	}
	if mand != "" {
		return mand
	}
	return best
}

// nexAutoNotify tells the UI a launch started an automatic kernel download.
var nexAutoNotify func(msg string)

// nexAutoInstall downloads a kernel for a launch that found none, and waits for it.
func (s *Store) nexAutoInstall(st Settings) error {
	nexMgr.mu.Lock()
	busy := nexMgr.prog.Running
	nexMgr.mu.Unlock()
	if !busy {
		km := nexMgr.manager(st)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		m, err := km.FetchManifest(ctx, nexClientVersion, nil)
		cancel()
		if err != nil {
			return fmt.Errorf("没有 NexBrowser 内核，自动下载时读取官方清单失败：%w", err)
		}
		major := nexAutoMajor(st, m.CoresFor(nexChannel(st)))
		if major == "" {
			return fmt.Errorf("没有 NexBrowser 内核，官方清单里也没有可用的 %s 版本", nexChannel(st))
		}
		if _, err := s.nexDownload(nexChannel(st), major); err != nil && !strings.Contains(err.Error(), "正在下载") {
			return err
		}
		if nexAutoNotify != nil {
			nexAutoNotify(fmt.Sprintf("首次使用 NexBrowser 内核，正在自动下载 %s %s，完成后自动启动（进度见「设置 → 浏览器内核 → NexBrowser」）", map[string]string{"chrome": "Chrome", "nexcore": "NexCore"}[nexChannel(st)], major))
		}
	}
	deadline := time.Now().Add(30 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(time.Second)
		nexMgr.mu.Lock()
		pr := nexMgr.prog
		nexMgr.mu.Unlock()
		if pr.Running {
			continue
		}
		if pr.Stage == "done" {
			return nil
		}
		if pr.Error != "" {
			return fmt.Errorf("自动下载 NexBrowser 内核失败：%s", pr.Error)
		}
		return nil
	}
	return fmt.Errorf("自动下载 NexBrowser 内核超时，请在设置里查看进度")
}

func (s *Store) launchNex(p *Profile, st Settings) (*RunState, error) {
	dir, exe, full, err := s.nexKernel(st)
	if err != nil && s.nexActiveMajor(st) == "" {
		if aerr := s.nexAutoInstall(st); aerr != nil {
			return nil, aerr
		}
		dir, exe, full, err = s.nexKernel(st)
	}
	if err != nil {
		return nil, err
	}
	px, err := s.launchProxy(p)
	if err != nil {
		return nil, err
	}
	fp, err := s.nexFP(p, px, full)
	if err != nil {
		return nil, err
	}
	if !st.NexDriverVer {
		fp.WebGLRenderer = nexcore.StripDriver(fp.WebGLRenderer)
	}
	s.noteFpExpect(p, fp, "nexcore")

	userDir := s.ProfileDir(p.ID)
	_ = os.MkdirAll(userDir, 0o755)
	exitIP := ""
	if px != nil {
		exitIP = px.IP
	}
	if err := writeChromiumPrefs(userDir, fp, px, fp.WebRTC == "proxy" && exitIP != ""); err != nil {
		return nil, fmt.Errorf("写入内核配置失败（WebRTC 防泄漏无法保证），已取消启动：%w", err)
	}
	var relay *undetectable.Relay
	relayURL := ""
	if px != nil && px.Type != "none" && px.Host != "" {
		pu := px.URL()
		if undetectable.NeedsRelay(pu.String()) {
			if relay, err = undetectable.StartRelay(pu.String()); err != nil {
				return nil, fmt.Errorf("代理中转启动失败：%w", err)
			}
			relayURL = relay.URL()
		}
	}
	port := freePort()
	args, rejected := s.nexArgs(p, fp, px, st, full, port, relayURL)
	// No page script to arm first, so the start pages open straight from the command line.
	if urls := nonEmpty(p.StartURLs...); len(urls) > 0 {
		args = append(args, urls...)
	} else {
		args = append(args, "about:blank")
	}

	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	logPath := filepath.Join(userDir, "launch.log")
	logf, _ := os.Create(logPath)
	if logf != nil {
		fmt.Fprintf(logf, "kernel: %s (NexBrowser %s)\nargs: %q\n\n", exe, full, args)
		if len(rejected) > 0 {
			fmt.Fprintf(logf, "ignored start-up parameters: %q\n\n", rejected)
		}
		cmd.Stdout, cmd.Stderr = logf, logf
	}
	if err := cmd.Start(); err != nil {
		relay.Close()
		if logf != nil {
			logf.Close()
		}
		return nil, fmt.Errorf("无法启动 NexBrowser 内核 %s: %w", exe, err)
	}
	rs := &RunState{ProfileID: p.ID, PID: cmd.Process.Pid, DebugPort: port, Started: time.Now().Unix(), Kernel: "nexcore"}
	exited := make(chan error, 1)
	runReg.add(p.ID, rs, cmd)
	nexMgr.mu.Lock()
	nexMgr.running[p.ID] = dir
	nexMgr.mu.Unlock()
	go func() {
		err := cmd.Wait()
		runReg.remove(p.ID)
		relay.Close()
		nexMgr.mu.Lock()
		delete(nexMgr.running, p.ID)
		nexMgr.mu.Unlock()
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
		return nil, fmt.Errorf("浏览器启动后立即退出（%v）。内核：%s。若该环境已经打开，请先关闭它的窗口%s", err, exe, logTail(logPath))
	}
	if ws == "" {
		runReg.stop(p.ID)
		return nil, fmt.Errorf("浏览器 20 秒内没有打开调试端口，已终止。内核：%s%s", exe, logTail(logPath))
	}
	rs.WSURL = ws
	runReg.setCleanup(p.ID, func() { relay.Close() })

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

// PreviewLaunchArgs computes the kernel command line for a profile without
// starting anything (proxy credentials are masked).
func (s *Store) PreviewLaunchArgs(p Profile) ([]string, error) {
	st := s.GetSettings()
	if !p.useNex() {
		return nil, fmt.Errorf("命令行预览目前只支持 NexBrowser 内核")
	}
	_, exe, full, err := s.nexKernel(st)
	if err != nil {
		return nil, err
	}
	var px *Proxy
	if p.InlineProxy != nil && p.InlineProxy.Host != "" {
		c := *p.InlineProxy
		px = &c
	} else if p.ProxyID != "" {
		if v, ok := s.GetProxy(p.ProxyID); ok {
			c := *v
			px = &c
		}
	}
	fp := p.Fingerprint
	fp.NoiseSeed = effectiveSeed(p.ID, fp.NoiseSeed, false)
	if m := majorOf(full); m > 0 {
		alignUAMajor(&fp, m)
	}
	fp.Timezone = nexcore.KernelTZ(fp.Timezone)
	relayURL := ""
	if px != nil && px.User != "" {
		relayURL = "http://127.0.0.1:<中转端口>"
	}
	args, _ := s.nexArgs(&p, fp, px, st, full, 0, relayURL)
	return append([]string{exe}, args...), nil
}

// ---- fingerprints for NexBrowser profiles ----

// NexMajor is the Chrome major new NexBrowser profiles follow.
func (s *Store) nexUAMajor() string {
	st := s.GetSettings()
	if _, _, full, err := s.nexKernel(st); err == nil {
		if m := majorOf(full); m > 0 {
			return strconv.Itoa(m)
		}
	}
	if m := s.nexActiveMajor(st); m != "" {
		return m
	}
	return "141"
}

// nexFingerprint makes a fresh Windows / macOS desktop fingerprint for the
// NexBrowser kernel: Windows GPUs come from the kernel-verified pool, and the
// screen follows the GPU's era (no 4K / ultrawide on a 2016 card).
func (s *Store) nexFingerprint(devType, osName string) Fingerprint {
	if osName != "macos" {
		osName = "windows"
	}
	if devType != "laptop" {
		devType = "desktop"
	}
	fp := GenerateTyped(devType, osName, s.nexUAMajor())
	if osName == "windows" {
		nexPickGPU(&fp, s.GetSettings().NexDriverVer)
	}
	return fp
}

func nexPickGPU(fp *Fingerprint, withDriver bool) {
	pool := nexcore.Pool(withDriver)
	if len(pool) == 0 {
		return
	}
	laptop := fp.DeviceType == "laptop"
	cands := pool[:0:0]
	for _, e := range pool {
		isLap := strings.Contains(e.Model, "Laptop") || strings.Contains(e.Model, "Iris") || (e.Vendor == "Intel" && !strings.Contains(e.Model, "Arc"))
		if laptop == isLap || (!laptop && e.Vendor == "Intel") {
			cands = append(cands, e)
		}
	}
	if len(cands) == 0 {
		cands = pool
	}
	e := cands[int(uint64(time.Now().UnixNano())%uint64(len(cands)))]
	fp.WebGLVendor = "Google Inc. (" + e.Vendor + ")"
	fp.WebGLRenderer = e.Angle
	if e.ReleaseY > 0 && e.ReleaseY < 2019 && (fp.ScreenWidth > 2560 || fp.ScreenWidth*9 > fp.ScreenHeight*21) {
		fp.ScreenWidth, fp.ScreenHeight = 1920, 1080
	}
}

// NexGPU is one entry of the GPU picker.
type NexGPU struct {
	Vendor   string `json:"vendor"`
	Renderer string `json:"renderer"`
	Model    string `json:"model"`
	PCI      string `json:"pci"`
	Year     int    `json:"year"`
}

func (s *Store) nexGPUs() []NexGPU {
	out := []NexGPU{}
	for _, e := range nexcore.Pool(s.GetSettings().NexDriverVer) {
		out = append(out, NexGPU{Vendor: "Google Inc. (" + e.Vendor + ")", Renderer: e.Angle, Model: e.Model, PCI: e.PCIID, Year: e.ReleaseY})
	}
	return out
}
