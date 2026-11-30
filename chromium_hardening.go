package main

// Open-kernel hardening found by the Nov 30 2026 public-site scan
// (CreepJS, Pixelscan, BrowserLeaks, Whoer, Fingerprint.com):
//   - WebRTC policy through Preferences (the command-line switch is ignored
//     by current Chromium, which leaked the host's IP through STUN);
//   - Accept-Language from Preferences, so even requests made before CDP
//     attaches carry the profile's languages;
//   - UA-CH brands computed with Chromium's own GREASE algorithm, with the
//     "Google Chrome" brand when the UA claims Chrome;
//   - a browser-level Fetch rule that rewrites top-level document requests,
//     so a new tab's very first request carries the emulated UA-CH headers.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"ghostbrowser/internal/undetectable"
)

// writeChromiumPrefs merges the profile's network/language settings into
// Default/Preferences before the kernel starts. nativeRTC: the kernel itself
// substitutes the proxy IP in WebRTC (Undetectable), so "proxy" mode keeps
// UDP enabled and only "disabled" is enforced here.
func writeChromiumPrefs(userDir string, fp Fingerprint, px *Proxy, nativeRTC ...bool) error {
	kernelRTC := len(nativeRTC) > 0 && nativeRTC[0]
	dir := filepath.Join(userDir, "Default")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "Preferences")
	prefs := map[string]any{}
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		if json.Unmarshal(b, &prefs) != nil {
			prefs = map[string]any{}
		}
	}
	sub := func(k string) map[string]any {
		if m, ok := prefs[k].(map[string]any); ok {
			return m
		}
		m := map[string]any{}
		prefs[k] = m
		return m
	}
	rtc := sub("webrtc")
	switch {
	case fp.WebRTC == "disabled" || (!kernelRTC && fp.WebRTC == "proxy" && px != nil && px.Type != "none" && px.Host != ""):
		rtc["ip_handling_policy"] = "disable_non_proxied_udp"
		rtc["multiple_routes_enabled"] = false
		rtc["nonproxied_udp_enabled"] = false
	case fp.WebRTC == "proxy" && !kernelRTC:
		// direct connection: hide local addresses, keep the public one (it is the real exit)
		rtc["ip_handling_policy"] = "default_public_interface_only"
		rtc["multiple_routes_enabled"] = false
		delete(rtc, "nonproxied_udp_enabled")
	default:
		delete(rtc, "ip_handling_policy")
		delete(rtc, "multiple_routes_enabled")
		delete(rtc, "nonproxied_udp_enabled")
	}
	if l := acceptLanguage(fp.Languages); l != "" {
		intl := sub("intl")
		intl["accept_languages"] = l
		intl["selected_languages"] = l
	}
	// Google Chrome allows third-party cookies outside incognito (mode 0); a
	// build that blocks them by default looks like an incognito window.
	// Only set it once so the user's own choice in settings sticks.
	if pr := sub("profile"); pr["cookie_controls_mode"] == nil {
		pr["cookie_controls_mode"] = 0
	}
	b, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// greaseBrands reproduces Chromium's UA-CH brand list for a major version
// (components/embedder_support/user_agent_utils.cc: GetGreasedUserAgentBrandVersion
// and ShuffleBrandList). chrome adds the "Google Chrome" brand.
func greaseBrands(major int, full string, chrome bool) ([]map[string]string, []map[string]string) {
	if major <= 0 {
		major, _ = strconv.Atoi(strings.Split(full, ".")[0])
	}
	if full == "" {
		full = strconv.Itoa(major) + ".0.0.0"
	}
	chars := []string{" ", "(", ":", "-", ".", "/", ")", ";", "=", "?", "_"}
	vers := []string{"8", "99", "24"}
	gName := "Not" + chars[major%len(chars)] + "A" + chars[(major+1)%len(chars)] + "Brand"
	gVer := vers[major%len(vers)]
	m := strconv.Itoa(major)
	type bv struct{ name, short, long string }
	list := []bv{{gName, gVer, gVer + ".0.0.0"}, {"Chromium", m, full}}
	if chrome {
		list = append(list, bv{"Google Chrome", m, full})
	}
	var order []int
	if len(list) == 2 {
		order = []int{major % 2, (major + 1) % 2}
	} else {
		orders := [6][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
		o := orders[major%6]
		order = o[:]
	}
	shuf := make([]bv, len(list))
	for i, b := range list {
		shuf[order[i]] = b
	}
	var brands, fulls []map[string]string
	for _, b := range shuf {
		brands = append(brands, map[string]string{"brand": b.name, "version": b.short})
		fulls = append(fulls, map[string]string{"brand": b.name, "version": b.long})
	}
	return brands, fulls
}

// uaClaimsChrome: a plain Chrome UA (not Edge, Opera, Samsung, Yandex...).
func uaClaimsChrome(ua string) bool {
	if !strings.Contains(ua, "Chrome/") {
		return false
	}
	for _, t := range []string{"Edg/", "EdgA/", "OPR/", "SamsungBrowser/", "YaBrowser/", "Vivaldi/", "Brave", "HeadlessChrome"} {
		if strings.Contains(ua, t) {
			return false
		}
	}
	return true
}

func brandHeader(list []map[string]string) string {
	parts := make([]string, 0, len(list))
	for _, b := range list {
		parts = append(parts, fmt.Sprintf("%q;v=%q", b["brand"], b["version"]))
	}
	return strings.Join(parts, ", ")
}

// acceptLanguageHeader adds Chromium's q-values: "es-CO,es;q=0.9,en;q=0.8".
func acceptLanguageHeader(langs []string) string {
	out := []string{}
	q := 10
	for _, l := range langs {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if len(out) == 0 {
			out = append(out, l)
		} else {
			if q > 1 {
				q--
			}
			out = append(out, fmt.Sprintf("%s;q=0.%d", l, q))
		}
	}
	return strings.Join(out, ",")
}

// docHeaders rewrites a top-level document request's identity headers to the
// emulated values. Only headers the request already carries are changed, so
// the client-hint set still follows the site's Accept-CH.
func (e *emulator) docHeaders(h map[string]string) []map[string]string {
	meta, _ := e.ua["userAgentMetadata"].(map[string]any)
	str := func(k string) string { s, _ := meta[k].(string); return s }
	q := func(s string) string { return strconv.Quote(s) }
	bl := func(k string) string {
		if v, _ := meta[k].(bool); v {
			return "?1"
		}
		return "?0"
	}
	list := func(k string) string {
		v, _ := meta[k].([]map[string]string)
		return brandHeader(v)
	}
	repl := map[string]string{
		"user-agent":                  e.fp.UserAgent,
		"accept-language":             acceptLanguageHeader(e.fp.Languages),
		"sec-ch-ua":                   list("brands"),
		"sec-ch-ua-mobile":            bl("mobile"),
		"sec-ch-ua-platform":          q(str("platform")),
		"sec-ch-ua-platform-version":  q(str("platformVersion")),
		"sec-ch-ua-arch":              q(str("architecture")),
		"sec-ch-ua-bitness":           q(str("bitness")),
		"sec-ch-ua-model":             q(str("model")),
		"sec-ch-ua-full-version":      q(str("fullVersion")),
		"sec-ch-ua-full-version-list": list("fullVersionList"),
		"sec-ch-ua-wow64":             bl("wow64"),
	}
	out := make([]map[string]string, 0, len(h))
	for k, v := range h {
		lk := strings.ToLower(k)
		if r, ok := repl[lk]; ok && (lk == "sec-ch-ua-model" || (r != "" && r != `""`)) {
			v = r
		}
		out = append(out, map[string]string{"name": k, "value": v})
	}
	return out
}

// onBrowserFetch handles the browser-level Document interception.
func (e *emulator) onBrowserFetch(m cdpMsg) {
	var ev struct {
		RequestID string `json:"requestId"`
		Request   struct {
			Headers map[string]string `json:"headers"`
		} `json:"request"`
	}
	if json.Unmarshal(m.Params, &ev) != nil {
		return
	}
	_, _ = e.conn.call("", "Fetch.continueRequest", map[string]any{"requestId": ev.RequestID, "headers": e.docHeaders(ev.Request.Headers)})
}

// ExitChange is sent when a running profile's proxy exit moves to another
// address mid-session (rotating residential pools drop nodes even with a
// sticky session id).
type ExitChange struct {
	ProfileID string `json:"profileId"`
	Name      string `json:"name"`
	OldIP     string `json:"oldIp"`
	NewIP     string `json:"newIp"`
	Country   string `json:"country"`
	City      string `json:"city"`
	OldTZ     string `json:"oldTz"`
	NewTZ     string `json:"newTz"`
	Applied   bool   `json:"applied"` // timezone / geolocation re-matched in the open pages
}

var exitWatchEvery = 60 * time.Second

// retarget re-applies timezone and geolocation to every open page and to
// pages opened from now on. Languages stay as launched: changing them in a
// running browser is itself a tell, so the UI asks for a restart instead.
func (e *emulator) retarget(tz string, lat, lon float64, geo bool) {
	e.fpMu.Lock()
	if tz != "" {
		e.fp.Timezone = tz
	}
	if geo {
		e.fp.Latitude, e.fp.Longitude = lat, lon
	}
	fp := e.fp
	e.fpMu.Unlock()
	e.pages.Range(func(k, _ any) bool {
		sid := k.(string)
		if tz != "" {
			_, _ = e.conn.call(sid, "Emulation.setTimezoneOverride", map[string]any{"timezoneId": tz})
		}
		if geo && (lat != 0 || lon != 0) {
			_, _ = e.conn.call(sid, "Emulation.setGeolocationOverride", map[string]any{"latitude": lat, "longitude": lon, "accuracy": 30 + float64(fp.NoiseSeed%50)})
		}
		return true
	})
}

// watchExit re-checks the exit while the profile runs and re-matches the
// region settings when it moves.
// exitTarget is the running browser the exit watcher re-matches: the open
// kernel's emulator or the Undetectable kernel's CDP overrider.
type exitTarget interface {
	currentTZ() string
	retarget(tz string, lat, lon float64, geo bool)
}

func (e *emulator) currentTZ() string {
	e.fpMu.Lock()
	defer e.fpMu.Unlock()
	return e.fp.Timezone
}

// nativeExit adapts the Undetectable session's overrider.
type nativeExit struct {
	ov   *undetectable.Overrider
	mu   sync.Mutex
	tz   string
	seed int64
}

func (n *nativeExit) currentTZ() string { n.mu.Lock(); defer n.mu.Unlock(); return n.tz }
func (n *nativeExit) retarget(tz string, lat, lon float64, geo bool) {
	n.mu.Lock()
	if tz != "" {
		n.tz = tz
	}
	n.mu.Unlock()
	n.ov.Retarget(tz, lat, lon, 30+float64(n.seed%50), geo)
}

func (s *Store) watchExit(p Profile, px *Proxy, em exitTarget, ip string) {
	if px == nil || px.Type == "none" || px.Host == "" || !needsGeo(p.Fingerprint) {
		return
	}
	if id := px.CoreOf; id != "" || px.ID != "" {
		if id == "" {
			id = px.ID
		}
		if saved, ok := s.GetProxy(id); ok && saved.IP != "" && time.Since(time.Unix(saved.Checked, 0)) < 5*time.Minute {
			ip = saved.IP // the check matchFP just made
		}
	}
	t := time.NewTicker(exitWatchEvery)
	defer t.Stop()
	for range t.C {
		if _, ok := runReg.get(p.ID); !ok {
			return
		}
		m := s.liveExit(px, 0)
		if !m.OK || m.Stale || m.IP == "" || m.IP == ip {
			continue
		}
		oldTZ := em.currentTZ()
		ch := ExitChange{ProfileID: p.ID, Name: p.Name, OldIP: ip, NewIP: m.IP, Country: m.Country, City: m.City, OldTZ: oldTZ, NewTZ: oldTZ}
		tz := ""
		if p.Fingerprint.TimezoneFromIP && m.Timezone != "" && m.Timezone != oldTZ {
			tz, ch.NewTZ = m.Timezone, m.Timezone
		}
		geo := p.Fingerprint.GeoFromIP && (m.Lat != 0 || m.Lon != 0)
		if tz != "" || geo {
			em.retarget(tz, m.Lat, m.Lon, geo)
			ch.Applied = true
		}
		ip = m.IP
		if fn := s.onExitChange; fn != nil {
			fn(ch)
		}
	}
}
