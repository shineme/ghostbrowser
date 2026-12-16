package main

// 服务器模式（Linux VPS）：不开窗口，所有管理都走远程访问的「环境管理」网页 /app。
//
//   ghostbrowser --server --password 你的密码 [--port 25330] [--scope any|lan|local]
//                [--data /var/lib/ghostbrowser] [--chromium /usr/bin/chromium]
//                [--cf-token "cloudflared service install eyJ…"] [--cf-host ghost.example.com]
//
// Built for Linux with CGO_ENABLED=0 and no "desktop" tag, so the binary is
// static and needs no WebKit; Wails is linked but wails.Run is never called.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// headless is true in server mode: every Wails window/runtime call is skipped.
var headless bool

var serverStop = make(chan struct{})
var serverStopOnce sync.Once

// serverQuit ends server mode (退出 from the remote page, or a signal).
func serverQuit() { serverStopOnce.Do(func() { close(serverStop) }) }

// serverFlags: Chromium switches a box without a desktop needs. Real X
// (Xvfb via the systemd unit) is preferred; with no DISPLAY at all the
// kernel runs --headless=new, which the remote page still streams.
func serverFlags() []string {
	if !headless || runtime.GOOS == "windows" {
		return nil
	}
	// A VPS has no GPU: without SwiftShader Chrome turns WebGL off, and a
	// missing WebGL context is itself a red flag. The renderer string seen by
	// pages is still the fingerprint's own (injected), not SwiftShader's.
	out := []string{"--disable-dev-shm-usage", "--use-gl=angle", "--use-angle=swiftshader", "--enable-unsafe-swiftshader", "--ignore-gpu-blocklist",
		// 2D canvas on the CPU, like OffscreenCanvas: with GPU raster in Xvfb the two
		// export different bytes for one drawing, which checkers call tampering
		"--disable-accelerated-2d-canvas"}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		out = append(out, "--headless=new")
	}
	if os.Geteuid() == 0 { // Chromium refuses to run as root with its sandbox
		out = append(out, "--no-sandbox")
	}
	return out
}

func isServerArgs(args []string) bool {
	for _, a := range args {
		if a == "--server" || a == "-server" {
			return true
		}
	}
	return false
}

type serverOpts struct {
	Port     int
	Password string
	Scope    string
	Data     string
	Chromium string
	CFToken  string
	CFHost   string
}

func parseServerArgs(args []string) (serverOpts, error) {
	var o serverOpts
	fs := flag.NewFlagSet("ghostbrowser --server", flag.ContinueOnError)
	fs.Bool("server", true, "服务器模式")
	fs.IntVar(&o.Port, "port", 0, "远程访问端口（默认沿用设置，初始 25330）")
	fs.StringVar(&o.Password, "password", os.Getenv("GB_PASSWORD"), "访问密码，至少 6 位（也可用环境变量 GB_PASSWORD）")
	fs.StringVar(&o.Scope, "scope", "", "谁能访问：any（任何地址，默认）| lan（仅内网）| local（仅本机，配合隧道）")
	fs.StringVar(&o.Data, "data", os.Getenv("GB_DATA"), "数据目录（默认 ~/.config/GhostBrowser，也可用 GB_DATA）")
	fs.StringVar(&o.Chromium, "chromium", "", "Chromium/Chrome 路径（默认自动查找）")
	fs.StringVar(&o.CFToken, "cf-token", os.Getenv("GB_CF_TOKEN"), "Cloudflare 隧道令牌，或整行安装命令")
	fs.StringVar(&o.CFHost, "cf-host", "", "隧道绑定的域名，例如 ghost.example.com")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if o.Scope != "" && remoteScope(o.Scope) != o.Scope {
		return o, fmt.Errorf("--scope 只能是 any、lan 或 local")
	}
	if o.Password != "" && len([]rune(o.Password)) < 6 {
		return o, fmt.Errorf("--password 至少 6 位")
	}
	return o, nil
}

// serverSettings folds the command-line options into the stored settings.
// Remote access is always on in server mode.
func serverSettings(st Settings, o serverOpts) (Settings, error) {
	st.RemoteOn = true
	if o.Port > 0 {
		st.RemotePort = o.Port
	}
	if o.Password != "" {
		st.RemotePass = o.Password
	}
	if len([]rune(st.RemotePass)) < 6 {
		return st, fmt.Errorf("首次运行请用 --password 设置访问密码（至少 6 位）")
	}
	if o.Scope != "" {
		st.RemoteScope = o.Scope
	} else if st.RemoteScope == "" || st.RemoteScope == "lan" {
		st.RemoteScope = "any" // a VPS has no LAN worth limiting to
	}
	if o.Chromium != "" {
		st.ChromiumPath = o.Chromium
	}
	if tok := cfTokenOf(o.CFToken); tok != "" {
		st.RemoteTunnel, st.RemoteCFToken = "cloudflared", tok
		if st.RemoteScope == "any" && o.Scope == "" {
			st.RemoteScope = "local" // behind the tunnel only
		}
	}
	if h := strings.TrimSpace(o.CFHost); h != "" {
		st.RemoteCFHost = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://"), "/")
	}
	return st, nil
}

func runServer(args []string) int {
	o, err := parseServerArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if o.Data != "" {
		_ = os.Setenv("GB_DATA", o.Data)
	}
	headless = true
	app := NewApp()
	app.startup(context.Background())

	st, err := serverSettings(app.store.GetSettings(), o)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	app.SaveSettings(st)
	if chromiumKernel(st) == "" {
		fmt.Fprintln(os.Stderr, "警告：没找到 Chromium/Chrome，环境无法启动。Debian/Ubuntu 可运行 apt install chromium，或用 --chromium 指定路径")
	}
	if st.RemoteTunnel == "cloudflared" && cfFind() == "" {
		go func() {
			fmt.Println("正在下载 cloudflared…")
			if err := tunnel.installCloudflared(); err != nil {
				fmt.Fprintln(os.Stderr, "cloudflared 安装失败：", err)
				return
			}
			tunnel.sync(app.store)
		}()
	}
	rs := remote.Status()
	fmt.Printf("GhostBrowser %s 服务器模式已启动\n", mcpAppVersion())
	fmt.Printf("  数据目录：%s\n", app.store.dir)
	fmt.Printf("  远程访问：端口 %d，范围 %s\n", remotePortOf(st), st.RemoteScope)
	if rs.Error != "" {
		fmt.Fprintln(os.Stderr, "  远程访问启动失败：", rs.Error)
	}
	if st.RemoteCFHost != "" {
		fmt.Printf("  公网地址：https://%s/app\n", st.RemoteCFHost)
	} else if st.RemoteScope != "local" {
		fmt.Printf("  打开 http://<服务器IP>:%d/app 管理环境\n", remotePortOf(st))
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sig; serverQuit() }()
	<-serverStop
	fmt.Println("正在退出…")
	tunnel.stopCF()
	runReg.stopAll()
	coreMgr.StopAll()
	globalAuto.Drain(90 * time.Second)
	globalAuto.FlushGlobal()
	return 0
}
