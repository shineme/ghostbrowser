package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type App struct {
	ctx   context.Context
	store *Store
	auto  *autoSyncer
}

func NewApp() *App { return &App{} }

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.store = NewStore()
	userLib.open(a.store.dir)
	env.emit = func(s EnvStatus) { wruntime.EventsEmit(a.ctx, "env:setup", s) }
	nexMgr.mu.Lock()
	nexMgr.emit = func(p NexProgress) { wruntime.EventsEmit(a.ctx, "nex:kernel", p) }
	nexMgr.mu.Unlock()
	nexAutoNotify = func(msg string) { wruntime.EventsEmit(a.ctx, "nex:auto", msg) }
	vaultSt.init(a.store.dir)
	hwPoolEnabled = func() bool { return !a.store.GetSettings().HWPoolOff }
	hwUsedSignatures = func() map[string]int {
		m := map[string]int{}
		for _, p := range a.store.ListProfiles() {
			if s := fpHWSignature(p.Fingerprint); s != "" {
				m[s]++
			}
		}
		return m
	}
	// The EXE ships alone: install the custom Chromium and fingerprint kit on
	// first run, then point the store at whatever ended up on disk.
	st := applyToSettings(a.store.GetSettings())
	if st.KernelPath != a.store.GetSettings().KernelPath || st.UndetectableKit != a.store.GetSettings().UndetectableKit {
		a.store.PutSettings(st)
	}
	go func() {
		env.Ensure(false)
		a.store.PutSettings(applyToSettings(a.store.GetSettings()))
	}()
	a.store.onTransfer = func(e TransferEvent) { wruntime.EventsEmit(a.ctx, "sync:progress", e) }
	a.store.onExitChange = func(e ExitChange) { wruntime.EventsEmit(a.ctx, "profile:exit-changed", e) }
	globalAuto = &autoSyncer{s: a.store, busy: map[string]bool{}, emit: func(e SyncEvent) { wruntime.EventsEmit(a.ctx, "sync:event", e) }}
	runReg.onExit = func(id string) {
		wruntime.EventsEmit(a.ctx, "profile:exit", id)
		globalAuto.AfterExit(id)
	}
	runReg.beforeStop = func(id, ws string) { _ = snapshotSession(a.store.ProfileDir(id), a.store.GetSettings().DeviceID, ws) }
	a.auto = globalAuto
	api.start(a.store)
	remote.restart(a.store)
	tunnel.sync(a.store)
	if err := mcpSrv.start(a.store, false); err != nil {
		println("mcp:", err.Error())
	}
	// Server-first reconcile on start-up, off the UI thread.
	go func() {
		time.Sleep(800 * time.Millisecond)
		a.auto.Reconcile()
		go a.auto.WatchDeletes()
		go a.watchShares()
		a.auto.WatchGlobal()
	}()
	go a.proxyHealthLoop()
	go a.subscriptionLoop() // proxy subscriptions: auto-update (subscription.go)
	a.appShellStartup()
	a.linksStartup() // default browser: route queued links once everything is up
}

// ---------- profiles ----------

func (a *App) ListProfiles() []Profile { return a.store.ListProfiles() }

func (a *App) SaveProfile(p Profile) (Profile, error) {
	if old, ok := a.store.GetProfile(p.ID); ok && old.ShareID != "" { // share: received copies are read-only
		return *old, fmt.Errorf("这是「%s」共享给你的环境，配置为只读", old.SharedFrom)
	}
	act := "profile.edit"
	if p.ID == "" {
		act = "profile.create"
	}
	out, err := a.saveProfile(p)
	id, name := out.ID, out.Name
	if err != nil {
		id, name = p.ID, p.Name
	}
	a.store.auditNamed("ui", act, id, name, err, "")
	return out, err
}

func (a *App) saveProfile(p Profile) (Profile, error) {
	if p.Fingerprint.UserAgent == "" && needsOpenKernel(p.Fingerprint) {
		p.Fingerprint = GenerateTyped(p.Fingerprint.DeviceType, p.Fingerprint.OS, a.ChromiumMajor())
	}
	if p.useFirefox() { // Firefox kernel: desktop only, no native template
		p.Native = nil
		if t := p.Fingerprint.DeviceType; t != "" && t != "desktop" && t != "laptop" {
			p.Fingerprint.DeviceType = "desktop"
		}
		return a.store.PutProfile(p), nil
	}
	if p.Kernel == "nexcore" && nexOK(p.Fingerprint) { // NexBrowser kernel: switches only, no native template
		p.Native = nil
		if p.Fingerprint.UserAgent == "" {
			p.Fingerprint = a.store.nexFingerprint(p.Fingerprint.DeviceType, p.Fingerprint.OS)
		}
		return a.store.PutProfile(p), nil
	}
	if p.Kernel == "nexcore" { // phones, tablets, Linux…: the open-source kernel
		p.Kernel = "chromium"
	}
	chromium := p.useChromium()
	if chromium {
		if needsOpenKernel(p.Fingerprint) {
			p.Kernel = "chromium"
		}
		return a.store.PutProfile(p), nil
	}
	if a.store.GetSettings().KernelMode == "undetectable" && p.Native == nil {
		if n, fp, err := a.store.nativePreset(""); err == nil {
			p.Native = n
			if p.Fingerprint.UserAgent == "" {
				p.Fingerprint = fp
			}
		}
	}
	if p.Fingerprint.UserAgent == "" {
		p.Fingerprint = GenerateFingerprint(a.store.GetSettings().DefaultOS, a.KernelMajor())
	}
	if a.store.GetSettings().KernelMode == "undetectable" {
		if p.ID == "" {
			p.ID = newID()
			p.CreatedAt = time.Now().Unix()
		}
		if _, err := a.store.nativeSpec(&p, a.store.GetSettings()); err != nil {
			return Profile{}, err
		}
	}
	return a.store.PutProfile(p), nil
}

// DeleteProfiles deletes profiles on this device only (cloud copies stay and
// are not downloaded again). See DeleteProfilesMode for cloud deletion.
func (a *App) DeleteProfiles(ids []string) {
	a.syncer().DeleteProfiles("ui", ids, "local", false)
}

// CreateProfiles creates count desktop profiles named prefix-N with fresh fingerprints.
func (a *App) CreateProfiles(prefix, osName string, count int, proxyID, group string) []Profile {
	return a.CreateTypedProfiles(prefix, "desktop", osName, count, proxyID, group)
}

// CreateTypedProfiles creates count profiles of one device type (desktop, phone, tablet, ...).
func (a *App) CreateTypedProfiles(prefix, devType, osName string, count int, proxyID, group string) []Profile {
	out := []Profile{}
	if count < 1 {
		count = 1
	}
	for i := 1; i <= count; i++ {
		name := prefix
		if count > 1 {
			name = prefix + "-" + itoa(i)
		}
		p := Profile{Name: name, Group: group, ProxyID: proxyID, Storage: "local"}
		p.Fingerprint = a.NewDeviceFingerprint(devType, osName)
		if needsOpenKernel(p.Fingerprint) {
			p.Kernel = "chromium"
		} else if a.store.GetSettings().KernelMode == "undetectable" {
			if n, fp, e := a.store.nativePreset(""); e == nil {
				p.Native = n
				p.Fingerprint = fp
			}
		}
		np := a.store.PutProfile(p)
		a.store.auditNamed("ui", "profile.create", np.ID, np.Name, nil, devType+"/"+osName)
		out = append(out, np)
	}
	return out
}

func (a *App) CloneProfile(id string) (Profile, error) {
	p, ok := a.store.GetProfile(id)
	if !ok {
		return Profile{}, errf("profile not found")
	}
	if p.ShareID != "" { // share: received copies cannot be duplicated
		return Profile{}, fmt.Errorf("共享给你的环境不能复制")
	}
	cp := *p
	cp.ID, cp.Name, cp.CloudVer, cp.SyncedAt, cp.Storage = "", p.Name+" (copy)", 0, 0, "local"
	if cp.Native != nil {
		cp.Native = copyNative(cp.Native)
	} else {
		cp.Fingerprint = a.NewDeviceFingerprint(p.Fingerprint.DeviceType, p.Fingerprint.OS)
	}
	np := a.store.PutProfile(cp)
	a.store.auditNamed("ui", "profile.clone", np.ID, np.Name, nil, "源: "+p.Name)
	return np, nil
}

func (a *App) NewFingerprint(osName string) Fingerprint {
	if a.store.GetSettings().KernelMode == "undetectable" && osName == "windows" {
		if _, fp, e := a.store.nativePreset(""); e == nil {
			return fp
		}
	}
	return GenerateFingerprint(osName, a.KernelMajor())
}

// NewDeviceFingerprint generates a fingerprint for one device type and OS.
// Windows desktops/laptops on the custom kernel start from its template.
func (a *App) NewDeviceFingerprint(devType, osName string) Fingerprint {
	devType = normDevType(devType)
	if devType == "desktop" || devType == "laptop" {
		if osName == "" {
			osName = "windows"
		}
		if osName == "windows" && a.store.GetSettings().KernelMode == "undetectable" && devType == "desktop" {
			if _, fp, e := a.store.nativePreset(""); e == nil {
				fp.DeviceType = devType
				return fp
			}
		}
		major := a.KernelMajor()
		if osName != "windows" {
			major = a.ChromiumMajor()
		}
		return GenerateTyped(devType, osName, major)
	}
	return GenerateTyped(devType, osName, a.ChromiumMajor())
}

// DeviceTypes lists the device categories with the OSes each one allows.
func (a *App) DeviceTypes() []DeviceTypeInfo { return DeviceTypes }

// DevicePresetsByType lists presets of one device type ("" os = every OS).
func (a *App) DevicePresetsByType(devType, osName string) []DevicePreset {
	return PresetsByType(devType, osName)
}

// FingerprintCatalogFor feeds the editor's dropdowns for one OS + device type.
// UA versions follow whichever kernel that combination launches on.
func (a *App) FingerprintCatalogFor(osName, devType string) FPCatalog {
	major := a.KernelMajor()
	if needsOpenKernel(Fingerprint{OS: osName, DeviceType: devType}) {
		major = a.ChromiumMajor()
	}
	return FingerprintCatalogFor(osName, devType, major)
}

// ChromiumPath is the open-source kernel that will be used (setting or auto-detected).
func (a *App) ChromiumPath() string { return chromiumKernel(a.store.GetSettings()) }

// ChromiumMajor is the open-source kernel's Chrome major version (141 when unknown).
func (a *App) ChromiumMajor() string {
	if k := chromiumKernel(a.store.GetSettings()); k != "" {
		if m := majorOf(kernelVersion(k)); m > 0 {
			return strconv.Itoa(m)
		}
	}
	return "141"
}

// PickChromium opens a file dialog for the open-source kernel's executable.
func (a *App) PickChromium() string {
	dir := filepath.Dir(chromiumKernel(a.store.GetSettings()))
	f, _ := wruntime.OpenFileDialog(a.ctx, wruntime.OpenDialogOptions{
		Title:            "选择开源内核 (chrome.exe：Chromium / Chrome / 自己编译的内核)",
		DefaultDirectory: dir,
		Filters:          []wruntime.FileFilter{{DisplayName: "浏览器程序 (*.exe)", Pattern: "*.exe"}},
	})
	return f
}

func (a *App) GPUOptions(osName string) []map[string]string {
	if a.store.GetSettings().KernelMode == "undetectable" {
		if _, fp, e := a.store.nativePreset(""); e == nil {
			return []map[string]string{{"vendor": fp.WebGLVendor, "renderer": fp.WebGLRenderer}}
		}
	}
	return GPUOptions(osName)
}
func (a *App) ScreenOptions(osName string) []string { return ScreenOptions(osName) }

// FingerprintCatalog feeds the editor's linked dropdowns for one OS.
func (a *App) FingerprintCatalog(osName string) FPCatalog {
	return FingerprintCatalog(osName, a.KernelMajor())
}

// ---------- user fingerprint library ----------

// LibraryAdd saves one custom value (a UA, a GPU "vendor\x1frenderer", a font, a screen "WxH@dpr", ...).
func (a *App) LibraryAdd(osName, field, value string) error { return userLib.Add(osName, field, value) }
func (a *App) LibraryRemove(osName, field, value string) error {
	return userLib.Remove(osName, field, value)
}
func (a *App) SaveDevicePreset(p DevicePreset) (DevicePreset, error) { return userLib.SavePreset(p) }
func (a *App) DeleteDevicePreset(id string) error                    { return userLib.DeletePreset(id) }

// DevicePresets returns GhostBrowser's own device library for one OS ("" = all).
func (a *App) DevicePresets(osName string) []DevicePreset { return DevicePresetsFor(osName) }

// ---------- run ----------

// StartProfile is the app window's start (may open the fingerprint check page).
func (a *App) StartProfile(id string) (*RunState, error) {
	return a.startProfile(id, LaunchOpts{UI: true})
}

// startProfile: RPA runs and the recorder pass LaunchOpts{} (no check page).
func (a *App) startProfile(id string, o LaunchOpts) (*RunState, error) {
	if _, ok := runReg.get(id); ok {
		rs, _ := runReg.get(id)
		return rs, nil
	}
	if err := a.store.shareLaunchGuard(id); err != nil { // share: revoked / expired
		return nil, err
	}
	if err := a.auto.BeforeLaunch(id); err != nil {
		a.store.auditNamed("ui", "profile.start", id, "", err, "")
		return nil, err
	}
	rs, err := a.store.LaunchWith(id, o)
	a.store.auditProfile("ui", "profile.start", id, err, "")
	return rs, err
}

// SyncNow runs the same server-first comparison as start-up.
func (a *App) SyncNow() SyncEvent { return a.auto.Reconcile() }

// PendingSyncPrompt returns the open "cloud is newer" prompt, if any (the UI
// asks on load in case it missed the event).
func (a *App) PendingSyncPrompt() *SyncPrompt { return a.auto.Pending() }

// SyncHold stops the prompt's countdown while the user is choosing.
func (a *App) SyncHold() { a.auto.Hold() }

// SyncDecide answers the prompt: listed profiles are pulled from the cloud,
// the others keep the local copy (which is then uploaded over the cloud one).
// Transfers lists uploads/downloads in progress.
func (a *App) Transfers() []TransferEvent { return ActiveTransfers() }

func (a *App) SyncDecide(pull []string) bool { return a.auto.Decide(pull) }

func (a *App) StopProfile(id string) {
	a.store.auditProfile("ui", "profile.stop", id, nil, "")
	if rs, ok := runReg.get(id); ok && strings.HasPrefix(rs.WSURL, "ws") {
		if closeBrowser(rs.WSURL) == nil {
			return
		}
	}
	runReg.stop(id)
}

func (a *App) Running() []RunState { return runReg.list() }

// ---------- proxies ----------

func (a *App) ListProxies() []Proxy                  { return a.store.ListProxies() }
func (a *App) SaveProxy(p Proxy) Proxy               { return a.store.PutProxy(p) }
func (a *App) DeleteProxy(id string)                 { a.store.DeleteProxy(id) }
func (a *App) ParseProxy(line string) (Proxy, error) { return ParseProxy(line) }

func (a *App) ImportProxies(text string) []Proxy {
	out := []Proxy{}
	for _, pv := range PreviewProxyText(text, "http", a.store.ListProxies()) {
		if pv.OK && !pv.Dup {
			out = append(out, a.store.PutProxy(pv.Proxy))
		}
	}
	return out
}

// PreviewProxies parses pasted text and marks duplicates, without saving.
func (a *App) PreviewProxies(text, defType string) []ProxyPreview {
	return PreviewProxyText(text, defType, a.store.ListProxies())
}

// ImportProxyList saves parsed proxies; tag labels the batch, and when it is
// set the names become "tag #n".
func (a *App) ImportProxyList(list []Proxy, tag string) []Proxy {
	tag = strings.TrimSpace(tag)
	out := []Proxy{}
	for i, p := range list {
		p.ID, p.Status = "", "unknown"
		if tag != "" {
			p.Tag = tag
			if p.Name == fmt.Sprintf("%s:%d", p.Host, p.Port) {
				p.Name = fmt.Sprintf("%s #%d", tag, i+1)
			}
		}
		out = append(out, a.store.PutProxy(p))
	}
	return out
}

func (a *App) emitProxy(p Proxy) {
	if a.ctx != nil {
		wruntime.EventsEmit(a.ctx, "proxy:checked", p)
	}
}

func (a *App) CheckProxy(id string) Proxy {
	p, ok := a.store.GetProxy(id)
	if !ok {
		return Proxy{}
	}
	r := a.store.PutProxy(CheckProxy(*p))
	a.emitProxy(r)
	return r
}

func (a *App) CheckProxyDraft(p Proxy) Proxy { return CheckProxy(p) }

// CheckProxies checks the given proxies (all when ids is empty), 16 at a time,
// emitting "proxy:checked" as each one finishes.
func (a *App) CheckProxies(ids []string) []Proxy {
	list := a.pickProxies(ids)
	defer coreBatch(list)() // core nodes: one mihomo reload for the whole batch
	runPool(list, 16, func(p Proxy) {
		r := CheckProxy(p)
		if cur, ok := a.store.GetProxy(p.ID); ok { // keep edits made meanwhile
			r.Name, r.Tag, r.ChangeIP, r.Speed, r.SpeedAt, r.RotateOnLaunch = cur.Name, cur.Tag, cur.ChangeIP, cur.Speed, cur.SpeedAt, cur.RotateOnLaunch
		}
		a.emitProxy(a.store.PutProxy(r))
	})
	return a.store.ListProxies()
}

func (a *App) CheckAllProxies() []Proxy { return a.CheckProxies(nil) }

// SpeedTestProxies measures download speed through each proxy, 4 at a time.
func (a *App) SpeedTestProxies(ids []string) []Proxy {
	list := a.pickProxies(ids)
	defer coreBatch(list)()
	runPool(list, 4, func(p Proxy) {
		r := SpeedTestProxy(p)
		if cur, ok := a.store.GetProxy(p.ID); ok {
			c := *cur
			c.Speed, c.SpeedAt = r.Speed, r.SpeedAt
			if r.Speed == 0 {
				c.Error = r.Error
			}
			a.emitProxy(a.store.PutProxy(c))
		}
	})
	return a.store.ListProxies()
}

func (a *App) DeleteProxies(ids []string) {
	for _, id := range ids {
		a.store.DeleteProxy(id)
	}
}

func (a *App) pickProxies(ids []string) []Proxy {
	all := a.store.ListProxies()
	if len(ids) == 0 {
		return all
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	out := []Proxy{}
	for _, p := range all {
		if want[p.ID] {
			out = append(out, p)
		}
	}
	return out
}

// MatchGeo checks the exit IP of a saved proxy (proxyID), an inline proxy, or
// the direct connection (both empty) and returns the timezone, languages and
// coordinates a profile should use there.
func (a *App) MatchGeo(proxyID string, inline *Proxy) GeoMatch {
	var px *Proxy
	if inline != nil && inline.Host != "" {
		px = inline
	} else if proxyID != "" {
		if p, ok := a.store.GetProxy(proxyID); ok {
			px = p
		} else {
			return GeoMatch{Error: "代理不存在"}
		}
	}
	m := a.store.liveExit(px, 5*time.Minute)
	if px != nil && px.ID != "" {
		if p, ok := a.store.GetProxy(px.ID); ok {
			a.emitProxy(*p)
		}
	}
	return m
}

// ---------- settings ----------

func (a *App) GetSettings() Settings { return a.store.GetSettings() }

func (a *App) SaveSettings(s Settings) Settings {
	if s.Syncer == nil { // settings page loaded before the syncer dialog saved: keep its prefs
		s.Syncer = a.store.GetSettings().Syncer
	}
	keepDeviceLocal(&s, a.store.GetSettings()) // default browser: only SetDefaultProfile changes it
	out := a.store.PutSettings(s)
	api.restart(a.store)
	remote.restart(a.store)
	tunnel.sync(a.store)
	return out
}

// DefaultKernelPath returns the bundled custom Chromium when it is available,
// falling back to a detected system browser for stock mode.
func (a *App) DefaultKernelPath() string {
	return defaultKernelPath(a.store.GetSettings())
}

func (a *App) PickKernel() string {
	st := a.store.GetSettings()
	defaultDir := filepath.Dir(st.KernelPath)
	if st.KernelPath == "" {
		defaultDir = filepath.Dir(a.DefaultKernelPath())
	}
	if info, err := os.Stat(defaultDir); err != nil || !info.IsDir() {
		defaultDir = filepath.Dir(a.DefaultKernelPath())
	}
	f, _ := wruntime.OpenFileDialog(a.ctx, wruntime.OpenDialogOptions{
		Title:            "选择浏览器程序 (chrome.exe / msedge.exe)",
		DefaultDirectory: defaultDir,
		Filters:          []wruntime.FileFilter{{DisplayName: "浏览器程序 (*.exe)", Pattern: "*.exe"}},
	})
	return f
}

func (a *App) PickFolder() string {
	f, _ := wruntime.OpenDirectoryDialog(a.ctx, wruntime.OpenDialogOptions{Title: "Profiles folder"})
	return f
}

// ---------- environment ----------

// EnvStatus reports the last check-and-install state for the settings page.
func (a *App) EnvStatus() EnvStatus { return env.snapshot() }

// EnvRecheck downloads anything missing right away and rebinds the settings to
// the installed kit. force reinstalls both packages even when they look present.
func (a *App) EnvRecheck(force bool) EnvStatus {
	go func() {
		env.Ensure(force)
		a.store.PutSettings(applyToSettings(a.store.GetSettings()))
		wruntime.EventsEmit(a.ctx, "env:settings", a.store.GetSettings())
	}()
	return env.snapshot()
}

// EnvCancel stops an in-flight download.
func (a *App) EnvCancel() { env.Cancel() }

var verRe = regexp.MustCompile(`^(\d+)\.\d+\.\d+\.\d+`)

// chromeMajorFrom returns the kernel's Chrome major version. A normal Chrome
// install keeps versions in sibling folders; the delivered package is flat and
// only carries <version>.manifest, so both are checked.
func chromeMajorFrom(dir string) string {
	vs := []string{}
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			name := e.Name()
			if m := verRe.FindStringSubmatch(name); m != nil {
				if e.IsDir() {
					vs = append(vs, m[1])
					continue
				}
				if strings.HasSuffix(name, ".manifest") {
					vs = append(vs, m[1])
				}
			}
		}
	}
	// Numeric, not lexical: "99" must not beat "120".
	sort.Slice(vs, func(i, j int) bool { a, _ := strconv.Atoi(vs[i]); b, _ := strconv.Atoi(vs[j]); return a < b })
	if len(vs) > 0 {
		return vs[len(vs)-1]
	}
	return ""
}

// KernelMajor detects the Chrome major version from the version folder that
// sits next to chrome.exe; falls back to 153 for the bundled kernel and 141
// otherwise.
func (a *App) KernelMajor() string {
	st := a.store.GetSettings()
	if k := st.KernelPath; k != "" {
		if m := chromeMajorFrom(filepath.Dir(k)); m != "" {
			return m
		}
	}
	if m := chromeMajorFrom(filepath.Dir(defaultKernelPath(st))); m != "" {
		return m
	}
	if st.KernelMode == "undetectable" {
		return "153"
	}
	return "141"
}

// ---------- cloud sync ----------

func (a *App) TestSync() error             { return a.store.TestSync() }
func (a *App) PushProfile(id string) error { return a.store.PushProfile(id) }

// KillLeftoverProcesses ends browser processes GhostBrowser started for the
// profile that outlived its window (offered when an upload finds them).
func (a *App) KillLeftoverProcesses(id string) (int, error) { return a.store.KillLeftoverProcesses(id) }
func (a *App) PullProfile(id string) error                  { return a.store.PullProfile(id) }

// RepairCloud (修复云端) force-uploads the local copy, sending every chunk the server lacks.
func (a *App) RepairCloud(id string) (CloudRepairResult, error) {
	if _, ok := runReg.get(id); ok {
		return CloudRepairResult{}, fmt.Errorf("请先关闭这个环境的浏览器")
	}
	return a.store.RepairCloud(id)
}

// RepairGlobal re-uploads the global record even when nothing changed.
func (a *App) RepairGlobal() (CloudRepairResult, error) { return a.store.RepairGlobal() }

// CheckCloud reports whether every chunk of the profile's cloud copy is on the server.
func (a *App) CheckCloud(id string) (CloudCheck, error) { return a.store.CheckCloud(id) }
func (a *App) ListCloud() ([]cloudMeta, error)          { return a.store.ListCloud() }

func (a *App) DataDir() string { return appDataDir() }

// ResetAPIKey issues a new local API key; scripts using the old one stop working.
func (a *App) ResetAPIKey() Settings {
	st := a.store.GetSettings()
	st.APIKey = newAPIKey()
	return a.SaveSettings(st)
}

// ---- sync: server info, history, log

func (a *App) SyncServerInfo() (serverInfo, error)            { return a.store.ServerInfo(true) }
func (a *App) CloudHistory(id string) ([]CloudVersion, error) { return a.store.CloudHistory(id) }
func (a *App) RestoreVersion(id string, version int64) error {
	if _, ok := runReg.get(id); ok {
		return fmt.Errorf("请先关闭这个环境的浏览器")
	}
	return a.store.RestoreVersion(id, version)
}
func (a *App) SyncLog() []SyncLogEntry { return a.store.readSyncLog() }
func (a *App) ClearSyncLog() {
	syncLogMu.Lock()
	_ = os.Remove(a.store.syncLogFile())
	syncLogMu.Unlock()
}

// RetrySync repeats one failed operation from the sync log.
func (a *App) RetrySync(id, action string) error {
	switch action {
	case "push":
		return a.store.PushProfile(id)
	case "pull":
		return a.store.PullProfile(id)
	case "push-global":
		return a.store.PushGlobal()
	case "pull-global":
		return a.store.PullGlobal()
	case "repair":
		_, e := a.RepairCloud(id)
		return e
	}
	return fmt.Errorf("这条记录不能重试")
}

func (a *App) SyncBusy() []string { return a.auto.Busy() }

// ---- mcp/audit ----

// McpStatus reports the MCP server state plus ready-to-paste client configs.
func (a *App) McpStatus() McpStatus { return mcpSrv.status(a.store) }

// StartMcp enables the MCP HTTP server (remembered in mcp.json) on port (0 = keep current).
func (a *App) StartMcp(port int) (McpStatus, error) {
	cfg := readMcpConfig(a.store.dir)
	if port > 0 && port <= 65535 && port != cfg.Port {
		mcpSrv.stop()
		cfg.Port = port
	}
	cfg.Enabled = true
	writeMcpConfig(a.store.dir, cfg)
	err := mcpSrv.start(a.store, true)
	a.store.auditNamed("ui", "mcp.start", "", "", err, fmt.Sprintf("port %d", cfg.Port))
	return mcpSrv.status(a.store), err
}

// StopMcp stops and disables the MCP HTTP server.
func (a *App) StopMcp() McpStatus {
	cfg := readMcpConfig(a.store.dir)
	cfg.Enabled = false
	writeMcpConfig(a.store.dir, cfg)
	mcpSrv.stop()
	a.store.auditNamed("ui", "mcp.stop", "", "", nil, "")
	return mcpSrv.status(a.store)
}

func (a *App) AuditLog(f AuditFilter) AuditResult { return a.store.AuditQuery(f) }
func (a *App) ClearAuditLog()                     { a.store.ClearAudit() }

// ExportAuditLog saves the filtered log (format "csv" or "json") via a save
// dialog; returns the written path, or "" when the user cancelled.
func (a *App) ExportAuditLog(f AuditFilter, format string) (string, error) {
	if format != "json" {
		format = "csv"
	}
	f.Limit = 0
	items := a.store.AuditQuery(f).Items
	name := "ghostbrowser-audit-" + time.Now().Format("20060102-150405") + "." + format
	path, err := wruntime.SaveFileDialog(a.ctx, wruntime.SaveDialogOptions{
		Title:           "导出操作日志",
		DefaultFilename: name,
		Filters:         []wruntime.FileFilter{{DisplayName: strings.ToUpper(format) + " (*." + format + ")", Pattern: "*." + format}},
	})
	if err != nil || path == "" {
		return "", err
	}
	if err := os.WriteFile(path, auditExport(items, format), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

func (a *App) ListGroups() []GroupInfo { return a.store.ListGroups() }
func (a *App) CreateGroup(name string) (GroupInfo, error) {
	g, err := a.store.CreateGroup(name)
	a.store.auditNamed("ui", "group.create", "", name, err, "")
	return g, err
}
func (a *App) ListTags() []TagInfo       { return a.store.ListTags() }
func (a *App) ListKernels() []KernelInfo { return a.store.ListKernels() }

// ---- extensions/cookies/mihomo ----

// ListExtensions returns every installed extension, newest first, with
// Profiles = number of profiles that load it.
func (a *App) ListExtensions() []Extension {
	used := map[string]int{}
	for _, p := range a.store.ListProfiles() {
		for _, id := range p.ExtensionIDs {
			used[id]++
		}
	}
	list := extReg.list()
	for i := range list {
		list[i].Profiles = used[list[i].ID]
	}
	return list
}

// AddExtensionByID downloads from the Chrome Web Store (bare ID or store URL).
func (a *App) AddExtensionByID(id string) (Extension, error) { return a.store.AddExtensionByID(id, "") }

// AddExtensionFromURL installs a .crx/.zip from an http(s) URL or a local file path.
func (a *App) AddExtensionFromURL(src string) (Extension, error) {
	return a.store.AddExtensionFromURL(src)
}

// RemoveExtension deletes the extension and unassigns it from every profile.
func (a *App) RemoveExtension(id string) error {
	for _, p := range a.store.ListProfiles() {
		keep := p.ExtensionIDs[:0:0]
		for _, x := range p.ExtensionIDs {
			if x != id {
				keep = append(keep, x)
			}
		}
		if len(keep) != len(p.ExtensionIDs) {
			p.ExtensionIDs = keep
			a.store.PutProfile(p)
		}
	}
	return extReg.remove(id)
}

// SetProfileExtensions replaces a profile's extension list (unknown IDs are
// rejected). Takes effect on the next launch.
func (a *App) SetProfileExtensions(profileID string, ids []string) error {
	p, ok := a.store.GetProfile(profileID)
	if !ok {
		return fmt.Errorf("环境不存在")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		if _, ok := extReg.get(id); !ok {
			return fmt.Errorf("扩展 %s 不存在", id)
		}
		seen[id] = true
		out = append(out, id)
	}
	p.ExtensionIDs = out
	a.store.PutProfile(*p)
	return nil
}

// ExportCookies: format "json" | "netscape". Running profile = live over CDP,
// stopped = last session snapshot merged with staged cookies.
func (a *App) ExportCookies(id, format string) (string, error) {
	return a.store.ExportCookies(id, format)
}

// ImportCookies: format "json" | "netscape" | "auto".
func (a *App) ImportCookies(id, format, data string) (CookieImportResult, error) {
	return a.store.ImportCookies(id, format, data)
}

func (a *App) CookieInfo(id string) CookieInfo { return a.store.CookieInfo(id) }

func (a *App) MihomoConnect(controller, secret string) (MihomoStatus, error) {
	return MihomoConnect(controller, secret)
}

func (a *App) MihomoStatus() MihomoStatus { return GetMihomoStatus() }

func (a *App) MihomoProxies() (MihomoProxies, error) { return GetMihomoProxies() }

func (a *App) MihomoSelect(group, node string) error { return MihomoSelect(group, node) }

// MihomoTestDelay measures one node with the default URL (gstatic generate_204) and 5 s timeout.
func (a *App) MihomoTestDelay(node string) (int, error) { return MihomoTestDelay(node, "", 0) }

func (a *App) MihomoAddProxy() (Proxy, error) { return a.store.MihomoAddProxy() }

// ---- rpa ----

var (
	rpaOnce sync.Once
	rpaSvc  *rpaService
)

// rpa lazily builds the automation service (workflows.json next to data.json).
func (a *App) rpa() *rpaService {
	rpaOnce.Do(func() {
		rpaSvc = &rpaService{
			db:      newRpaStore(a.store.dir),
			dir:     a.store.dir,
			profile: a.store.GetProfile,
			session: func(id string) (string, bool) {
				rs, ok := runReg.get(id)
				if !ok {
					return "", false
				}
				return rs.WSURL, true
			},
			start: func(id string) (string, error) {
				rs, err := a.startProfile(id, LaunchOpts{})
				if err != nil {
					return "", err
				}
				return rs.WSURL, nil
			},
			stop: a.StopProfile,
			emit: func(e RpaEvent) {
				// Without a Wails context (tests, headless) EventsEmit would log.Fatal.
				if a.ctx != nil && a.ctx.Value("events") != nil {
					wruntime.EventsEmit(a.ctx, "rpa:event", e)
				}
			},
			newDriver: newCDPDriver,
			cancels:   map[string]context.CancelFunc{},
		}
	})
	return rpaSvc
}

func (a *App) ListWorkflows() []Workflow                 { return a.rpa().db.List() }
func (a *App) SaveWorkflow(w Workflow) (Workflow, error) { return a.rpa().db.Put(w) }
func (a *App) DeleteWorkflow(id string) error            { return a.rpa().db.Delete(id) }
func (a *App) ValidateWorkflow(w Workflow) []RpaIssue    { return validateWorkflow(w) }

// DuplicateWorkflow copies a workflow with fresh step IDs.
func (a *App) DuplicateWorkflow(id string) (Workflow, error) {
	w, ok := a.rpa().db.Get(id)
	if !ok {
		return Workflow{}, fmt.Errorf("流程不存在")
	}
	w.ID, w.Name, w.Steps = "", w.Name+" 副本", normaliseSteps(w.Steps, true)
	w.LastRunAt, w.LastStatus, w.LastRunID, w.RunCount = 0, "", "", 0
	return a.rpa().db.Put(w)
}

// RunWorkflow runs a workflow on the given profiles (3 in parallel, starting
// browsers that are not open) and returns the run id; progress arrives as rpa:event.
func (a *App) RunWorkflow(workflowID string, profileIDs []string) (string, error) {
	return a.rpa().Run(workflowID, profileIDs, RpaRunOptions{Concurrency: 3, AutoStart: true})
}

// RunWorkflowWith is RunWorkflow with explicit concurrency / auto-start options.
func (a *App) RunWorkflowWith(workflowID string, profileIDs []string, opt RpaRunOptions) (string, error) {
	return a.rpa().Run(workflowID, profileIDs, opt)
}

func (a *App) CancelWorkflowRun(runID string) bool     { return a.rpa().Cancel(runID) }
func (a *App) WorkflowRuns(workflowID string) []RpaRun { return a.rpa().db.Runs(workflowID) }
func (a *App) WorkflowRun(runID string) (RpaRun, error) {
	r, ok := a.rpa().db.Run(runID)
	if !ok {
		return RpaRun{}, fmt.Errorf("运行记录不存在")
	}
	return r, nil
}
func (a *App) RpaScreenshot(path string) (string, error) { return a.rpa().shotDataURL(path) }

func (a *App) ExportWorkflow(id string) (string, error) {
	w, ok := a.rpa().db.Get(id)
	if !ok {
		return "", fmt.Errorf("流程不存在")
	}
	return exportWorkflowJSON(w), nil
}

// ImportWorkflow saves a workflow from exported JSON as a new workflow.
func (a *App) ImportWorkflow(raw string) (Workflow, error) {
	w, err := parseWorkflowJSON(raw)
	if err != nil {
		return Workflow{}, err
	}
	return a.rpa().db.Put(w)
}

// SaveWorkflowFile writes the export JSON to a file the user picks ("" if cancelled).
func (a *App) SaveWorkflowFile(id string) (string, error) {
	js, err := a.ExportWorkflow(id)
	if err != nil {
		return "", err
	}
	w, _ := a.rpa().db.Get(id)
	name := regexp.MustCompile(`[\\/:*?"<>|]+`).ReplaceAllString(w.Name, "_")
	path, err := wruntime.SaveFileDialog(a.ctx, wruntime.SaveDialogOptions{Title: "导出流程", DefaultFilename: name + ".rpa.json",
		Filters: []wruntime.FileFilter{{DisplayName: "流程 JSON (*.json)", Pattern: "*.json"}}})
	if err != nil || path == "" {
		return "", err
	}
	return path, os.WriteFile(path, []byte(js), 0o644)
}

// OpenWorkflowFile lets the user pick a JSON file and returns its text ("" if cancelled).
func (a *App) OpenWorkflowFile() (string, error) {
	path, err := wruntime.OpenFileDialog(a.ctx, wruntime.OpenDialogOptions{Title: "导入流程",
		Filters: []wruntime.FileFilter{{DisplayName: "流程 JSON (*.json)", Pattern: "*.json"}}})
	if err != nil || path == "" {
		return "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(b) > 4<<20 {
		return "", fmt.Errorf("文件太大")
	}
	return string(b), nil
}

// ---- arrange/syncer ----

// arrangeHooks wires the Wails screen API (fallback when the OS work area is
// unknown) and the syncer's event emitter; done lazily so startup stays untouched.
func (a *App) arrangeHooks() {
	if screenHook == nil && a.ctx != nil {
		ctx := a.ctx
		screenHook = func() (Rect, bool) {
			scr, err := wruntime.ScreenGetAll(ctx)
			if err != nil {
				return Rect{}, false
			}
			for _, s := range scr {
				if s.IsPrimary && s.Size.Width > 0 {
					// Wails reports the full screen; leave room for a taskbar.
					return Rect{0, 0, s.Size.Width, s.Size.Height - 48}, true
				}
			}
			return Rect{}, false
		}
	}
	groupSync.mu.Lock()
	if groupSync.emit == nil && a.ctx != nil {
		groupSync.emit = func(s SyncerState) { wruntime.EventsEmit(a.ctx, "syncer:event", s) }
	}
	groupSync.mu.Unlock()
}

// ArrangeWindows lays out the browser windows of running profiles (all
// running ones when ids is empty). mode: grid | cascade | stack.
func (a *App) ArrangeWindows(ids []string, mode string) (ArrangeResult, error) {
	a.arrangeHooks()
	res := arrangeRunning(ids, mode, arrangeScreen(), a.profileName)
	if res.Total == 0 {
		return res, fmt.Errorf("没有正在运行的环境可以排列")
	}
	return res, nil
}

// ArrangePreview returns where n windows would go, for the UI preview.
func (a *App) ArrangePreview(n int, mode string) ArrangeLayout {
	a.arrangeHooks()
	return arrangeLayout(n, mode, arrangeScreen())
}

// StartSync replays the master profile's actions in the followers' browsers.
func (a *App) StartSync(master string, followers []string) (SyncerState, error) {
	a.arrangeHooks()
	wsOf := func(id string) (string, bool) {
		if rs, ok := runReg.get(id); ok && strings.HasPrefix(rs.WSURL, "ws") {
			return rs.WSURL, true
		}
		return "", false
	}
	return groupSync.Start(master, followers, wsOf, a.profileName)
}

// StopSync stops group control.
func (a *App) StopSync() SyncerState {
	a.arrangeHooks()
	groupSync.Stop("已手动停止")
	return groupSync.State()
}

// SyncerState returns the current group-control status.
func (a *App) SyncerState() SyncerState { return groupSync.State() }

// ---- chromium compat ----

// ChromiumCompat reports an open-source kernel's version and whether it is
// supported, for the warning on the settings page. path is the (possibly
// unsaved) value of the path field; "" checks the auto-detected kernel.
func (a *App) ChromiumCompat(path string) KernelCompat {
	st := a.store.GetSettings()
	st.ChromiumPath = path
	k := chromiumKernel(st)
	if p := strings.Trim(strings.TrimSpace(path), "\""); p != "" && k != p {
		return KernelCompat{Path: p, Level: "missing", Message: "找不到这个文件，将改用自动检测到的内核"}
	}
	return kernelCompatFor(k, kernelVersion(k))
}

// ---- kernel install ----

// KernelInstallStatus returns the current one-click kernel install state.
func (a *App) KernelInstallStatus() KernelProgress { return kernelInst.snapshot() }

// KernelInstallStart downloads and installs Chromium for Windows x64 from
// source (mirror|official|custom) and makes it the open-source kernel.
// Progress arrives as "kernel:install" events.
func (a *App) KernelInstallStart(source, customURL string) (KernelProgress, error) {
	if kernelInst.emit == nil {
		kernelInst.emit = func(p KernelProgress) {
			if a.ctx != nil {
				wruntime.EventsEmit(a.ctx, "kernel:install", p)
			}
		}
	}
	st := a.store.GetSettings()
	st.KernelSource, st.KernelURL = source, strings.TrimSpace(customURL)
	a.store.PutSettings(st)
	return kernelInst.Start(kernelsDir(), source, customURL, func(path string) {
		s := a.store.GetSettings()
		s.ChromiumPath = path
		a.store.PutSettings(s)
		if a.ctx != nil {
			wruntime.EventsEmit(a.ctx, "settings:changed", s)
		}
	})
}

// KernelInstallCancel stops the running install; the partial download is kept for resume.
func (a *App) KernelInstallCancel() { kernelInst.Cancel() }

// KernelList returns kernels installed by one-click install.
func (a *App) KernelList() []InstalledKernel {
	return listKernels(kernelsDir(), chromiumKernel(a.store.GetSettings()))
}

// KernelDelete removes an installed kernel; clears chromiumPath when it pointed there.
func (a *App) KernelDelete(dir string) error {
	if err := deleteKernel(kernelsDir(), dir); err != nil {
		return err
	}
	st := a.store.GetSettings()
	if p := st.ChromiumPath; p != "" && strings.HasPrefix(strings.ToLower(filepath.Clean(p)), strings.ToLower(filepath.Clean(dir))+string(filepath.Separator)) {
		st.ChromiumPath = ""
		a.store.PutSettings(st)
	}
	return nil
}

// ---- syncer2 ----

// syncerWS returns a running profile's CDP websocket.
func syncerWS(id string) (string, bool) {
	if rs, ok := runReg.get(id); ok && strings.HasPrefix(rs.WSURL, "ws") {
		return rs.WSURL, true
	}
	return "", false
}

// GetSyncerPrefs returns the 多窗口同步器 dialog's last options and selections.
func (a *App) GetSyncerPrefs() SyncerPrefs {
	p := loadSyncerPrefs(a.store)
	if groupSync.running() == nil {
		groupSync.SetOptions(p.SyncOptions)
	}
	return p
}

// SaveSyncerPrefs stores the dialog's options and selections; the options
// also apply at once to a running syncer.
func (a *App) SaveSyncerPrefs(p SyncerPrefs) SyncerPrefs {
	a.arrangeHooks()
	p = saveSyncerPrefs(a.store, p)
	groupSync.SetOptions(p.SyncOptions)
	return p
}

// SetSyncOptions changes the per-type switches and delay range, also while running.
func (a *App) SetSyncOptions(o SyncOptions) SyncerState {
	a.arrangeHooks()
	return groupSync.SetOptions(o)
}

// SyncTabAction runs a window/tab action of the dialog on master + followers
// (open|closeCurrent|closeOthers|closeBlank|show|unify|size). Sync need not be running.
func (a *App) SyncTabAction(master string, followers []string, action, url string, newTab bool) (TabActionResult, error) {
	a.arrangeHooks()
	return syncTabAction(master, followers, action, url, newTab, syncerWS, a.profileName)
}

// NormalizeSyncURL validates an address for 批量访问网址 (adds https://).
func (a *App) NormalizeSyncURL(u string) (string, error) { return normalizeURL(u) }

// ---- rpa recorder ----

func (a *App) recEmit() {
	recordings.setEmit(func(st RecordState) {
		if a.ctx != nil && a.ctx.Value("events") != nil {
			wruntime.EventsEmit(a.ctx, "rpa:record", st)
		}
	})
}

// StartRecording opens the profile's browser (or attaches to the open one)
// and records what the user does there; steps arrive as "rpa:record" events.
func (a *App) StartRecording(profileID string, opts RecordOptions) (RecordState, error) {
	a.recEmit()
	p, ok := a.store.GetProfile(profileID)
	if !ok {
		return RecordState{}, fmt.Errorf("环境不存在或已删除")
	}
	if recordings.active() != nil {
		return RecordState{}, fmt.Errorf("已经在录制另一个环境，请先停止")
	}
	if !a.rpa().claim(profileID, "record") {
		return RecordState{}, fmt.Errorf("这个环境正在运行自动化流程，请等它结束再录制")
	}
	release := func() { a.rpa().release(profileID) }
	rs, err := a.startProfile(profileID, LaunchOpts{})
	if err != nil {
		release()
		return RecordState{}, fmt.Errorf("启动浏览器失败：%v", err)
	}
	if !strings.HasPrefix(rs.WSURL, "ws") {
		release()
		return RecordState{}, fmt.Errorf("这个环境的内核没有调试接口（CDP），无法录制")
	}
	st, err := recordings.Start(profileID, p.Name, rs.WSURL, opts, release)
	if err != nil {
		release()
	}
	return st, err
}

// StopRecording ends the recording and returns every captured step.
func (a *App) StopRecording() RecordState {
	if r := recordings.active(); r != nil {
		return r.Stop()
	}
	return recordings.State()
}

func (a *App) PauseRecording() RecordState {
	if r := recordings.active(); r != nil {
		return r.Pause(true)
	}
	return recordings.State()
}

func (a *App) ResumeRecording() RecordState {
	if r := recordings.active(); r != nil {
		return r.Pause(false)
	}
	return recordings.State()
}

// RecordPickMode makes the next click in the recorded tab add a step instead
// of acting: "extract" (提取文本), "assert" (等待元素) or "none" to cancel.
func (a *App) RecordPickMode(mode string) RecordState {
	if r := recordings.active(); r != nil {
		return r.Pick(mode)
	}
	return recordings.State()
}

// RecordingState returns the active (or last finished) recording.
func (a *App) RecordingState() RecordState { return recordings.State() }

// RecordRemoveStep deletes a captured step while recording.
func (a *App) RecordRemoveStep(stepID string) RecordState {
	if r := recordings.active(); r != nil {
		return r.edit(func(c *recCore) { c.remove(stepID) })
	}
	return recordings.State()
}

// RecordUpdateStep replaces a captured step (edited in the recording panel).
func (a *App) RecordUpdateStep(step RpaStep) RecordState {
	if r := recordings.active(); r != nil {
		return r.edit(func(c *recCore) { c.update(step) })
	}
	return recordings.State()
}

// FinalizeRecording applies the review toggles to the reviewed steps.
func (a *App) FinalizeRecording(steps []RpaStep, opts RecordFinalizeOptions) RecordFinalized {
	var secrets map[string]string
	recordings.mu.Lock()
	if r := recordings.last; r != nil {
		r.mu.Lock()
		secrets = map[string]string{}
		for k, v := range r.core.secrets {
			secrets[k] = v
		}
		r.mu.Unlock()
	}
	recordings.mu.Unlock()
	return finalizeRecording(steps, opts, secrets)
}

// ---- cloud delete ----

func (a *App) syncer() *autoSyncer {
	if a.auto != nil {
		return a.auto
	}
	return &autoSyncer{s: a.store, busy: map[string]bool{}}
}

// DeleteProfilesMode deletes profiles locally ("local") or on every device
// ("cloud"). force deletes even when another device holds the sync lease.
func (a *App) DeleteProfilesMode(ids []string, mode string, force bool) []DeleteResult {
	if mode != "cloud" {
		mode = "local"
	}
	return a.syncer().DeleteProfiles("ui", ids, mode, force)
}

// SetDeleteMode remembers the last choice in the delete dialog.
func (a *App) SetDeleteMode(mode string) {
	if mode != "cloud" && mode != "local" {
		return
	}
	st := a.store.GetSettings()
	if st.DeleteMode != mode {
		st.DeleteMode = mode
		a.store.PutSettings(st)
	}
}

// CloudOnly lists cloud profiles without a local copy (including ones deleted
// here with "only local" and queued cloud deletes).
func (a *App) CloudOnly() CloudOnlyList { return a.store.CloudOnly() }

// RestoreLocalDeleted downloads a profile that was deleted only on this device.
func (a *App) RestoreLocalDeleted(id string) error { return a.store.RestoreLocalDeleted(id) }

// PendingCloudDeletes is the number of cloud deletes waiting for the server.
func (a *App) PendingCloudDeletes() int { return len(a.store.pendingDeletes()) }

// RetryCloudDeletes sends queued cloud deletes now; returns how many are left.
func (a *App) RetryCloudDeletes() int { return a.syncer().RetryPendingDeletes() }

// ---- recycle bin ----

// ListTrash lists profiles in the recycle bin (最近删除), newest first.
func (a *App) ListTrash() []TrashItem { return a.store.ListTrash() }

// RestoreFromTrash moves profiles back to the profile list.
func (a *App) RestoreFromTrash(ids []string) []RestoreResult {
	return a.store.RestoreFromTrash("ui", ids)
}

// PurgeTrash permanently deletes profiles from the recycle bin.
func (a *App) PurgeTrash(ids []string) int { return a.store.PurgeTrash("ui", ids, "彻底删除") }

// EmptyTrash permanently deletes everything in the recycle bin.
func (a *App) EmptyTrash() int { return a.store.EmptyTrash("ui") }

// TrashDays is how many days deleted profiles are kept.
func (a *App) TrashDays() int { return trashDays(a.store.GetSettings()) }

// ---- session store ----

// SessionStoreInfo summarises what the profile's login snapshot carries
// (cookies incl. partitioned, LocalStorage, IndexedDB) for the UI.
func (a *App) SessionStoreInfo(id string) SessionStoreInfo { return a.store.SessionStoreInfo(id) }

// SyncSizeEstimate: how much of the profile each 同步内容 mode carries.
func (a *App) SyncSizeEstimate(id string) SyncSizeEstimate { return a.store.SyncSizeEstimate(id) }

// ---- 环境自检 / 一键修复 ----

// CheckEnvironment runs the environment self-check for one profile.
func (a *App) CheckEnvironment(profileID string) (EnvReport, error) {
	return a.store.CheckEnvironment(profileID)
}

// RepairEnvironment fixes the given items (empty = all fixable failing items),
// backing up the old values into the profile's repair log.
func (a *App) RepairEnvironment(profileID string, items []string) (RepairResult, error) {
	r, err := a.store.RepairEnvironment(profileID, items)
	if err == nil && r.Changed > 0 {
		a.store.auditNamed("ui", "profile.repair", profileID, r.Profile.Name, nil, strings.Join(r.Entry.Items, ","))
	}
	return r, err
}

// RepairHistory lists a profile's repair log, newest first.
func (a *App) RepairHistory(profileID string) []RepairEntry { return a.store.RepairHistory(profileID) }

// RestoreRepair rolls back one repair-log entry.
func (a *App) RestoreRepair(profileID, entryID string) (RepairResult, error) {
	r, err := a.store.RestoreRepair(profileID, entryID)
	if err == nil {
		a.store.auditNamed("ui", "profile.repair.restore", profileID, r.Profile.Name, nil, entryID)
	}
	return r, err
}

// CheckSystemClock compares the system clock with an HTTPS server's Date
// header (report only; never changes the system time).
func (a *App) CheckSystemClock() ClockReport { return CheckClock(nil) }

// ---- fingerprint extras ----

// RegenerateSeed gives a profile a new noise seed (Canvas / WebGL / audio /
// media device IDs change; cookies and data stay). Returns the new seed.
func (a *App) RegenerateSeed(id string) (int64, error) { return a.store.regenerateSeed(id) }

// NewNoiseSeed returns a random seed for a profile that is not saved yet.
func (a *App) NewNoiseSeed() int64 { return newNoiseSeed() }

// ---- terminal ----

// TerminalTools detects Claude Code / Codex CLI / Gemini CLI / the plain shell on PATH.
func (a *App) TerminalTools() []TerminalTool { return detectTools(os.Getenv("PATH")) }

// TerminalInfo: last choices and whether Windows Terminal is available.
func (a *App) TerminalInfo() map[string]any {
	st := a.store.GetSettings()
	prefs := TerminalPrefs{Tool: "claude", EnvMode: "none", Host: "console"}
	if st.Terminal != nil {
		prefs = *st.Terminal
	}
	home, _ := os.UserHomeDir()
	return map[string]any{"prefs": prefs, "wt": hasWindowsTerminal(), "home": home, "os": hostOS()}
}

// PickTerminalDir opens a folder picker; "" when cancelled.
func (a *App) PickTerminalDir(start string) string {
	d, _ := wruntime.OpenDirectoryDialog(a.ctx, wruntime.OpenDialogOptions{Title: "选择工作目录", DefaultDirectory: start})
	return d
}

// CheckTerminalDir validates a typed working directory ("" = home) and returns its absolute path.
func (a *App) CheckTerminalDir(dir string) (string, error) { return resolveTerminalDir(dir) }

// LaunchTerminal opens a new console window and remembers the choices.
func (a *App) LaunchTerminal(req TerminalRequest) (TerminalSession, error) {
	if terms.onEvent == nil {
		terms.onEvent = func() { wruntime.EventsEmit(a.ctx, "terminal:changed", terms.list()) }
		terms.onFail = func(x TerminalExit) { wruntime.EventsEmit(a.ctx, "terminal:failed", x) }
	}
	st := a.store.GetSettings()
	st.Terminal = &TerminalPrefs{Tool: req.Tool, Dir: req.Dir, EnvMode: req.EnvMode, ProfileID: req.ProfileID, TZ: req.TZ, Lang: req.Lang, Host: req.Host}
	a.store.PutSettings(st)
	s, err := a.store.launchTerminal(req)
	if err == nil {
		terms.notify()
	}
	return s, err
}

// ListTerminals: terminal windows opened from GhostBrowser that are still open.
func (a *App) ListTerminals() []TerminalSession { return terms.list() }

// CloseTerminal closes a terminal window (and its proxy relay).
func (a *App) CloseTerminal(id string) error { return terms.close(id) }

// ---- firefox kernel ----

// FirefoxInfo reports the Firefox the Firefox kernel launches (setting or auto-detected) and its version.
func (a *App) FirefoxInfo() FirefoxInfo { return firefoxInfo(a.store.GetSettings()) }

// PickFirefox opens a file dialog for firefox.exe.
func (a *App) PickFirefox() string {
	dir := filepath.Dir(firefoxKernel(a.store.GetSettings()))
	f, _ := wruntime.OpenFileDialog(a.ctx, wruntime.OpenDialogOptions{Title: "选择 firefox.exe", DefaultDirectory: dir,
		Filters: []wruntime.FileFilter{{DisplayName: "Firefox (firefox.exe)", Pattern: "firefox.exe;*.exe"}}})
	return f
}

// FirefoxInstallStatus returns the one-click Firefox install state.
func (a *App) FirefoxInstallStatus() KernelProgress { return ffInst.snapshot() }

// FirefoxInstallStart downloads the official Firefox ("esr" | "release") from
// Mozilla over HTTPS, checks it against Mozilla's SHA512SUMS, installs it into
// AppData and makes it the Firefox kernel. Progress: "firefox:install" events.
func (a *App) FirefoxInstallStart(channel string) (KernelProgress, error) {
	if ffInst.emit == nil {
		ffInst.emit = func(p KernelProgress) {
			if a.ctx != nil {
				wruntime.EventsEmit(a.ctx, "firefox:install", p)
			}
		}
	}
	return firefoxInstallStart(channel, func(path string) {
		st := a.store.GetSettings()
		st.FirefoxPath = path
		a.store.PutSettings(st)
	})
}

// FirefoxInstallCancel stops the running Firefox install.
func (a *App) FirefoxInstallCancel() { ffInst.Cancel() }

// FirefoxDownloadPage opens Mozilla's official download page in the system browser.
func (a *App) FirefoxDownloadPage() { wruntime.BrowserOpenURL(a.ctx, firefoxDownloadPage) }

// CreateTypedProfilesKernel is CreateTypedProfiles with a kernel choice:
// "firefox" creates desktop / laptop Firefox environments, anything else
// behaves exactly like CreateTypedProfiles.
// osName "tpl" rolls the system per environment from the 新建环境模板; every
// environment then takes the template's fixed recipe.
func (a *App) CreateTypedProfilesKernel(prefix, devType, osName string, count int, proxyID, group, kernel string) []Profile {
	tpl := a.store.GetSettings().NewTpl
	if kernel == "" {
		kernel = tpl.Kernel
	}
	var made []Profile
	if osName == "tpl" {
		if count < 1 {
			count = 1
		}
		for i := 1; i <= count; i++ {
			name := prefix
			if count > 1 {
				name = prefix + "-" + itoa(i)
			}
			dt, os := tpl.tplOS()
			made = append(made, a.createTypedProfilesKernel(name, dt, os, 1, proxyID, group, kernel)...)
		}
	} else {
		made = a.createTypedProfilesKernel(prefix, devType, osName, count, proxyID, group, kernel)
	}
	for i := range made {
		applyTemplate(&made[i], tpl)
		made[i] = a.store.PutProfile(made[i])
	}
	return made
}

func (a *App) createTypedProfilesKernel(prefix, devType, osName string, count int, proxyID, group, kernel string) []Profile {
	if kernel == "nexcore" && nexOK(Fingerprint{OS: osName, DeviceType: devType}) {
		return a.createNexProfiles(prefix, devType, osName, count, proxyID, group)
	}
	if kernel != "firefox" {
		return a.CreateTypedProfiles(prefix, devType, osName, count, proxyID, group)
	}
	if devType != "laptop" {
		devType = "desktop"
	}
	if count < 1 {
		count = 1
	}
	out := []Profile{}
	for i := 1; i <= count; i++ {
		name := prefix
		if count > 1 {
			name = prefix + "-" + itoa(i)
		}
		p := Profile{Name: name, Group: group, ProxyID: proxyID, Storage: "local", Kernel: "firefox"}
		p.Fingerprint = a.NewDeviceFingerprint(devType, osName)
		p.Fingerprint.UserAgent = "" // Firefox keeps its own UA unless the override is switched on
		np := a.store.PutProfile(p)
		a.store.auditNamed("ui", "profile.create", np.ID, np.Name, nil, devType+"/"+osName+"/firefox")
		out = append(out, np)
	}
	return out
}

// ---- share: devices, recovery key, profile sharing ----

// CloudDevices lists the sync account's devices (this device marked).
func (a *App) CloudDevices() DeviceList { return a.store.ListDevices() }

func (a *App) ApproveCloudDevice(id string) error {
	e := a.store.ApproveDevice(id)
	a.store.auditNamed("ui", "device.approve", "", id, e, "")
	return e
}

func (a *App) RevokeCloudDevice(id string) error {
	e := a.store.RevokeDevice(id)
	a.store.auditNamed("ui", "device.revoke", "", id, e, "")
	return e
}

func (a *App) ForgetCloudDevice(id string) error { return a.store.ForgetDevice(id) }

// SetDeviceApproval: new devices of this account need approval.
func (a *App) SetDeviceApproval(on bool) error { return a.store.SetRequireApproval(on) }

func (a *App) RecoveryStatus() RecoveryState { return a.store.RecoveryStatus() }

// SetupRecoveryKey enables the account master key and returns the recovery key (shown once).
func (a *App) SetupRecoveryKey() (string, error) {
	rk, e := a.store.SetupRecovery()
	a.store.auditNamed("ui", "keys.setup", "", "", e, "")
	return rk, e
}

func (a *App) UnlockSyncWithPassword(pw string) error { return a.store.UnlockWithPassword(pw) }

func (a *App) UnlockSyncWithRecoveryKey(rk, newPassword string) error {
	e := a.store.UnlockWithRecoveryKey(rk, newPassword)
	a.store.auditNamed("ui", "keys.recover", "", "", e, "")
	return e
}

func (a *App) ChangeSyncPassword(oldPassword, newPassword string) error {
	e := a.store.ChangeSyncPassword(oldPassword, newPassword)
	a.store.auditNamed("ui", "keys.password", "", "", e, "")
	return e
}

func (a *App) RotateRecoveryKey(password string) (string, error) {
	rk, e := a.store.RotateRecoveryKey(password)
	a.store.auditNamed("ui", "keys.rotate", "", "", e, "")
	return rk, e
}

// SaveRecoveryKeyFile writes the recovery key to a .txt the user picks.
func (a *App) SaveRecoveryKeyFile(rk string) (string, error) {
	path, err := wruntime.SaveFileDialog(a.ctx, wruntime.SaveDialogOptions{Title: "保存恢复密钥", DefaultFilename: "GhostBrowser-恢复密钥.txt",
		Filters: []wruntime.FileFilter{{DisplayName: "文本文件 (*.txt)", Pattern: "*.txt"}}})
	if err != nil || path == "" {
		return "", err
	}
	st := a.store.GetSettings()
	body := "GhostBrowser 云同步恢复密钥\r\n\r\n" + rk + "\r\n\r\n同步服务器: " + st.SyncServer + "\r\n生成时间: " + time.Now().Format("2006-01-02 15:04") +
		"\r\n\r\n忘记同步密码时，用它在新设备上解锁云端数据。请离线妥善保管，不要发给任何人。\r\n"
	return path, os.WriteFile(path, []byte(body), 0600)
}

func (a *App) ShareList() ShareList { return a.store.ListShares() }

func (a *App) ShareUsers() ([]string, error) { return a.store.ShareUsers() }

func (a *App) CreateShare(r ShareRequest) (ShareInfo, error) { return a.store.CreateShare(r) }

func (a *App) AcceptShare(id string) (Profile, error) { return a.store.AcceptShare(id) }

func (a *App) DeclineShare(id string) error { return a.store.DeclineShare(id) }

func (a *App) RevokeShare(id string) error {
	e := a.store.RevokeShare(id)
	a.store.auditNamed("ui", "share.revoke", "", id, e, "")
	return e
}

func (a *App) ExtendShare(id string, days int) error { return a.store.ExtendShare(id, days) }

func (a *App) LeaveShare(id string) error { return a.store.LeaveShare(id) }

// watchShares removes local copies of revoked / expired shares every 5 minutes.
func (a *App) watchShares() {
	for {
		time.Sleep(5 * time.Minute)
		if a.store.GetSettings().SyncServer == "" {
			continue
		}
		if n, _ := a.store.SyncShares(); n > 0 && a.ctx != nil {
			wruntime.EventsEmit(a.ctx, "shares:changed", n)
		}
	}
}

// ---- app shell (待重启 / tray / updater / site shortcuts / announcements) ----

func (a *App) appShellStartup() {
	go cleanupOldExe()
	upd.emit = func(name string, v any) { wruntime.EventsEmit(a.ctx, name, v) }
	upd.quit = a.quitApp
	go upd.loop(a.store)
	go func() {
		st := catalogs.Refresh(a.store.dir, a.store.GetSettings())
		wruntime.EventsEmit(a.ctx, "catalog:changed", st)
	}()
	startTray(appTray{a})
}

// PendingRestart lists running profiles whose launch settings (proxy,
// fingerprint, kernel, arguments, language/time zone) changed since launch.
func (a *App) PendingRestart() []string { return a.store.pendingRestart() }

// RestartProfile stops a running profile, waits for it to exit (session
// snapshot + sync run as on a normal stop) and starts it with the saved settings.
func (a *App) RestartProfile(id string) (*RunState, error) {
	if _, ok := runReg.get(id); ok {
		a.StopProfile(id)
		if !waitStopped(id, 20*time.Second) {
			runReg.stop(id)
			if !waitStopped(id, 10*time.Second) {
				return nil, fmt.Errorf("环境没有在 30 秒内退出，请手动关闭后再启动")
			}
		}
	}
	return a.StartProfile(id)
}

// StartProfileAt launches a profile straight to a site (网站快捷入口); a
// running profile opens the site in a new tab and comes to the front.
func (a *App) StartProfileAt(id, site string) (*RunState, error) {
	site = strings.TrimSpace(site)
	if !safeSiteURL(site) {
		return nil, fmt.Errorf("网址无效：只支持 http/https")
	}
	if rs, ok := runReg.get(id); ok {
		if _, err := cdpCall(rs.WSURL, "Target.createTarget", map[string]any{"url": site}); err != nil {
			return rs, fmt.Errorf("无法在运行中的环境打开网址：%v", err)
		}
		_ = a.FocusProfile(id)
		return rs, nil
	}
	launchCfg.setURL(id, site)
	rs, err := a.StartProfile(id)
	launchCfg.takeURL(id) // never leak into a later launch
	return rs, err
}

// AppVersion is the running version.
func (a *App) AppVersion() string { return appVersion() }

// TrayAvailable: the close-to-tray setting only applies where a tray exists.
func (a *App) TrayAvailable() bool { return trayAvailable() }

// UpdateInfo returns the last check result (no network).
func (a *App) UpdateInfo() UpdateInfo { return upd.Info() }

// CheckUpdate checks the update source now.
func (a *App) CheckUpdate() UpdateInfo { return upd.Check(a.store.GetSettings()) }

// UpdateProgress is the current download/install state.
func (a *App) UpdateProgress() UpdateProgress { return upd.Progress() }

// InstallUpdate downloads, verifies (sha256 + Ed25519) and installs the
// update, then restarts; progress arrives as "update:progress".
func (a *App) InstallUpdate() error { return upd.Install(a.store.GetSettings()) }

// GetCatalog returns the cached site shortcuts + announcements.
func (a *App) GetCatalog() CatalogState { return catalogs.Get(a.store.dir) }

// RefreshCatalog fetches the catalog from the server (falls back to the cache).
func (a *App) RefreshCatalog() CatalogState {
	return catalogs.Refresh(a.store.dir, a.store.GetSettings())
}

// MarkAnnouncementsRead marks announcements as read.
func (a *App) MarkAnnouncementsRead(ids []string) CatalogState {
	return catalogs.MarkRead(a.store.dir, ids)
}

func (a *App) createNexProfiles(prefix, devType, osName string, count int, proxyID, group string) []Profile {
	if count < 1 {
		count = 1
	}
	out := []Profile{}
	for i := 1; i <= count; i++ {
		name := prefix
		if count > 1 {
			name = prefix + "-" + itoa(i)
		}
		p := Profile{Name: name, Group: group, ProxyID: proxyID, Storage: "local", Kernel: "nexcore"}
		p.Fingerprint = a.store.nexFingerprint(devType, osName)
		np := a.store.PutProfile(p)
		a.store.auditNamed("ui", "profile.create", np.ID, np.Name, nil, devType+"/"+osName+"/nexcore")
		out = append(out, np)
	}
	return out
}
