package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"reflect"
	"strings"
	"sync"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// 远程管理后台: the same React app as the desktop window, served by the
// remote server at /app. A small bridge script stands in for Wails:
// window.go.main.App.X(...) posts to /api/call, which calls the bound *App
// method by reflection, and window.runtime.EventsOn listens on /api/events
// (Server-Sent Events fed by emitEvent). Everything sits behind the remote
// login. Methods that only make sense at the computer itself (native file
// dialogs, quitting, installers that pop a UAC prompt) are refused.

var remoteApp *App

// remoteDeny: App methods a remote visitor may not call. TestRemoteDenyCoversDialogs
// keeps the dialog ones in step with the source.
var remoteDeny = map[string]string{
	"PickChromium":            "选择本机文件",
	"PickKernel":              "选择本机文件",
	"PickFolder":              "选择本机文件夹",
	"ExportAuditLog":          "保存到本机",
	"SaveWorkflowFile":        "保存到本机",
	"OpenWorkflowFile":        "选择本机文件",
	"PickTerminalDir":         "选择本机文件夹",
	"PickFirefox":             "选择本机文件",
	"SaveRecoveryKeyFile":     "保存到本机",
	"PickCorePath":            "选择本机文件",
	"NexChooseRuntime":        "选择本机文件夹",
	"LaunchTerminal":          "在本机打开终端",
	"InstallUpdate":           "安装更新并重启",
	"OpenDefaultAppsSettings": "打开系统设置",
	"TunnelInstall":           "安装隧道程序",
	"TunnelRestart":           "重连隧道（会断开你当前的远程连接）",
	"TailscaleLogin":          "登录 Tailscale",
	"TailscaleServe":          "修改 Tailscale 地址",
}

// remoteServerOK: host-only methods that server mode (no window, the remote
// page is the only UI) does allow.
var remoteServerOK = map[string]bool{"TunnelInstall": true, "TunnelRestart": true, "TailscaleLogin": true, "TailscaleServe": true}

// ---------------- events ----------------

type remoteEvt struct {
	Name string `json:"n"`
	Data []any  `json:"d"`
}

var remoteSubs = struct {
	sync.Mutex
	m map[chan remoteEvt]struct{}
}{m: map[chan remoteEvt]struct{}{}}

// emitEvent replaces wruntime.EventsEmit everywhere: the desktop window
// gets it as before, and every remote 管理后台 tab gets a copy.
func emitEvent(ctx context.Context, name string, data ...any) {
	if ctx != nil && !headless {
		wruntime.EventsEmit(ctx, name, data...)
	}
	remoteSubs.Lock()
	if len(remoteSubs.m) == 0 {
		remoteSubs.Unlock()
		return
	}
	ev := remoteEvt{Name: name, Data: data}
	for ch := range remoteSubs.m {
		select {
		case ch <- ev:
		default: // a slow tab drops events rather than blocking the app
		}
	}
	remoteSubs.Unlock()
}

func (r *remoteServer) handleEvents(w http.ResponseWriter, req *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no stream", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	ch := make(chan remoteEvt, 256)
	remoteSubs.Lock()
	remoteSubs.m[ch] = struct{}{}
	remoteSubs.Unlock()
	defer func() {
		remoteSubs.Lock()
		delete(remoteSubs.m, ch)
		remoteSubs.Unlock()
	}()
	fmt.Fprint(w, ": hi\n\n")
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-req.Context().Done():
			return
		case <-ping.C:
			if !r.token(req) {
				return
			}
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case ev := <-ch:
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", b)
			fl.Flush()
		}
	}
}

// ---------------- calls ----------------

type remoteCallReq struct {
	M string            `json:"m"`
	A []json.RawMessage `json:"a"`
}

var errType = reflect.TypeOf((*error)(nil)).Elem()

// remoteInvoke calls App.<name>(args...) the way Wails does: JSON in, the
// first non-error result out, a returned error as the failure.
func remoteInvoke(app *App, name string, args []json.RawMessage) (any, error) {
	if why, bad := remoteDeny[name]; bad && !(headless && remoteServerOK[name]) {
		return nil, fmt.Errorf("远程访问不支持「%s」，请在这台电脑上操作", why)
	}
	if name == "" || strings.ToLower(name[:1]) == name[:1] {
		return nil, errors.New("unknown method")
	}
	m := reflect.ValueOf(app).MethodByName(name)
	if !m.IsValid() {
		return nil, fmt.Errorf("unknown method %s", name)
	}
	mt := m.Type()
	if mt.IsVariadic() || len(args) > mt.NumIn() {
		return nil, fmt.Errorf("%s: 参数数量不对", name)
	}
	in := make([]reflect.Value, mt.NumIn())
	for i := range in {
		p := reflect.New(mt.In(i))
		if i < len(args) && len(args[i]) > 0 && string(args[i]) != "null" {
			if err := json.Unmarshal(args[i], p.Interface()); err != nil {
				return nil, fmt.Errorf("%s: 参数 %d 格式不对：%v", name, i+1, err)
			}
		}
		in[i] = p.Elem()
	}
	if name == "SaveSettings" && len(in) == 1 {
		// remote access, tunnel and the other per-computer fields stay as
		// they are: a remote visitor cannot lock themselves (or the owner) out
		s := in[0].Interface().(Settings)
		cur := app.store.GetSettings()
		s.RemoteOn, s.RemotePort, s.RemotePass, s.RemoteScope = cur.RemoteOn, cur.RemotePort, cur.RemotePass, cur.RemoteScope
		if !headless { // server mode: this page is the only UI, so the tunnel is set here
			s.RemoteTunnel, s.RemoteCFToken, s.RemoteCFHost, s.RemoteGHMirror = cur.RemoteTunnel, cur.RemoteCFToken, cur.RemoteCFHost, cur.RemoteGHMirror
		}
		in[0] = reflect.ValueOf(s)
	}
	out := m.Call(in)
	var res any
	for _, v := range out {
		if v.Type().Implements(errType) && v.Type() == errType {
			if !v.IsNil() {
				return nil, v.Interface().(error)
			}
			continue
		}
		if res == nil {
			res = v.Interface()
		}
	}
	return res, nil
}

func (r *remoteServer) handleCall(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "POST", http.StatusMethodNotAllowed)
		return
	}
	app := remoteApp
	if app == nil || app.store == nil {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	var c remoteCallReq
	if err := json.NewDecoder(io.LimitReader(req.Body, 64<<20)).Decode(&c); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	var res any
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("%s 出错：%v", c.M, p)
			}
		}()
		res, err = remoteInvoke(app, c.M, c.A)
		return
	}()
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"e": err.Error()})
		return
	}
	b, merr := json.Marshal(map[string]any{"r": res})
	if merr != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"e": merr.Error()})
		return
	}
	_, _ = w.Write(b)
}

// ---------------- the app itself ----------------

func distFS() fs.FS {
	sub, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		return nil
	}
	return sub
}

func (r *remoteServer) handleApp(w http.ResponseWriter, req *http.Request) {
	if !r.token(req) {
		http.Redirect(w, req, "/?next=app", http.StatusFound)
		return
	}
	d := distFS()
	b, err := fs.ReadFile(d, "index.html")
	if err != nil {
		http.Error(w, "frontend missing", 500)
		return
	}
	// the bridge must run before the app's module script reads window.go
	b = bytes.Replace(b, []byte("<head>"), []byte(`<head><script src="/app/bridge.js"></script>`), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob: https:; style-src 'self' 'unsafe-inline'; font-src 'self' data:; script-src 'self'; connect-src 'self'")
	_, _ = w.Write(b)
}

func (r *remoteServer) handleAsset(w http.ResponseWriter, req *http.Request) {
	name := strings.TrimPrefix(path.Clean(req.URL.Path), "/")
	if !strings.HasPrefix(name, "assets/") {
		http.NotFound(w, req)
		return
	}
	b, err := fs.ReadFile(distFS(), name)
	if err != nil {
		http.NotFound(w, req)
		return
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	_, _ = w.Write(b)
}

func (r *remoteServer) handleBridge(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if headless {
		_, _ = io.WriteString(w, "window.__GB_SERVER__ = true;\n")
	}
	_, _ = io.WriteString(w, remoteBridgeJS)
}

const remoteBridgeJS = `(function () {
  var call = function (m, args) {
    return fetch('/api/call', { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ m: m, a: args }) })
      .then(function (r) {
        if (r.status === 401) { location.href = '/?next=app'; throw new Error('登录已过期'); }
        if (!r.ok) throw new Error('HTTP ' + r.status);
        return r.json();
      })
      .then(function (j) { if (j.e) throw j.e; return j.r; });
  };
  var App = new Proxy({}, { get: function (_, m) { return function () { return call(String(m), Array.prototype.slice.call(arguments)); }; } });
  window.go = { main: { App: App } };
  var subs = {};
  var es = null;
  var open = function () {
    es = new EventSource('/api/events');
    es.onmessage = function (e) {
      try { var ev = JSON.parse(e.data); (subs[ev.n] || []).slice().forEach(function (f) { try { f.apply(null, ev.d || []); } catch (x) { console.error(x); } }); } catch (x) { }
    };
    es.onerror = function () { es.close(); setTimeout(open, 3000); };
  };
  open();
  var on = function (n, cb, max) {
    var left = max || -1;
    var w = function () { if (left > 0 && --left === 0) off(); cb.apply(null, arguments); };
    var off = function () { subs[n] = (subs[n] || []).filter(function (f) { return f !== w; }); };
    (subs[n] = subs[n] || []).push(w);
    return off;
  };
  var noop = function () { };
  window.runtime = {
    EventsOn: function (n, cb) { return on(n, cb); },
    EventsOnce: function (n, cb) { return on(n, cb, 1); },
    EventsOnMultiple: function (n, cb, max) { return on(n, cb, max); },
    EventsOff: function (n) { delete subs[n]; },
    EventsEmit: noop,
    BrowserOpenURL: function (u) { window.open(u, '_blank', 'noopener'); },
    ClipboardSetText: function (t) { return navigator.clipboard ? navigator.clipboard.writeText(t).then(function () { return true; }) : Promise.resolve(false); },
    ClipboardGetText: function () { return navigator.clipboard ? navigator.clipboard.readText() : Promise.resolve(''); },
    WindowMinimise: noop, WindowMaximise: noop, WindowToggleMaximise: noop, WindowUnmaximise: noop, WindowHide: noop, WindowShow: noop,
    WindowSetTitle: function (t) { document.title = t; }, WindowIsMaximised: function () { return Promise.resolve(false); },
    Quit: function () { location.href = '/'; },
    LogPrint: noop, LogTrace: noop, LogDebug: noop, LogInfo: noop, LogWarning: noop, LogError: noop, LogFatal: noop,
    Environment: function () { return Promise.resolve({ buildType: 'production', platform: 'remote', arch: '' }); },
    OnFileDrop: noop, OnFileDropOff: noop
  };
  window.__GB_REMOTE__ = true;
  document.documentElement.classList.add('gb-remote');
})();`
