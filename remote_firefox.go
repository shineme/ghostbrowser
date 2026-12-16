package main

// Remote takeover for the Firefox kernel. Firefox has no CDP screencast, so
// the picture is browsingContext.captureScreenshot polled as JPEG (about 5 to
// 10 frames a second, only changed frames are sent) and input goes through
// WebDriver BiDi input.performActions. Everything rides the profile's single
// BiDi session (firefoxRun.bidi): Firefox allows one session per browser.

import (
	"crypto/sha1"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

type ffRemote struct {
	c       *bidiClient
	mu      sync.Mutex
	ctx     string
	w, h    float64 // viewport in CSS px
	lastSum [20]byte
	inputs  chan []any // serialized input actions (order matters)
	tabsSig string
}

// ffKeys maps DOM key names to WebDriver key code points.
var ffKeys = map[string]string{
	"Enter": "\uE007", "Backspace": "\uE003", "Tab": "\uE004", "Escape": "\uE00C", "Delete": "\uE017",
	"ArrowLeft": "\uE012", "ArrowUp": "\uE013", "ArrowRight": "\uE014", "ArrowDown": "\uE015",
	"Shift": "\uE008", "Control": "\uE009", "Alt": "\uE00A", "Meta": "\uE03D", "Home": "\uE011", "End": "\uE010",
	"PageUp": "\uE00E", "PageDown": "\uE00F", "Insert": "\uE016", "Pause": "\uE00B",
	"F1": "\uE031", "F2": "\uE032", "F3": "\uE033", "F4": "\uE034", "F5": "\uE035", "F6": "\uE036",
	"F7": "\uE037", "F8": "\uE038", "F9": "\uE039", "F10": "\uE03A", "F11": "\uE03B", "F12": "\uE03C",
}

func ffKeyValue(k string) string {
	if v, ok := ffKeys[k]; ok {
		return v
	}
	if r := []rune(k); len(r) == 1 {
		return k
	}
	return ""
}

func ffButton(b string) int {
	switch b {
	case "middle":
		return 1
	case "right":
		return 2
	}
	return 0
}

// ffStart wires a remote session to a running Firefox.
func (s *remoteSess) ffStart() error {
	run := getFirefoxRun(s.id)
	if run == nil || run.bidi == nil {
		return errors.New("Firefox 控制连接还没就绪，稍后再试")
	}
	s.ff = &ffRemote{c: run.bidi, inputs: make(chan []any, 64)}
	l, err := s.ff.c.Contexts()
	if err != nil || len(l) == 0 {
		return errors.New("没有打开的标签页")
	}
	if err := s.ffAttach(l[0].Context); err != nil {
		return err
	}
	go s.ffFrames()
	go s.ffInputLoop()
	go s.ffWatchTabs()
	return nil
}

func (s *remoteSess) ffAttach(ctx string) error {
	f := s.ff
	_ = f.c.Activate(ctx)
	f.mu.Lock()
	f.ctx, f.lastSum = ctx, [20]byte{}
	f.mu.Unlock()
	s.ffSize()
	s.ffPushTabs()
	return nil
}

func (s *remoteSess) ffSize() {
	f := s.ff
	f.mu.Lock()
	ctx := f.ctx
	f.mu.Unlock()
	v, err := f.c.Eval(ctx, "[innerWidth, innerHeight]")
	if err != nil {
		return
	}
	if a, ok := v.([]any); ok && len(a) == 2 {
		w, _ := a[0].(float64)
		h, _ := a[1].(float64)
		if w > 0 && h > 0 {
			f.mu.Lock()
			f.w, f.h = w, h
			f.mu.Unlock()
		}
	}
}

func (s *remoteSess) ffFrames() {
	f := s.ff
	n := 0
	for {
		select {
		case <-s.closed:
			return
		default:
		}
		t0 := time.Now()
		f.mu.Lock()
		ctx := f.ctx
		f.mu.Unlock()
		s.mu.Lock()
		q := s.quality
		s.mu.Unlock()
		if n%10 == 0 {
			s.ffSize()
		}
		n++
		raw, err := f.c.Call("browsingContext.captureScreenshot", map[string]any{
			"context": ctx, "origin": "viewport", "format": map[string]any{"type": "image/jpeg", "quality": float64(q) / 100},
		})
		if err == nil {
			var r struct {
				Data string `json:"data"`
			}
			_ = json.Unmarshal(raw, &r)
			sum := sha1.Sum([]byte(r.Data))
			f.mu.Lock()
			changed := sum != f.lastSum
			f.lastSum = sum
			w, h := f.w, f.h
			f.mu.Unlock()
			if changed && r.Data != "" {
				msg, _ := json.Marshal(map[string]any{"t": "frame", "data": r.Data, "w": w, "h": h})
				select {
				case <-s.frame:
				default:
				}
				s.frame <- msg
			}
		} else if errors.Is(err, errBiDiClosed) {
			return
		}
		if d := 100*time.Millisecond - time.Since(t0); d > 0 { // at most 10 fps
			time.Sleep(d)
		}
	}
}

// ffInputLoop sends input actions in order; a burst of pointer moves collapses
// to the newest one so the cursor never lags behind the visitor.
func (s *remoteSess) ffInputLoop() {
	f := s.ff
	for {
		select {
		case <-s.closed:
			return
		case acts := <-f.inputs:
			for isMove(acts) && len(f.inputs) > 0 {
				next := <-f.inputs
				if !isMove(next) {
					s.ffPerform(acts)
					acts = next
					break
				}
				acts = next
			}
			s.ffPerform(acts)
		}
	}
}

func isMove(acts []any) bool {
	if len(acts) != 1 {
		return false
	}
	m, _ := acts[0].(map[string]any)
	a, _ := m["actions"].([]any)
	if len(a) != 1 {
		return false
	}
	x, _ := a[0].(map[string]any)
	return x["type"] == "pointerMove"
}

func (s *remoteSess) ffPerform(acts []any) {
	f := s.ff
	f.mu.Lock()
	ctx := f.ctx
	f.mu.Unlock()
	if _, err := f.c.Call("input.performActions", map[string]any{"context": ctx, "actions": acts}); err != nil && !strings.Contains(err.Error(), "timeout") {
		s.out(map[string]any{"t": "err", "msg": "操作没有生效：" + err.Error()})
	}
}

func (s *remoteSess) ffQueue(acts ...any) {
	select {
	case s.ff.inputs <- acts:
	default: // visitor floods faster than Firefox takes input: drop
	}
}

func (s *remoteSess) ffTabs() []remoteTab {
	f := s.ff
	l, err := f.c.Contexts()
	if err != nil {
		return nil
	}
	f.mu.Lock()
	cur := f.ctx
	f.mu.Unlock()
	out := make([]remoteTab, 0, len(l))
	for _, c := range l {
		title := ""
		if v, err := f.c.Eval(c.Context, "document.title"); err == nil {
			title, _ = v.(string)
		}
		out = append(out, remoteTab{ID: c.Context, Title: title, URL: c.URL, Active: c.Context == cur})
	}
	return out
}

func (s *remoteSess) ffPushTabs() {
	tabs := s.ffTabs()
	if tabs == nil {
		tabs = []remoteTab{}
	}
	s.out(map[string]any{"t": "tabs", "tabs": tabs})
}

// ffWatchTabs polls the tab list (the shared session has no event
// subscription) and follows when the current tab closes or a new one opens.
func (s *remoteSess) ffWatchTabs() {
	f := s.ff
	t := time.NewTicker(1500 * time.Millisecond)
	defer t.Stop()
	var prev []string
	for {
		select {
		case <-s.closed:
			return
		case <-t.C:
		}
		l, err := f.c.Contexts()
		if err != nil {
			if errors.Is(err, errBiDiClosed) {
				return
			}
			continue
		}
		ids := make([]string, 0, len(l))
		sig := ""
		for _, c := range l {
			ids = append(ids, c.Context)
			sig += c.Context + "|" + c.URL + ";"
		}
		f.mu.Lock()
		cur := f.ctx
		changed := sig != f.tabsSig
		f.tabsSig = sig
		f.mu.Unlock()
		if !changed {
			continue
		}
		found := false
		for _, id := range ids {
			if id == cur {
				found = true
			}
		}
		var fresh string
		if prev != nil {
			for _, id := range ids {
				seen := false
				for _, p := range prev {
					if p == id {
						seen = true
					}
				}
				if !seen {
					fresh = id
				}
			}
		}
		prev = ids
		switch {
		case fresh != "": // a link opened a new tab: follow it
			_ = s.ffAttach(fresh)
		case !found && len(ids) > 0:
			_ = s.ffAttach(ids[0])
		default:
			s.ffPushTabs()
		}
	}
}

func (s *remoteSess) ffHandle(in remoteIn) error {
	f := s.ff
	f.mu.Lock()
	ctx, w, h := f.ctx, f.w, f.h
	f.mu.Unlock()
	px, py := int(clamp01(in.X)*w), int(clamp01(in.Y)*h)
	if px >= int(w) && w > 0 {
		px = int(w) - 1
	}
	if py >= int(h) && h > 0 {
		py = int(h) - 1
	}
	mouse := func(a ...map[string]any) map[string]any {
		acts := make([]any, len(a))
		for i, x := range a {
			acts[i] = x
		}
		return map[string]any{"type": "pointer", "id": "mouse", "parameters": map[string]any{"pointerType": "mouse"}, "actions": acts}
	}
	move := map[string]any{"type": "pointerMove", "x": px, "y": py, "origin": "viewport"}
	switch in.T {
	case "mouse":
		switch in.Type {
		case "mouseMoved":
			s.ffQueue(mouse(move))
		case "mousePressed":
			s.ffQueue(mouse(move, map[string]any{"type": "pointerDown", "button": ffButton(in.Button)}))
		case "mouseReleased":
			s.ffQueue(mouse(move, map[string]any{"type": "pointerUp", "button": ffButton(in.Button)}))
		}
	case "wheel":
		s.ffQueue(map[string]any{"type": "wheel", "id": "wheel", "actions": []any{
			map[string]any{"type": "scroll", "x": px, "y": py, "deltaX": int(in.DX), "deltaY": int(in.DY), "origin": "viewport"}}})
	case "key":
		v := ffKeyValue(in.Key)
		if v == "" {
			return nil
		}
		switch in.Type {
		case "keyDown", "rawKeyDown":
			s.ffQueue(map[string]any{"type": "key", "id": "kbd", "actions": []any{map[string]any{"type": "keyDown", "value": v}}})
		case "keyUp":
			s.ffQueue(map[string]any{"type": "key", "id": "kbd", "actions": []any{map[string]any{"type": "keyUp", "value": v}}})
		}
	case "text":
		if in.Text == "" {
			return nil
		}
		var acts []any
		for _, r := range in.Text {
			acts = append(acts, map[string]any{"type": "keyDown", "value": string(r)}, map[string]any{"type": "keyUp", "value": string(r)})
		}
		s.ffQueue(map[string]any{"type": "key", "id": "kbd", "actions": acts})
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
		_, err := f.c.Call("browsingContext.navigate", map[string]any{"context": ctx, "url": u, "wait": "none"})
		return err
	case "back", "forward":
		d := -1
		if in.T == "forward" {
			d = 1
		}
		_, _ = f.c.Call("browsingContext.traverseHistory", map[string]any{"context": ctx, "delta": d})
	case "reload":
		_, err := f.c.Call("browsingContext.reload", map[string]any{"context": ctx})
		return err
	case "tab":
		return s.ffAttach(in.ID)
	case "newtab":
		id, err := f.c.NewTab()
		if err != nil {
			return err
		}
		return s.ffAttach(id)
	case "closetab":
		if l, _ := f.c.Contexts(); len(l) <= 1 {
			return errors.New("这是最后一个标签页，不能关闭")
		}
		_, err := f.c.Call("browsingContext.close", map[string]any{"context": in.ID})
		return err
	case "quality":
		q := in.Q
		if q < 20 || q > 95 {
			q = 65
		}
		s.mu.Lock()
		s.quality = q
		s.mu.Unlock()
	case "tabs":
		s.ffPushTabs()
	}
	return nil
}

// ffThumb is one small JPEG of the Firefox profile's current tab (for the wall).
func ffThumb(id string, quality int) (string, error) {
	run := getFirefoxRun(id)
	if run == nil || run.bidi == nil {
		return "", errors.New("not running")
	}
	l, err := run.bidi.Contexts()
	if err != nil || len(l) == 0 {
		return "", errors.New("no tab")
	}
	raw, err := run.bidi.Call("browsingContext.captureScreenshot", map[string]any{
		"context": l[0].Context, "origin": "viewport", "format": map[string]any{"type": "image/jpeg", "quality": float64(quality) / 100},
	})
	if err != nil {
		return "", err
	}
	var r struct {
		Data string `json:"data"`
	}
	_ = json.Unmarshal(raw, &r)
	return "data:image/jpeg;base64," + r.Data, nil
}
