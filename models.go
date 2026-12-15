package main

// Fingerprint is the full per-profile fingerprint config. It is written to the
// native startInfo blob that the bundled custom Chromium reads at launch.
type Fingerprint struct {
	OS          string `json:"os"`                    // windows | macos | linux | android | chromeos | tizen | webos
	DeviceType  string `json:"deviceType"`            // desktop | laptop | phone | tablet | foldable | chromebook | tv ("" = desktop)
	DeviceModel string `json:"deviceModel,omitempty"` // UA-CH model, e.g. SM-S928B (phones / tablets)
	DeviceName  string `json:"deviceName,omitempty"`  // marketing name shown in the UI
	OSVersion   string `json:"osVersion"`
	// PlatformVersion: Windows 11 UA-CH platformVersion (13.0.0 / 14.0.0 / 15.0.0 / 19.0.0); "" = 15.0.0.
	PlatformVersion string   `json:"platformVersion,omitempty"`
	BrowserVersion  string   `json:"browserVersion"`
	UserAgent       string   `json:"userAgent"`
	Platform        string   `json:"platform"`
	ScreenWidth     int      `json:"screenWidth"`
	ScreenHeight    int      `json:"screenHeight"`
	PixelRatio      float64  `json:"pixelRatio"`
	ColorDepth      int      `json:"colorDepth"`
	HardwareConc    int      `json:"hardwareConcurrency"`
	DeviceMemory    int      `json:"deviceMemory"`
	MaxTouchPoints  int      `json:"maxTouchPoints"`
	WebGLVendor     string   `json:"webglVendor"`
	WebGLRenderer   string   `json:"webglRenderer"`
	Languages       []string `json:"languages"`
	LanguageFromIP  bool     `json:"languageFromIP"`
	Timezone        string   `json:"timezone"`
	TimezoneFromIP  bool     `json:"timezoneFromIP"`
	GeoFromIP       bool     `json:"geoFromIP"`
	Latitude        float64  `json:"latitude"`
	Longitude       float64  `json:"longitude"`
	CanvasNoise     bool     `json:"canvasNoise"`
	AudioNoise      bool     `json:"audioNoise"`
	WebGLNoise      bool     `json:"webglNoise"`
	ClientRectNoise bool     `json:"clientRectNoise"`
	NoiseSeed       int64    `json:"noiseSeed"`
	WebRTC          string   `json:"webrtc"` // proxy | disabled | real
	Fonts           []string `json:"fonts"`
	DoNotTrack      bool     `json:"doNotTrack"`
	HideMedia       bool     `json:"hideMediaDevices"`

	// ---- extra fingerprint + launch controls (open-source kernel) ----
	// Modes: "" = follow the old boolean above; off | noise | real.
	CanvasMode      string `json:"canvasMode,omitempty"`
	WebGLImageMode  string `json:"webglImageMode,omitempty"`
	AudioMode       string `json:"audioMode,omitempty"`
	ClientRectsMode string `json:"clientRectsMode,omitempty"`
	// real | custom | off ("" = follow HideMedia)
	MediaDevicesMode          string `json:"mediaDevicesMode,omitempty"`
	MediaMics                 int    `json:"mediaMics,omitempty"`
	MediaSpeakers             int    `json:"mediaSpeakers,omitempty"`
	MediaCameras              int    `json:"mediaCameras,omitempty"`
	SpeechVoices              string `json:"speechVoices,omitempty"` // real | custom | off
	WebGPU                    string `json:"webgpu,omitempty"`       // real | off
	PortScanProtection        bool   `json:"portScanProtection,omitempty"`
	ScanWhitelist             string `json:"scanWhitelist,omitempty"`        // ports / host:port, comma or newline separated
	HardwareAcceleration      *bool  `json:"hardwareAcceleration,omitempty"` // nil = on
	RandomFingerprintOnLaunch bool   `json:"randomFingerprintOnLaunch,omitempty"`
	WindowMode                string `json:"windowMode,omitempty"` // auto | custom | maximized
	WindowWidth               int    `json:"windowWidth,omitempty"`
	WindowHeight              int    `json:"windowHeight,omitempty"`
	WindowX                   int    `json:"windowX,omitempty"`
	WindowY                   int    `json:"windowY,omitempty"`
	BlockImages               bool   `json:"blockImages,omitempty"`
	BlockVideo                bool   `json:"blockVideo,omitempty"`
	BlockSound                bool   `json:"blockSound,omitempty"`
	StartupParameters         string `json:"startupParameters,omitempty"`

	// ---- fingerprint extras (open-source kernel) ----
	// MediaIDAlias: with real media devices, show per-profile, per-origin
	// aliases instead of the real deviceId / groupId.
	MediaIDAlias bool `json:"mediaIdAlias,omitempty"`
	// ---- Firefox kernel (Profile.Kernel == "firefox") ----
	FFStrict         bool `json:"ffStrict,omitempty"`         // privacy.resistFingerprinting (excludes language follows IP)
	FFFontVisibility int  `json:"ffFontVisibility,omitempty"` // 0 = Firefox default, 1 base system fonts, 2 + language packs, 3 all
	FFWebGLOff       bool `json:"ffWebglOff,omitempty"`       // webgl.disabled
	FFUAOverride     bool `json:"ffUaOverride,omitempty"`     // write general.useragent.override = UserAgent
	GPC              bool `json:"gpc,omitempty"`              // Global Privacy Control

	// ---- NexBrowser kernel (Profile.Kernel == "nexcore", nexcore.go) ----
	NexUAMode        string `json:"nexUaMode,omitempty"`        // "" = kernel builds UA + Client Hints | custom = --user-agent
	NexStorageQuota  int    `json:"nexStorageQuota,omitempty"`  // GB, 0 = derived from the seed
	NexTaskbarHeight int    `json:"nexTaskbarHeight,omitempty"` // px, 0 = 48 (Windows) / none (macOS)
	NexSapiVoices    *bool  `json:"nexSapiVoices,omitempty"`    // nil = on for Windows
	NexFontMetrics   *bool  `json:"nexFontMetrics,omitempty"`   // nil = on for Windows
}

type Proxy struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Type           string `json:"type"` // none | http | https | socks5
	Host           string `json:"host"`
	Port           int    `json:"port"`
	User           string `json:"user"`
	Pass           string `json:"pass"`
	ChangeIP       string `json:"changeIpUrl"`
	Tag            string `json:"tag"`                      // batch label set on import, searchable
	RotateOnLaunch bool   `json:"rotateOnLaunch,omitempty"` // call ChangeIP before each launch
	Guessed        bool   `json:"typeGuessed,omitempty"`    // protocol inferred; the first check confirms it
	// subscription nodes (subscription.go): Type/Protocol is vless, ss, hysteria2…
	// for nodes that run through the mihomo core (core.go)
	SubID    string `json:"subId,omitempty"`    // owning subscription, "" = manual
	SubName  string `json:"subName,omitempty"`  // group label (subscription name)
	NodeKey  string `json:"nodeKey,omitempty"`  // stable hash of type+server+port+credential
	RawNode  string `json:"rawNode,omitempty"`  // the Clash proxy map as JSON (core config)
	Protocol string `json:"protocol,omitempty"` // http | https | socks5 | vless | vmess | ss | trojan | hysteria2 | tuic | anytls…
	Gone     bool   `json:"gone,omitempty"`     // left the source but a profile still uses it
	CoreOf   string `json:"-"`                  // set on the local listener proxy that stands in for a core node
	// last check result
	IP       string  `json:"ip"`
	Country  string  `json:"country"`
	City     string  `json:"city"`
	Timezone string  `json:"timezone"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	Latency  int64   `json:"latency"`   // warm round trip through the proxy, ms
	Connect  int64   `json:"connectMs"` // first request incl. proxy handshake, ms
	Region   string  `json:"region"`
	ISP      string  `json:"isp"`
	IPType   string  `json:"ipType"` // residential | hosting | mobile
	Speed    int64   `json:"speedKbps"`
	SpeedAt  int64   `json:"speedAt"`
	Error    string  `json:"error"`
	Status   string  `json:"status"` // unknown | ok | fail
	Checked  int64   `json:"checkedAt"`
}

type Profile struct {
	Native *NativeProfile `json:"native,omitempty"`
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Group  string         `json:"group"`
	Tags   []string       `json:"tags"`
	Notes  string         `json:"notes"`
	// ExternalID: the source platform's ID from a table import (AdsPower acc_id,
	// BitBrowser serial…); re-importing the same row updates this environment.
	ExternalID  string      `json:"externalId,omitempty"`
	Storage     string      `json:"storage"` // local | cloud
	ProxyID     string      `json:"proxyId"`
	InlineProxy *Proxy      `json:"inlineProxy,omitempty"`
	StartURLs   []string    `json:"startUrls"`
	Cookies     string      `json:"cookies"` // JSON array to import on next start
	Fingerprint Fingerprint `json:"fingerprint"`
	CreatedAt   int64       `json:"createdAt"`
	LastRun     int64       `json:"lastRun"`
	CloudVer    int64       `json:"cloudVersion"`
	SyncedAt    int64       `json:"syncedAt"`
	KeepLocal   int64       `json:"keepLocalVersion,omitempty"` // user kept local over this cloud version
	ChunkKey    string      `json:"chunkKey,omitempty"`         // incremental sync: per-profile chunk key (base64)
	// Kernel: "" = custom kernel (Undetectable) when the device allows it,
	// "chromium" = open-source Chromium / Chrome. Phones, tablets, Macs, Linux,
	// Chromebooks and TVs always run on the open-source kernel.
	Kernel string `json:"kernel,omitempty"`
	// Extension Center: IDs of extensions loaded with --load-extension at launch.
	ExtensionIDs []string `json:"extensionIds,omitempty"`
	// Recycle bin (最近删除): set on records kept in Store.Trash.
	Trashed           bool   `json:"trashed,omitempty"`
	TrashedAt         int64  `json:"trashedAt,omitempty"`
	TrashDir          string `json:"trashDir,omitempty"`          // where the data folder is kept
	TrashCloudDeleted bool   `json:"trashCloudDeleted,omitempty"` // the cloud copy was deleted too
	// profile sharing: set on a copy received from another user on the same
	// sync server (read-only config, never pushed to this user's cloud).
	ShareID      string `json:"shareId,omitempty"`
	SharedFrom   string `json:"sharedFrom,omitempty"`
	ShareMode    string `json:"shareMode,omitempty"` // session | config
	ShareExpires int64  `json:"shareExpires,omitempty"`
	// 启动时打开指纹检测页 (fpcheck.go): per-profile override of the global setting.
	FpCheck     string `json:"fpCheck,omitempty"`     // "" = 跟随全局 | on | off
	FpCheckSite string `json:"fpCheckSite,omitempty"` // "" = global site | site key | builtin | custom
	FpCheckURL  string `json:"fpCheckUrl,omitempty"`  // custom site
	FpCheckFreq string `json:"fpCheckFreq,omitempty"` // "" = 跟随全局 | once | every
	FpCheckAt   int64  `json:"fpCheckAt,omitempty"`   // when the check page was opened (仅首次启动)
	// 同步内容 override (syncscope.go): "" = 跟随全局 | lite | standard | full.
	SyncContent string `json:"syncContent,omitempty"`
	// 代理商账号 (Gateway.tsx): saved sub-account + default choices per
	// provider ("711", "cli", "zoo"), so new environments only pick a country.
	Gateways map[string]GatewayAccount `json:"gateways,omitempty"`
}

// GatewayAccount is one rotating-residential provider account on the settings page.
type GatewayAccount struct {
	User  string `json:"user"`
	Pass  string `json:"pass"`
	CC    string `json:"cc,omitempty"`    // default country ("*" = global random)
	State string `json:"state,omitempty"` // default US state
	Mins  int    `json:"mins,omitempty"`  // default sticky minutes
	Entry string `json:"entry,omitempty"` // default entry host
	Proto string `json:"proto,omitempty"` // http | socks5
}

// needsOpenKernel: the custom kernel only carries Windows desktop templates.
func needsOpenKernel(fp Fingerprint) bool {
	t := fp.DeviceType
	return fp.OS != "windows" || !(t == "" || t == "desktop" || t == "laptop")
}

func (p *Profile) useChromium() bool {
	return p.Kernel != "firefox" && !p.useNex() && (p.Kernel == "chromium" || needsOpenKernel(p.Fingerprint))
}

// nexOK: the NexBrowser kernel only carries Windows and macOS desktop profiles.
func nexOK(fp Fingerprint) bool {
	t := fp.DeviceType
	return (fp.OS == "windows" || fp.OS == "macos") && (t == "" || t == "desktop" || t == "laptop")
}

// useNex: the NexBrowser kernel (nexcore.go).
func (p *Profile) useNex() bool { return p.Kernel == "nexcore" && nexOK(p.Fingerprint) }

// useFirefox: the Firefox kernel (desktop only).
func (p *Profile) useFirefox() bool { return p.Kernel == "firefox" }

type Settings struct {
	UndetectableKit string `json:"undetectableKit"`
	KernelPath      string `json:"kernelPath"`
	KernelMode      string `json:"kernelMode"`   // always undetectable
	ChromiumPath    string `json:"chromiumPath"` // open-source kernel: Chromium / Chrome / your own build ("" = auto-detect)
	// NexBrowser kernel (nexcore.go)
	NexRuntime   string `json:"nexRuntime,omitempty"`   // nex-runtime dir ("" = auto: NexBrowser's, else our own)
	NexChannel   string `json:"nexChannel,omitempty"`   // chrome | nexcore ("" = chrome)
	NexMajor     string `json:"nexMajor,omitempty"`     // kernel major for launches ("" = newest installed)
	NexDriverVer bool   `json:"nexDriverVer,omitempty"` // keep the driver version in ANGLE strings
	// 硬件池 (hwpool.go): off = the old device library instead of least-used draws.
	HWPoolOff bool `json:"hwPoolOff,omitempty"`
	// 新建环境模板 (newtpl.go): applied to quick create, bulk create and table import.
	NewTpl          NewProfileTemplate `json:"newTpl"`
	NexSearchEngine string             `json:"nexSearchEngine,omitempty"` // --fingerprint-search-engine ("" = not passed)
	ProfilesDir     string             `json:"profilesDir"`
	APIPort         int                `json:"apiPort"`
	// 远程访问 (remote.go): web preview wall + remote control for other devices.
	RemoteOn    bool   `json:"remoteOn,omitempty"`
	RemotePort  int    `json:"remotePort,omitempty"`  // 0 = 25330
	RemotePass  string `json:"remotePass,omitempty"`  // access password, at least 6 characters
	RemoteScope string `json:"remoteScope,omitempty"` // lan (default) | local | any
	// 公网访问 (tunnel.go)
	RemoteTunnel   string `json:"remoteTunnel,omitempty"`   // "" | cloudflared | tailscale
	RemoteCFToken  string `json:"remoteCFToken,omitempty"`  // named tunnel token ("" = quick tunnel)
	RemoteCFHost   string `json:"remoteCFHost,omitempty"`   // hostname of the named tunnel, for display
	RemoteGHMirror string `json:"remoteGHMirror,omitempty"` // optional GitHub download prefix
	APIEnabled     bool   `json:"apiEnabled"`
	APIKey         string `json:"apiKey"`    // required by the local API (X-API-Key header or ?key=)
	APIKeyOff      bool   `json:"apiKeyOff"` // allow calls without the key (Host / Origin checks stay on)
	DefaultOS      string `json:"defaultOS"`
	SyncServer     string `json:"syncServer"`
	SyncToken      string `json:"syncToken"`
	SyncPassword   string `json:"syncPassword"`
	AutoSyncOff    bool   `json:"autoSyncOff"` // auto sync is on by default once sync is configured
	// Start-up prompt when the cloud has newer copies: wait this many seconds,
	// then apply SyncPromptAction ("pull" or "keep"). 0 = apply at once, no prompt.
	SyncPromptSecs   int    `json:"syncPromptSecs"`
	SyncPromptAction string `json:"syncPromptAction"`
	DeviceName       string `json:"deviceName"`
	DeviceID         string `json:"deviceId"`
	Theme            string `json:"theme"`
	ProxyCheckMins   int    `json:"proxyCheckMins"` // background re-check of every proxy; 0 = off
	// One-click open-source kernel install: download source (mirror|official|custom) and custom URL.
	KernelSource string `json:"kernelSource,omitempty"`
	KernelURL    string `json:"kernelUrl,omitempty"`
	// 多窗口同步器: last options and selections of the dialog.
	Syncer *SyncerPrefs `json:"syncer,omitempty"`
	// cloud delete: last choice in the delete dialog ("local" | "cloud").
	DeleteMode string `json:"deleteMode,omitempty"`
	// Recycle bin: days a deleted profile is kept before it is purged (0 = 30).
	TrashDays int `json:"trashDays,omitempty"`
	// session store: also sync LocalStorage / IndexedDB / partitioned cookies
	// with the login snapshot (nil = on), and its size cap in MB (0 = 32).
	SyncSessionStorage *bool `json:"syncSessionStorage,omitempty"`
	SessionStoreCapMB  int   `json:"sessionStoreCapMB,omitempty"`
	// terminal launcher: last choices on the 终端 page.
	Terminal *TerminalPrefs `json:"terminal,omitempty"`
	// Firefox kernel: firefox.exe ("" = auto-detect).
	FirefoxPath string `json:"firefoxPath,omitempty"`
	// app shell: tray, updater, site shortcuts catalog.
	CloseToTrayOff bool   `json:"closeToTrayOff,omitempty"` // closing the window quits instead of hiding to the tray
	UpdateAutoOff  bool   `json:"updateAutoOff,omitempty"`  // no automatic update check (start + every 6 h)
	UpdateURL      string `json:"updateUrl,omitempty"`      // custom latest.json URL ("" = the sync server)
	UpdateGitHub   string `json:"updateGithub,omitempty"`   // fallback: owner/repo of a PUBLIC GitHub repo with releases
	CatalogURL     string `json:"catalogUrl,omitempty"`     // custom catalog.json URL ("" = the sync server)
	// default browser: profile that opens external links (http/https/file)
	// when GhostBrowser is the system browser. Device-local: never synced.
	DefaultProfileID string `json:"defaultProfileId,omitempty"`
	// 启动时打开指纹检测页 (fpcheck.go), synced with the other settings.
	FpCheckOn   bool   `json:"fpCheckOn,omitempty"`
	FpCheckSite string `json:"fpCheckSite,omitempty"` // site key ("" = browserscan) | builtin | custom
	FpCheckURL  string `json:"fpCheckUrl,omitempty"`  // custom site
	FpCheckOnce bool   `json:"fpCheckOnce,omitempty"` // only on a profile's first launch
	// 同步内容 (syncscope.go): "" / lite = 精简, standard = 标准, full = 完整.
	// Synced with the other settings; a profile may override it.
	SyncContent string `json:"syncContent,omitempty"`
}

type RunState struct {
	ProfileID string `json:"profileId"`
	PID       int    `json:"pid"`
	DebugPort int    `json:"debugPort"`
	WSURL     string `json:"wsUrl"`
	Started   int64  `json:"startedAt"`
	// Firefox kernel: WSURL stays empty (no CDP); BiDiURL is its WebDriver BiDi endpoint.
	Kernel  string `json:"kernel,omitempty"`
	BiDiURL string `json:"bidiUrl,omitempty"`
}
