package main

import (
	"math"
	"math/rand"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Human-like input over CDP Input.* (isTrusted events): a cubic Bézier mouse
// path whose step count follows Fitts' law, a Gaussian landing point inside the
// target, key-by-key typing with digraph rhythm and the odd pause, and
// wheel scrolling in decaying steps. Used by account autofill, the MCP page
// tools in "human" mode and the syncer's per-window text.

var (
	humanRnd   = rand.New(rand.NewSource(time.Now().UnixNano()))
	humanRndMu sync.Mutex
	humanPos   sync.Map // *cdpDriver -> [2]float64 last pointer position
)

func hr() float64 {
	humanRndMu.Lock()
	defer humanRndMu.Unlock()
	return humanRnd.Float64()
}

func hnorm() float64 {
	humanRndMu.Lock()
	defer humanRndMu.Unlock()
	return humanRnd.NormFloat64()
}

func hsleep(minMs, maxMs float64) {
	time.Sleep(time.Duration((minMs + hr()*(maxMs-minMs)) * float64(time.Millisecond)))
}

type hpt struct{ x, y float64 }

// humanMove moves the pointer to (x, y) along a curved, eased path.
func (d *cdpDriver) humanMove(x, y float64) {
	from := hpt{x - 120 - hr()*240, y + 80 + hr()*160}
	if v, ok := humanPos.Load(d); ok {
		p := v.([2]float64)
		from = hpt{p[0], p[1]}
	}
	dist := math.Hypot(x-from.x, y-from.y)
	// Fitts: more steps for longer moves, between 8 and 40.
	steps := int(math.Max(8, math.Min(40, 6+math.Log2(1+dist/8)*4)))
	dx, dy := x-from.x, y-from.y
	nx, ny := -dy, dx // normal
	if n := math.Hypot(nx, ny); n > 0 {
		nx, ny = nx/n, ny/n
	}
	bend := (hr() - 0.5) * math.Min(dist*0.35, 140)
	c1 := hpt{from.x + dx*0.3 + nx*bend, from.y + dy*0.3 + ny*bend}
	c2 := hpt{from.x + dx*0.7 + nx*bend*0.6, from.y + dy*0.7 + ny*bend*0.6}
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		t = t * t * (3 - 2*t) // ease in-out
		u := 1 - t
		px := u*u*u*from.x + 3*u*u*t*c1.x + 3*u*t*t*c2.x + t*t*t*x
		py := u*u*u*from.y + 3*u*u*t*c1.y + 3*u*t*t*c2.y + t*t*t*y
		_, _ = d.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": px, "y": py})
		time.Sleep(time.Duration(6+hr()*10) * time.Millisecond)
	}
	humanPos.Store(d, [2]float64{x, y})
}

// humanPoint measures the element and picks a landing point near its centre.
func (d *cdpDriver) humanPoint(sel string) (float64, float64, bool, error) {
	var r struct {
		X, Y, W, H float64
		OK         bool
	}
	err := d.eval(onEl(sel, `el.scrollIntoView({block: 'center', inline: 'nearest'}); await new Promise(r => setTimeout(r, 160));
		const b = el.getBoundingClientRect(); const cx = b.left + b.width / 2, cy = b.top + b.height / 2;
		const hit = document.elementFromPoint(cx, cy);
		return { X: b.left, Y: b.top, W: b.width, H: b.height, OK: b.width > 0 && b.height > 0 && !!hit && (hit === el || el.contains(hit) || hit.contains(el)) };`), &r)
	if err != nil {
		return 0, 0, false, err
	}
	gx := math.Max(-0.35, math.Min(0.35, hnorm()*0.15))
	gy := math.Max(-0.3, math.Min(0.3, hnorm()*0.12))
	return r.X + r.W*(0.5+gx), r.Y + r.H*(0.5+gy), r.OK, nil
}

// HumanClick moves to the element and clicks it like a person.
func (d *cdpDriver) HumanClick(sel string) error {
	if err := d.waitPresent(sel); err != nil {
		return err
	}
	if len(d.fpath) > 0 {
		return d.Click(sel, false)
	}
	x, y, ok, err := d.humanPoint(sel)
	if err != nil {
		return err
	}
	if !ok {
		return d.Click(sel, false)
	}
	d.humanMove(x, y)
	hsleep(40, 140)
	if _, err := d.call("Input.dispatchMouseEvent", map[string]any{"type": "mousePressed", "x": x, "y": y, "button": "left", "buttons": 1, "clickCount": 1}); err != nil {
		return err
	}
	hsleep(50, 120)
	_, err = d.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": x, "y": y, "button": "left", "buttons": 0, "clickCount": 1})
	return err
}

// keyDelay returns the pause before the next key: faster inside common
// digraphs, slower after spaces / punctuation, with rare thinking pauses.
func keyDelay(prev, cur rune) time.Duration {
	base := 75 + hr()*95
	pair := strings.ToLower(string([]rune{prev, cur}))
	if strings.Contains("th he in er an re on at en nd ti es or te of ed is it al ar st to nt ng se ha", pair) && len(pair) == 2 {
		base *= 0.7
	}
	if unicode.IsSpace(prev) || unicode.IsPunct(prev) {
		base += 40 + hr()*80
	}
	if unicode.IsUpper(cur) || unicode.IsDigit(cur) != unicode.IsDigit(prev) {
		base += 30
	}
	if hr() < 0.03 {
		base += 250 + hr()*500
	}
	return time.Duration(base) * time.Millisecond
}

// HumanType focuses the field (clicking it like a person) and types the text
// one key at a time. clear empties the field first.
func (d *cdpDriver) HumanType(sel, text string, clear bool) error {
	if err := d.HumanClick(sel); err != nil {
		return err
	}
	if err := d.Fill(sel, "", clear); err != nil { // focus, caret to the end, optional clear
		return err
	}
	hsleep(120, 300)
	var prev rune = ' '
	for _, r := range text {
		time.Sleep(keyDelay(prev, r))
		s := string(r)
		if r > 0x7e || r < 0x20 {
			if _, err := d.call("Input.insertText", map[string]any{"text": s}); err != nil {
				return err
			}
		} else {
			if _, err := d.call("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "text": s, "unmodifiedText": s, "key": s}); err != nil {
				return err
			}
			time.Sleep(time.Duration(25+hr()*55) * time.Millisecond)
			if _, err := d.call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": s}); err != nil {
				return err
			}
		}
		prev = r
	}
	return d.eval(onEl(sel, `el.dispatchEvent(new Event('change', {bubbles: true}));`), nil)
}

// HumanScroll scrolls by dy pixels with wheel events that slow down at the end.
func (d *cdpDriver) HumanScroll(dy int) error {
	x, y := 400.0+hr()*200, 300.0+hr()*200
	if v, ok := humanPos.Load(d); ok {
		p := v.([2]float64)
		x, y = p[0], p[1]
	}
	left := float64(dy)
	for math.Abs(left) > 2 {
		step := left * (0.25 + hr()*0.2)
		if math.Abs(step) < 40 {
			step = math.Copysign(math.Min(40, math.Abs(left)), left)
		}
		if _, err := d.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": 0, "deltaY": step}); err != nil {
			return err
		}
		left -= step
		time.Sleep(time.Duration(16+hr()*40) * time.Millisecond)
	}
	return nil
}

// PressKey sends one named key (Enter, Tab, Escape, ArrowDown, Backspace…).
func (d *cdpDriver) PressKey(key string) error {
	codes := map[string]int{"Enter": 13, "Tab": 9, "Escape": 27, "Backspace": 8, "Delete": 46, "ArrowUp": 38, "ArrowDown": 40, "ArrowLeft": 37, "ArrowRight": 39, "PageDown": 34, "PageUp": 33, "Home": 36, "End": 35, "Space": 32}
	vk, ok := codes[key]
	p := map[string]any{"key": key, "code": key, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk}
	if key == "Space" {
		p["key"], p["text"] = " ", " "
	}
	if key == "Enter" {
		p["text"] = "\r"
	}
	if !ok && len([]rune(key)) == 1 {
		p = map[string]any{"key": key, "text": key}
	}
	down := map[string]any{"type": "keyDown"}
	for k, v := range p {
		down[k] = v
	}
	if _, err := d.call("Input.dispatchKeyEvent", down); err != nil {
		return err
	}
	time.Sleep(time.Duration(30+hr()*60) * time.Millisecond)
	up := map[string]any{"type": "keyUp", "key": p["key"], "code": p["code"], "windowsVirtualKeyCode": vk}
	_, err := d.call("Input.dispatchKeyEvent", up)
	return err
}
