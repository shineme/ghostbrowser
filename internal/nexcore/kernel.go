package nexcore

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bodgit/sevenzip"
)

// 内核清单契约（实测 POST /client_update body {"clientVersion":"x"}）：
//
//	data.cores[] = {id,type:"CORE",os,arch,version,url,title,desc,musted,coreType}
//	url          = "https://oss.nexbrowser.net/...7z?<ts>,https://oss.nexbrowser.cn/...7z?<ts>"
//	               逗号分隔双镜像（.net 海外 / .cn 国内）
//	coreType     = "chrome" | "nexcore"（特调内核，包名 NexCore-<major>-win-x64.7z）
//	musted       = "ON" 是累计强制最低版本线，不是「这一条必须更新」：
//	               实测 146/151/154=ON、156=OFF，即低于 154 强升、156 可选。
//
// 落盘布局对齐 NexBrowser，便于直接复用已下好的内核：
//
//	<runtime>/core-libs/<major>/      chrome 通道
//	<runtime>/nexcore-libs/<major>/   nexcore 通道
//	<runtime>/core-libs/<major>/nex-kernel-release.json  来源留档

type CoreEntry struct {
	ID       int    `json:"id"`
	Type     string `json:"type"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Version  string `json:"version"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	TitleEn  string `json:"titleEn"`
	Desc     string `json:"desc"`
	DescEn   string `json:"descEn"`
	Musted   string `json:"musted"`
	CoreType string `json:"coreType"`
}

// MirrorURLs 拆双镜像并剥掉 ?缓存串。返回顺序即回退顺序。
func (c CoreEntry) MirrorURLs() []string {
	var out []string
	for _, u := range strings.Split(c.URL, ",") {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}

func (c CoreEntry) BaseURL() string {
	ms := c.MirrorURLs()
	if len(ms) == 0 {
		return ""
	}
	if i := strings.IndexByte(ms[0], '?'); i > 0 {
		return ms[0][:i]
	}
	return ms[0]
}

// Major 返回内核主版本号（清单里就是 "156" 这种纯数字，容错取首段）。
func (c CoreEntry) Major() string {
	v := strings.TrimSpace(c.Version)
	if i := strings.IndexByte(v, '.'); i > 0 {
		v = v[:i]
	}
	return v
}

func (c CoreEntry) Mandatory() bool { return strings.EqualFold(c.Musted, "ON") }

type UpdateManifest struct {
	ClientVersion string      `json:"-"`
	Client        *CoreEntry  `json:"client"`
	Forward       *CoreEntry  `json:"forward"`
	Resource      *CoreEntry  `json:"resource"`
	Cores         []CoreEntry `json:"cores"`
	Plugins       []CoreEntry `json:"plugins"`
	FetchedAt     time.Time   `json:"fetched_at"`
}

// CoresFor 按通道过滤并按 major 降序。
func (m *UpdateManifest) CoresFor(coreType string) []CoreEntry {
	var out []CoreEntry
	for _, c := range m.Cores {
		if coreType == "" || strings.EqualFold(c.CoreType, coreType) {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, _ := strconv.Atoi(out[i].Major())
		b, _ := strconv.Atoi(out[j].Major())
		return a > b
	})
	return out
}

// IsMandatoryUpgrade 判断本地 major 是否低于强制线。
// 强制线 = musted=="ON" 的最高 major。低于它就必须升，这是上游的运营策略。
func IsMandatoryUpgrade(localMajor string, cores []CoreEntry) (bool, string) {
	line, lm := 0, ""
	for _, c := range cores {
		if !c.Mandatory() {
			continue
		}
		n, err := strconv.Atoi(c.Major())
		if err == nil && n > line {
			line, lm = n, c.Major()
		}
	}
	if line == 0 {
		return false, ""
	}
	cur, err := strconv.Atoi(localMajor)
	if err != nil || cur < line {
		return true, lm
	}
	return false, lm
}

// KernelStatus 是 GUI 内核管理页要展示的一行。
type KernelStatus struct {
	Major       string `json:"major"`
	CoreType    string `json:"core_type"`
	Installed   bool   `json:"installed"`
	Dir         string `json:"dir"`
	ExePath     string `json:"exe_path"`
	RealVersion string `json:"real_version"` // 回读 chrome.dll 文件版本
	SizeBytes   int64  `json:"size_bytes"`
	Available   bool   `json:"available"` // 上游清单里有
	Mandatory   bool   `json:"mandatory"`
	EntryID     int    `json:"entry_id"`
	URL         string `json:"url"`
	Outdated    bool   `json:"outdated"`
	Note        string `json:"note"`
}

// KernelManager 负责清单拉取、双镜像探活、7z 下载解压、版本回读。
// Paths is where kernels live: Runtime holds core-libs/ and nexcore-libs/
// (the same layout as NexBrowser's nex-runtime), Tmp holds downloads.
type Paths struct {
	Runtime string
	Tmp     string
}

func (p Paths) coreLibs() string { return filepath.Join(p.Runtime, "core-libs") }

type KernelManager struct {
	paths   Paths
	http    *http.Client
	mu      sync.Mutex
	cache   *UpdateManifest
	cacheAt time.Time
	// 下载进度回调（percent, stage, downloaded, total）。
	OnProgress func(major string, percent float64, stage string, downloaded, total int64)
	// OnMirror reports the mirror the download picked.
	OnMirror func(url string)
}

func NewKernelManager(paths Paths) *KernelManager {
	return &KernelManager{
		paths: paths,
		http: &http.Client{Timeout: 0, Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConns:          8,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ExpectContinueTimeout: 2 * time.Second,
			DialContext:           (&net.Dialer{Timeout: 12 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		}},
	}
}

const manifestTTL = 10 * time.Minute

// FetchManifest 拉取 /client_update。免鉴权端点，但沿用同一套请求头以免被判成异常客户端。
// 结果缓存 10 分钟：清单变化很慢（实测 updatedAt 以天计），不必每次开 GUI 都打。
func (k *KernelManager) FetchManifest(ctx context.Context, clientVersion string, headers map[string]string) (*UpdateManifest, error) {
	k.mu.Lock()
	if k.cache != nil && time.Since(k.cacheAt) < manifestTTL {
		m := k.cache
		k.mu.Unlock()
		return m, nil
	}
	k.mu.Unlock()

	base := headers["__base"]
	if base == "" {
		base = "https://api.nexbrowser.net"
	}
	body, _ := json.Marshal(map[string]string{"clientVersion": clientVersion})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/client_update", strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("source", "app")
	req.Header.Set("appVersion", clientVersion)
	req.Header.Set("os", runtime.GOOS)
	for kk, vv := range headers {
		if strings.HasPrefix(kk, "__") {
			continue
		}
		req.Header.Set(kk, vv)
	}
	resp, err := k.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("拉取内核清单失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("client_update HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var env struct {
		Code json.Number     `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<24)).Decode(&env); err != nil {
		return nil, fmt.Errorf("client_update 响应解析失败: %w", err)
	}
	if env.Code.String() != "0" {
		return nil, fmt.Errorf("client_update code=%s msg=%s", env.Code.String(), env.Msg)
	}
	var m UpdateManifest
	if err := json.Unmarshal(env.Data, &m); err != nil {
		return nil, fmt.Errorf("解析 cores 清单失败: %w", err)
	}
	m.ClientVersion = clientVersion
	m.FetchedAt = time.Now()

	k.mu.Lock()
	k.cache, k.cacheAt = &m, time.Now()
	k.mu.Unlock()
	return &m, nil
}

func (k *KernelManager) InvalidateCache() {
	k.mu.Lock()
	k.cache, k.cacheAt = nil, time.Time{}
	k.mu.Unlock()
}

// DirFor 返回某通道某 major 的安装目录。
func (k *KernelManager) DirFor(coreType, major string) string {
	if strings.EqualFold(coreType, "nexcore") {
		return filepath.Join(k.paths.Runtime, "nexcore-libs", major)
	}
	return filepath.Join(k.paths.coreLibs(), major)
}

// InstalledKernels 扫描本地已装内核。目录名只存 major，可信版本靠回读 exe。
func (k *KernelManager) InstalledKernels() []KernelStatus {
	var out []KernelStatus
	for _, chanDir := range []struct{ coreType, dir string }{
		{"chrome", k.paths.coreLibs()},
		{"nexcore", filepath.Join(k.paths.Runtime, "nexcore-libs")},
	} {
		ents, err := os.ReadDir(chanDir.dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			// 实测正则 core-libs[/\\](\d+)：只认纯数字目录，其它一律忽略，
			// 避免把 .tmp / 备份目录当内核。
			if _, err := strconv.Atoi(e.Name()); err != nil {
				continue
			}
			st := KernelStatus{Major: e.Name(), CoreType: chanDir.coreType, Installed: true,
				Dir: filepath.Join(chanDir.dir, e.Name())}
			if exe, err := k.Executable(st.Dir); err == nil {
				st.ExePath = exe
				st.RealVersion = FileVersion(exe)
				st.SizeBytes = dirSize(st.Dir)
				if st.RealVersion == "" {
					// 对应上游日志 executable version unavailable; directory version is not trusted
					st.Note = "版本未能从 exe 回读，目录版本不可信"
				}
			} else {
				st.Note = err.Error()
			}
			out = append(out, st)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CoreType != out[j].CoreType {
			return out[i].CoreType < out[j].CoreType
		}
		a, _ := strconv.Atoi(out[i].Major)
		b, _ := strconv.Atoi(out[j].Major)
		return a > b
	})
	return out
}

// Status 合并本地与上游清单，给 GUI 一张完整表。
func (k *KernelManager) Status(ctx context.Context, clientVersion string, headers map[string]string) ([]KernelStatus, error) {
	installed := k.InstalledKernels()
	m, mErr := k.FetchManifest(ctx, clientVersion, headers)
	byKey := map[string]KernelStatus{}
	for _, s := range installed {
		byKey[s.CoreType+"/"+s.Major] = s
	}
	if mErr != nil {
		// 离线也能用：本地清单照出，只标注「上游不可达」。
		for key := range byKey {
			s := byKey[key]
			s.Note = strings.TrimSpace(s.Note + " 上游清单不可达：" + mErr.Error())
			byKey[key] = s
		}
		out := make([]KernelStatus, 0, len(byKey))
		for _, s := range byKey {
			out = append(out, s)
		}
		return out, nil
	}
	// 每个通道的最高可用 major，用于标 outdated。
	newest := map[string]int{}
	for _, c := range m.Cores {
		n, err := strconv.Atoi(c.Major())
		if err != nil {
			continue
		}
		if n > newest[c.CoreType] {
			newest[c.CoreType] = n
		}
	}
	var out []KernelStatus
	seen := map[string]bool{}
	for _, c := range m.Cores {
		key := c.CoreType + "/" + c.Major()
		st := byKey[key]
		st.Major, st.CoreType = c.Major(), c.CoreType
		st.Available, st.EntryID, st.URL = true, c.ID, c.BaseURL()
		st.Mandatory = c.Mandatory()
		if n, err := strconv.Atoi(st.Major); err == nil && n < newest[c.CoreType] && st.Installed {
			st.Outdated = true
		}
		out = append(out, st)
		seen[key] = true
	}
	for key, st := range byKey {
		if !seen[key] {
			if n, err := strconv.Atoi(st.Major); err == nil && n < newest[st.CoreType] {
				st.Outdated = true
			}
			out = append(out, st)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CoreType != out[j].CoreType {
			return out[i].CoreType < out[j].CoreType
		}
		a, _ := strconv.Atoi(out[i].Major)
		b, _ := strconv.Atoi(out[j].Major)
		return a > b
	})
	return out, nil
}

// Executable 找出内核目录里的浏览器主程序。
// 命名不固定（chrome.exe / NexCore.exe / browser.exe），按优先级探测。
func (k *KernelManager) Executable(dir string) (string, error) {
	candidates := []string{"chrome.exe", "NexCore.exe", "nexcore.exe", "browser.exe", "NexBrowser.exe"}
	if runtime.GOOS != "windows" {
		candidates = []string{"chrome", "nexcore", "browser"}
	}
	for _, name := range candidates {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if runtime.GOOS == "windows" {
			if strings.EqualFold(n, "chrome.exe") {
				return filepath.Join(dir, n), nil
			}
			continue
		}
		if n == "chrome" {
			return filepath.Join(dir, n), nil
		}
	}
	return "", fmt.Errorf("内核目录未找到可执行文件: %s", dir)
}

// Resolve 把「档案要的 coreType+coreVersion」解析成可执行文件路径。
// 版本为空则用默认；本地没有则报 ErrKernelMissing，由上层触发下载。
var ErrKernelMissing = fmt.Errorf("kernel_not_installed")

func (k *KernelManager) Resolve(coreType, coreVersion string) (dir, exe string, err error) {
	if coreVersion == "" {
		coreVersion = k.PreferredMajor(coreType)
	}
	if coreVersion == "" {
		return "", "", fmt.Errorf("%w: 本地没有任何 %s 内核", ErrKernelMissing, coreType)
	}
	if i := strings.IndexByte(coreVersion, '.'); i > 0 {
		coreVersion = coreVersion[:i]
	}
	dir = k.DirFor(coreType, coreVersion)
	exe, err = k.Executable(dir)
	if err != nil {
		return dir, "", fmt.Errorf("%w: %s/%s", ErrKernelMissing, coreType, coreVersion)
	}
	return dir, exe, nil
}

// PreferredMajor 返回本地已装的最高 major；没有则空串。
func (k *KernelManager) PreferredMajor(coreType string) string {
	best, bn := "", 0
	for _, s := range k.InstalledKernels() {
		if !strings.EqualFold(s.CoreType, coreType) {
			continue
		}
		if n, err := strconv.Atoi(s.Major); err == nil && n > bn {
			best, bn = s.Major, n
		}
	}
	return best
}

// PickMirror 复刻上游的「TCP 探活选镜像」：对每个候选做 host:port 连接探测，
// 通且 RTT 最小的优先；全部失败时退回第一个（对应上游日志
// download url tcp probe failed, fallback to first candidate）。
func PickMirror(ctx context.Context, urls []string, probe bool) string {
	if len(urls) == 0 {
		return ""
	}
	if len(urls) == 1 || !probe {
		return urls[0]
	}
	type r struct {
		url  string
		rttl time.Duration
		ok   bool
	}
	ch := make(chan r, len(urls))
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, u := range urls {
		go func(u string) {
			_, port, ok := hostPort(u)
			if !ok {
				ch <- r{url: u}
				return
			}
			start := time.Now()
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(hostOf(u), port))
			if err != nil {
				ch <- r{url: u}
				return
			}
			_ = c.Close()
			ch <- r{url: u, rttl: time.Since(start), ok: true}
		}(u)
	}
	var best r
	for i := 0; i < len(urls); i++ {
		select {
		case got := <-ch:
			if got.ok && (!best.ok || got.rttl < best.rttl) {
				best = got
			}
		case <-ctx.Done():
		}
	}
	if best.ok {
		return best.url
	}
	return urls[0]
}

func hostOf(u string) string {
	s := u[strings.Index(u, "://")+3:]
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	return s
}

func hostPort(u string) (string, string, bool) {
	h := hostOf(u)
	if h == "" {
		return "", "", false
	}
	if strings.Contains(u, ":443") {
		return h, "443", true
	}
	if strings.HasPrefix(u, "https://") {
		return h, "443", true
	}
	return h, "80", true
}

// Download 下载并安装一个内核。流程严格照上游状态机：
// 下载 -> 校验 -> 解压到临时目录 -> 换目录 -> 清缓存。
// 换目录前不动老版本，失败可回滚（对应 recoverKernelRuntimeTransactions）。
func (k *KernelManager) Download(ctx context.Context, entry CoreEntry, probeMirror bool) (string, error) {
	urls := entry.MirrorURLs()
	if len(urls) == 0 {
		return "", fmt.Errorf("内核缺少下载地址")
	}
	major := entry.Major()
	target := k.DirFor(entry.CoreType, major)
	tmpRoot := filepath.Join(k.paths.Tmp, fmt.Sprintf("kernel-%s-%s-%d", entry.CoreType, major, time.Now().UnixNano()))
	if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpRoot)

	archive := filepath.Join(tmpRoot, filepath.Base(entry.BaseURL()))
	staging := filepath.Join(tmpRoot, "extract")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return "", err
	}

	pick := PickMirror(ctx, urls, probeMirror)
	if k.OnMirror != nil {
		k.OnMirror(pick)
	}
	k.progress(major, 0, "downloading", 0, 0)
	if err := k.downloadFile(ctx, pick, archive, func(done, total int64) {
		pct := 0.0
		if total > 0 {
			pct = float64(done) / float64(total) * 100
		}
		k.progress(major, pct, "downloading", done, total)
	}); err != nil {
		// 镜像级回退：探活选中的挂了，顺序试其余（对应 hasNextMirror）。
		fallback := false
		for _, u := range urls {
			if u == pick {
				continue
			}
			if err2 := k.downloadFile(ctx, u, archive, func(done, total int64) {
				pct := 0.0
				if total > 0 {
					pct = float64(done) / float64(total) * 100
				}
				k.progress(major, pct, "downloading", done, total)
			}); err2 == nil {
				pick, err = u, nil
				fallback = true
				break
			}
		}
		if !fallback {
			return "", fmt.Errorf("下载失败（所有镜像）: %w", err)
		}
	}

	k.progress(major, 100, "extracting", 0, 0)
	if err := ExtractArchive(archive, staging); err != nil {
		return "", fmt.Errorf("解压失败: %w", err)
	}
	// 7z 里可能包一层目录，找到真正含可执行文件的那层。
	root, err := findKernelRoot(staging)
	if err != nil {
		return "", err
	}

	k.progress(major, 100, "installing", 0, 0)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	backup := target + ".old-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	hadOld := false
	if _, err := os.Stat(target); err == nil {
		hadOld = true
		if err := os.Rename(target, backup); err != nil {
			return "", fmt.Errorf("备份旧内核失败: %w", err)
		}
	}
	if err := os.Rename(root, target); err != nil {
		if hadOld {
			_ = os.Rename(backup, target) // 回滚
		}
		return "", fmt.Errorf("换目录失败: %w", err)
	}
	if hadOld {
		go func(p string) { _ = os.RemoveAll(p) }(backup)
	}

	// 留档来源（NexBrowser 也是这么做的：core-libs/156/nex-kernel-release.json）
	meta, _ := json.MarshalIndent(map[string]any{
		"coreType":  entry.CoreType,
		"version":   entry.Version,
		"url":       entry.URL,
		"id":        entry.ID,
		"installed": time.Now().Format(time.RFC3339),
		"source":    "nexgo",
	}, "", "  ")
	_ = os.WriteFile(filepath.Join(target, "nexgo-kernel-release.json"), meta, 0o644)

	exe, err := k.Executable(target)
	if err != nil {
		return target, err
	}
	if v := FileVersion(exe); v != "" {
		k.logf("内核 %s/%s 安装完成，回读版本 %s", entry.CoreType, major, v)
	}
	k.progress(major, 100, "done", 0, 0)
	return target, nil
}

func (k *KernelManager) progress(major string, pct float64, stage string, done, total int64) {
	if k.OnProgress != nil {
		k.OnProgress(major, pct, stage, done, total)
	}
}

func (k *KernelManager) logf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "[kernel] "+format+"\n", a...)
}

func (k *KernelManager) downloadFile(ctx context.Context, url, dst string, onProgress func(done, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := k.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	total := resp.ContentLength
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 256*1024)
	var done int64
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if onProgress != nil {
				onProgress(done, total)
			}
		}
		if err == io.EOF {
			return f.Close()
		}
		if err != nil {
			return err
		}
	}
}

// ExtractArchive 支持 7z（上游内核包格式）与 zip。
func ExtractArchive(archive, dest string) error {
	low := strings.ToLower(archive)
	switch {
	case strings.HasSuffix(low, ".7z"):
		return extract7z(archive, dest)
	case strings.HasSuffix(low, ".zip"):
		return extractZip(archive, dest)
	default:
		if err := extract7z(archive, dest); err == nil {
			return nil
		}
		return extractZip(archive, dest)
	}
}

func extract7z(archive, dest string) error {
	r, err := sevenzip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		p := filepath.Join(dest, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(p, filepath.Clean(dest)+string(os.PathSeparator)) && filepath.Clean(dest) != filepath.Clean(p) {
			return fmt.Errorf("压缩包内路径越界: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, os.FileMode(f.Mode()).Perm()|0o200)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		rc.Close()
		out.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func extractZip(archive, dest string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		p := filepath.Join(dest, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(p, filepath.Clean(dest)+string(os.PathSeparator)) && filepath.Clean(dest) != filepath.Clean(p) {
			return fmt.Errorf("压缩包内路径越界: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		rc.Close()
		out.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// fsDirEntry 是 fs.DirEntry 的短别名，供 WalkDir 回调使用。
type fsDirEntry = fs.DirEntry

// findKernelRoot 定位解压结果里真正含 chrome.exe 的目录。
func findKernelRoot(root string) (string, error) {
	names := map[string]bool{"chrome.exe": true, "chrome": true, "NexCore.exe": true, "browser.exe": true}
	if fi, err := os.Stat(root); err == nil && fi.IsDir() {
		for n := range names {
			if _, err := os.Stat(filepath.Join(root, n)); err == nil {
				return root, nil
			}
		}
	}
	var found string
	_ = filepath.WalkDir(root, func(p string, d fsDirEntry, err error) error {
		if err != nil || found != "" || d == nil || !d.IsDir() {
			return nil
		}
		for n := range names {
			if fi, err := os.Stat(filepath.Join(p, n)); err == nil && !fi.IsDir() {
				found = p
				return filepath.SkipAll
			}
		}
		return nil
	})
	if found != "" {
		return found, nil
	}
	// 只有一个子目录就用它。
	ents, _ := os.ReadDir(root)
	var dirs []string
	for _, e := range ents {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	if len(dirs) == 1 {
		return dirs[0], nil
	}
	return "", fmt.Errorf("解压后未找到内核可执行文件（%s）", root)
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fsDirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}

// DeleteKernel 卸载。运行中的内核不允许删（对应 WINDOW_RUNNING_KERNEL_UPGRADE_LOCKED）。
func (k *KernelManager) DeleteKernel(coreType, major string, runningDirs map[string]bool) error {
	dir := k.DirFor(coreType, major)
	if runningDirs[dir] {
		return fmt.Errorf("内核正在被使用，无法删除: %s", dir)
	}
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("内核未安装: %s", dir)
	}
	return os.RemoveAll(dir)
}

// FileVersion reads the kernel's real version. The host app sets it (the
// version folder next to chrome.exe); nil means unknown.
var FileVersionFunc func(path string) string

func FileVersion(path string) string {
	if FileVersionFunc == nil {
		return ""
	}
	return FileVersionFunc(path)
}
