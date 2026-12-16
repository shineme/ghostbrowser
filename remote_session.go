package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// remote control socket: one per visitor viewing one window.
//
//   browser → visitor  {t:"frame", data, w, h}            screencast JPEG
//                      {t:"tabs", tabs:[{id,title,url,active}]}
//                      {t:"dl", guid, name, state, received, total}
//                      {t:"err", msg} / {t:"bye", msg}
//   visitor → browser  {t:"mouse"|"wheel"|"key"|"text"|"nav"|"back"|"forward"|
//                       "reload"|"tab"|"newtab"|"closetab"|"quality"|"tabs"}

func remoteActive() bool {
	remote.mu.Lock()
	defer remote.mu.Unlock()
	return remote.srv != nil
}

// Windows stop painting when covered or minimised, which freezes the
// screencast. While remote access is on, new windows keep painting.
func remoteFeatures() string {
	if remoteActive() {
		return ",CalculateNativeWinOcclusion"
	}
	return ""
}

func remoteFlags() []string {
	var out []string
	if remoteActive() {
		out = append(out, "--disable-backgrounding-occluded-windows")
	}
	return append(out, serverFlags()...)
}

func decodeDataURL(s string) ([]byte, error) {
	i := strings.Index(s, ",")
	if !strings.HasPrefix(s, "data:") || i < 0 {
		return nil, errors.New("bad data url")
	}
	return base64.StdEncoding.DecodeString(s[i+1:])
}

// ---------- a small CDP client with events ----------

type cdpPeer struct {
	c       *websocket.Conn
	wmu     sync.Mutex
	seq     atomic.Int64
	mu      sync.Mutex
	pending map[int64]chan cdpReply
	onEvent func(method string, params json.RawMessage)
	done    chan struct{}
}

type cdpReply struct {
	Result json.RawMessage
	Err    error
}

func dialPeer(ws string, onEvent func(string, json.RawMessage)) (*cdpPeer, error) {
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second, ReadBufferSize: 1 << 16}
	c, _, err := d.Dial(ws, nil)
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(64 << 20)
	p := &cdpPeer{c: c, pending: map[int64]chan cdpReply{}, onEvent: onEvent, done: make(chan struct{})}
	go p.read()
	return p, nil
}

func (p *cdpPeer) read() {
	defer close(p.done)
	for {
		var m struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := p.c.ReadJSON(&m); err != nil {
			p.mu.Lock()
			for id, ch := range p.pending {
				ch <- cdpReply{Err: errors.New("连接已断开")}
				delete(p.pending, id)
			}
			p.mu.Unlock()
			return
		}
		if m.ID != 0 {
			p.mu.Lock()
			ch := p.pending[m.ID]
			delete(p.pending, m.ID)
			p.mu.Unlock()
			if ch != nil {
				r := cdpReply{Result: m.Result}
				if m.Error != nil {
					r.Err = errors.New(m.Error.Message)
				}
				ch <- r
			}
			continue
		}
		if m.Method != "" && p.onEvent != nil {
			p.onEvent(m.Method, m.Params)
		}
	}
}

func (p *cdpPeer) send(method string, params any) (int64, chan cdpReply, error) {
	id := p.seq.Add(1)
	ch := make(chan cdpReply, 1)
	p.mu.Lock()
	p.pending[id] = ch
	p.mu.Unlock()
	if params == nil {
		params = map[string]any{}
	}
	p.wmu.Lock()
	_ = p.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err := p.c.WriteJSON(map[string]any{"id": id, "method": method, "params": params})
	p.wmu.Unlock()
	if err != nil {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return 0, nil, err
	}
	return id, ch, nil
}

func (p *cdpPeer) call(method string, params any) (json.RawMessage, error) {
	_, ch, err := p.send(method, params)
	if err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		return r.Result, r.Err
	case <-time.After(10 * time.Second):
		return nil, fmt.Errorf("%s 超时", method)
	case <-p.done:
		return nil, errors.New("连接已断开")
	}
}

// fire sends without waiting (input events, frame acks).
func (p *cdpPeer) fire(method string, params any) {
	_, ch, err := p.send(method, params)
	if err == nil {
		go func() {
			select {
			case <-ch:
			case <-time.After(10 * time.Second):
			case <-p.done:
			}
		}()
	}
}

func (p *cdpPeer) close() { _ = p.c.Close() }

// ---------- one visitor session ----------

type remoteSess struct {
	r       *remoteServer
	id      string
	rs      RunState
	client  *websocket.Conn
	cwmu    sync.Mutex
	browser *cdpPeer
	mu      sync.Mutex
	page    *cdpPeer
	target  string
	devW    float64
	devH    float64
	quality int
	maxW    int
	frame   chan []byte // latest frame only
	closed  chan struct{}
	once    sync.Once
	dlNames sync.Map  // guid -> file name
	ff      *ffRemote // Firefox kernel (BiDi) instead of CDP
}

var remoteClients sync.Map // *remoteSess -> struct{}

func remoteKick() {
	remoteClients.Range(func(k, _ any) bool {
		s := k.(*remoteSess)
		s.out(map[string]any{"t": "bye", "msg": "已被主机断开"})
		s.shutdown()
		return true
	})
}

func (s *remoteSess) out(v any) {
	s.cwmu.Lock()
	defer s.cwmu.Unlock()
	_ = s.client.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_ = s.client.WriteJSON(v)
}

func (s *remoteSess) shutdown() {
	s.once.Do(func() {
		close(s.closed)
		s.mu.Lock()
		if s.page != nil {
			s.page.fire("Page.stopScreencast", nil)
			time.AfterFunc(300*time.Millisecond, s.page.close)
		}
		s.mu.Unlock()
		if s.browser != nil {
			s.browser.fire("Browser.setDownloadBehavior", map[string]any{"behavior": "default", "eventsEnabled": false})
			time.AfterFunc(300*time.Millisecond, s.browser.close)
		}
		_ = s.client.Close()
	})
}

func (r *remoteServer) handleWS(w http.ResponseWriter, req *http.Request) {
	id := req.URL.Query().Get("id")
	rs, ok := runReg.get(id)
	if !ok {
		http.Error(w, "环境没有在运行", 404)
		return
	}
	if rs.Kernel != "firefox" && (rs.DebugPort == 0 || !strings.HasPrefix(rs.WSURL, "ws")) {
		http.Error(w, "这个内核不支持远程操作", 400)
		return
	}
	c, err := remoteUpgrader.Upgrade(w, req, nil)
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20)
	s := &remoteSess{r: r, id: id, rs: *rs, client: c, quality: 65, maxW: 1600, frame: make(chan []byte, 1), closed: make(chan struct{})}
	remoteClients.Store(s, struct{}{})
	r.mu.Lock()
	r.live++
	r.mu.Unlock()
	name := id
	if p, ok := r.store.GetProfile(id); ok {
		name = p.Name
	}
	r.store.auditNamed("remote", "remote.control", id, name, nil, clientIP(req))
	defer func() {
		s.shutdown()
		remoteClients.Delete(s)
		r.mu.Lock()
		r.live--
		r.mu.Unlock()
	}()

	start := s.start
	if rs.Kernel == "firefox" {
		start = s.ffStart
	}
	if err := start(); err != nil {
		s.out(map[string]any{"t": "bye", "msg": err.Error()})
		return
	}
	go s.writer()
	go s.watchExit()
	s.readLoop()
}

func (s *remoteSess) start() error {
	b, err := dialPeer(s.rs.WSURL, s.onBrowserEvent)
	if err != nil {
		return fmt.Errorf("连不上浏览器：%v", err)
	}
	s.browser = b
	dir := s.r.downloadDir(s.id)
	_ = os.MkdirAll(dir, 0o755)
	if _, err := b.call("Browser.setDownloadBehavior", map[string]any{"behavior": "allow", "downloadPath": dir, "eventsEnabled": true}); err != nil {
		s.out(map[string]any{"t": "err", "msg": "下载目录设置失败：" + err.Error()})
	}
	_, _ = b.call("Target.setDiscoverTargets", map[string]any{"discover": true})
	tabs := s.tabs()
	if len(tabs) == 0 {
		return errors.New("没有打开的标签页")
	}
	return s.attach(tabs[0].ID)
}

type remoteTab struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Active bool   `json:"active"`
	ws     string
}

func (s *remoteSess) tabs() []remoteTab {
	resp, err := localHTTP.Get(fmt.Sprintf("http://127.0.0.1:%d/json/list", s.rs.DebugPort))
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var list []struct {
		ID, Type, URL, Title string
		WS                   string `json:"webSocketDebuggerUrl"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	s.mu.Lock()
	cur := s.target
	s.mu.Unlock()
	var out []remoteTab
	for _, t := range list {
		if t.Type != "page" || strings.HasPrefix(t.URL, "devtools://") || strings.HasPrefix(t.URL, "chrome-extension://") {
			continue
		}
		out = append(out, remoteTab{ID: t.ID, Title: t.Title, URL: t.URL, Active: t.ID == cur, ws: t.WS})
	}
	return out
}

func (s *remoteSess) pushTabs() {
	tabs := s.tabs()
	if tabs == nil {
		tabs = []remoteTab{}
	}
	s.out(map[string]any{"t": "tabs", "tabs": tabs})
}

// attach switches the screencast to target id and brings it to the front.
func (s *remoteSess) attach(id string) error {
	var ws string
	for _, t := range s.tabs() {
		if t.ID == id {
			ws = t.ws
		}
	}
	if ws == "" {
		ws = fmt.Sprintf("ws://127.0.0.1:%d/devtools/page/%s", s.rs.DebugPort, id)
	}
	// un-minimise the window and show this tab, or no frames are painted
	if raw, err := s.browser.call("Browser.getWindowForTarget", map[string]any{"targetId": id}); err == nil {
		var w struct {
			WindowID int `json:"windowId"`
			Bounds   struct {
				WindowState string `json:"windowState"`
			} `json:"bounds"`
		}
		if json.Unmarshal(raw, &w) == nil && w.WindowID != 0 && w.Bounds.WindowState == "minimized" {
			_, _ = s.browser.call("Browser.setWindowBounds", map[string]any{"windowId": w.WindowID, "bounds": map[string]any{"windowState": "normal"}})
		}
	}
	_, _ = s.browser.call("Target.activateTarget", map[string]any{"targetId": id})

	var p *cdpPeer
	var err error
	p, err = dialPeer(ws, func(m string, params json.RawMessage) { s.onPageEvent(p, m, params) })
	if err != nil {
		return fmt.Errorf("连不上标签页：%v", err)
	}
	s.mu.Lock()
	old := s.page
	s.page, s.target = p, id
	q, mw := s.quality, s.maxW
	s.mu.Unlock()
	if old != nil {
		old.fire("Page.stopScreencast", nil)
		time.AfterFunc(300*time.Millisecond, old.close)
	}
	if _, err := p.call("Page.startScreencast", map[string]any{"format": "jpeg", "quality": q, "maxWidth": mw, "maxHeight": mw, "everyNthFrame": 1}); err != nil {
		return fmt.Errorf("无法获取画面：%v", err)
	}
	s.pushTabs()
	return nil
}

func (s *remoteSess) onPageEvent(p *cdpPeer, method string, params json.RawMessage) {
	if method != "Page.screencastFrame" {
		return
	}
	var f struct {
		Data      string `json:"data"`
		SessionID int    `json:"sessionId"`
		Metadata  struct {
			DeviceWidth  float64 `json:"deviceWidth"`
			DeviceHeight float64 `json:"deviceHeight"`
		} `json:"metadata"`
	}
	if json.Unmarshal(params, &f) != nil {
		return
	}
	s.mu.Lock()
	current := p == s.page
	if current {
		s.devW, s.devH = f.Metadata.DeviceWidth, f.Metadata.DeviceHeight
	}
	s.mu.Unlock()
	if !current {
		return
	}
	msg, _ := json.Marshal(map[string]any{"t": "frame", "data": f.Data, "w": f.Metadata.DeviceWidth, "h": f.Metadata.DeviceHeight})
	select { // keep only the newest frame when the visitor's link is slow
	case <-s.frame:
	default:
	}
	s.frame <- msg
	p.fire("Page.screencastFrameAck", map[string]any{"sessionId": f.SessionID})
}

func (s *remoteSess) writer() {
	for {
		select {
		case <-s.closed:
			return
		case m := <-s.frame:
			s.cwmu.Lock()
			_ = s.client.SetWriteDeadline(time.Now().Add(15 * time.Second))
			err := s.client.WriteMessage(websocket.TextMessage, m)
			s.cwmu.Unlock()
			if err != nil {
				s.shutdown()
				return
			}
		}
	}
}

func (s *remoteSess) watchExit() {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-t.C:
			if _, ok := runReg.get(s.id); !ok {
				s.out(map[string]any{"t": "bye", "msg": "环境已关闭"})
				s.shutdown()
				return
			}
		}
	}
}

func (s *remoteSess) onBrowserEvent(method string, params json.RawMessage) {
	switch method {
	case "Browser.downloadWillBegin":
		var d struct {
			GUID string `json:"guid"`
			Name string `json:"suggestedFilename"`
		}
		_ = json.Unmarshal(params, &d)
		s.dlNames.Store(d.GUID, d.Name)
		s.out(map[string]any{"t": "dl", "guid": d.GUID, "name": d.Name, "state": "inProgress"})
	case "Browser.downloadProgress":
		var d struct {
			GUID     string  `json:"guid"`
			State    string  `json:"state"`
			Received float64 `json:"receivedBytes"`
			Total    float64 `json:"totalBytes"`
		}
		_ = json.Unmarshal(params, &d)
		name, _ := s.dlNames.Load(d.GUID)
		s.out(map[string]any{"t": "dl", "guid": d.GUID, "name": name, "state": d.State, "received": d.Received, "total": d.Total})
	case "Target.targetCreated":
		var e struct {
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				OpenerID string `json:"openerId"`
			} `json:"targetInfo"`
		}
		_ = json.Unmarshal(params, &e)
		s.mu.Lock()
		cur := s.target
		s.mu.Unlock()
		if e.TargetInfo.Type == "page" && e.TargetInfo.OpenerID != "" && e.TargetInfo.OpenerID == cur {
			go func() { time.Sleep(400 * time.Millisecond); _ = s.attach(e.TargetInfo.TargetID) }() // follow a link that opened a new tab
		} else if e.TargetInfo.Type == "page" {
			go s.pushTabs()
		}
	case "Target.targetDestroyed":
		var e struct {
			TargetID string `json:"targetId"`
		}
		_ = json.Unmarshal(params, &e)
		s.mu.Lock()
		cur := s.target
		s.mu.Unlock()
		if e.TargetID == cur {
			go func() {
				if tabs := s.tabs(); len(tabs) > 0 {
					_ = s.attach(tabs[0].ID)
				}
			}()
		} else {
			go s.pushTabs()
		}
	case "Target.targetInfoChanged":
		go s.pushTabs()
	}
}

type remoteIn struct {
	T          string  `json:"t"`
	Type       string  `json:"type"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Button     string  `json:"button"`
	Buttons    int     `json:"buttons"`
	ClickCount int     `json:"clickCount"`
	Mod        int     `json:"mod"`
	DX         float64 `json:"dx"`
	DY         float64 `json:"dy"`
	Key        string  `json:"key"`
	Code       string  `json:"code"`
	KeyCode    int     `json:"keyCode"`
	Text       string  `json:"text"`
	Loc        int     `json:"loc"`
	URL        string  `json:"url"`
	ID         string  `json:"id"`
	Q          int     `json:"q"`
	W          int     `json:"w"`
}

func (s *remoteSess) readLoop() {
	for {
		var in remoteIn
		if err := s.client.ReadJSON(&in); err != nil {
			return
		}
		if err := s.handle(in); err != nil {
			s.out(map[string]any{"t": "err", "msg": err.Error()})
		}
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func (s *remoteSess) handle(in remoteIn) error {
	if s.ff != nil {
		return s.ffHandle(in)
	}
	s.mu.Lock()
	p, w, h := s.page, s.devW, s.devH
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	px, py := clamp01(in.X)*w, clamp01(in.Y)*h
	switch in.T {
	case "mouse":
		switch in.Type {
		case "mousePressed", "mouseReleased", "mouseMoved":
		default:
			return nil
		}
		btn := in.Button
		if btn == "" {
			btn = "none"
		}
		p.fire("Input.dispatchMouseEvent", map[string]any{"type": in.Type, "x": px, "y": py, "button": btn, "buttons": in.Buttons, "clickCount": in.ClickCount, "modifiers": in.Mod})
	case "wheel":
		p.fire("Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": px, "y": py, "deltaX": in.DX, "deltaY": in.DY, "modifiers": in.Mod})
	case "key":
		switch in.Type {
		case "keyDown", "keyUp", "rawKeyDown", "char":
		default:
			return nil
		}
		ev := map[string]any{"type": in.Type, "key": in.Key, "code": in.Code, "windowsVirtualKeyCode": in.KeyCode, "nativeVirtualKeyCode": in.KeyCode, "modifiers": in.Mod, "location": in.Loc}
		if in.Text != "" {
			ev["text"], ev["unmodifiedText"] = in.Text, in.Text
		}
		if in.Type != "keyUp" && in.Mod&(2|4) != 0 { // editing shortcuts need an explicit command
			if cmd := map[string]string{"a": "selectAll", "c": "copy", "x": "cut", "v": "paste", "z": "undo", "y": "redo"}[strings.ToLower(in.Key)]; cmd != "" {
				ev["commands"] = []string{cmd}
			}
		}
		p.fire("Input.dispatchKeyEvent", ev)
	case "text":
		if in.Text != "" {
			p.fire("Input.insertText", map[string]any{"text": in.Text})
		}
	case "nav":
		u := strings.TrimSpace(in.URL)
		if u == "" {
			return nil
		}
		if !strings.Contains(u, "://") && !strings.HasPrefix(u, "about:") && !strings.HasPrefix(u, "data:") {
			if strings.Contains(u, ".") && !strings.Contains(u, " ") {
				u = "https://" + u
			} else {
				u = "https://www.google.com/search?q=" + urlPathEscape(u)
			}
		}
		_, err := p.call("Page.navigate", map[string]any{"url": u})
		return err
	case "back", "forward":
		raw, err := p.call("Page.getNavigationHistory", nil)
		if err != nil {
			return err
		}
		var hist struct {
			Current int `json:"currentIndex"`
			Entries []struct {
				ID int `json:"id"`
			} `json:"entries"`
		}
		_ = json.Unmarshal(raw, &hist)
		i := hist.Current - 1
		if in.T == "forward" {
			i = hist.Current + 1
		}
		if i >= 0 && i < len(hist.Entries) {
			p.fire("Page.navigateToHistoryEntry", map[string]any{"entryId": hist.Entries[i].ID})
		}
	case "reload":
		p.fire("Page.reload", nil)
	case "tab":
		return s.attach(in.ID)
	case "newtab":
		raw, err := s.browser.call("Target.createTarget", map[string]any{"url": "about:blank"})
		if err != nil {
			return err
		}
		var t struct {
			TargetID string `json:"targetId"`
		}
		_ = json.Unmarshal(raw, &t)
		time.Sleep(300 * time.Millisecond)
		return s.attach(t.TargetID)
	case "closetab":
		if len(s.tabs()) <= 1 {
			return errors.New("这是最后一个标签页，不能关闭")
		}
		s.browser.fire("Target.closeTarget", map[string]any{"targetId": in.ID})
	case "quality":
		q, mw := in.Q, in.W
		if q < 20 || q > 95 {
			q = 65
		}
		if mw < 640 || mw > 3840 {
			mw = 1600
		}
		s.mu.Lock()
		s.quality, s.maxW = q, mw
		cur := s.target
		s.mu.Unlock()
		return s.attach(cur)
	case "tabs":
		s.pushTabs()
	}
	return nil
}
