package main

import (
	"errors"
	"net/url"
	"strings"
)

// ---- Wails bindings: 账号保险箱 ----

func (a *App) VaultList(profileID string) ([]VaultView, error) { return vaultSt.List(profileID) }

func (a *App) VaultPut(in VaultInput) (VaultView, error) {
	v, err := vaultSt.Put(in)
	a.store.auditNamed("ui", "vault.save", in.ProfileID, in.Platform+" "+in.Username, err, "")
	return v, err
}

func (a *App) VaultDelete(id string) error {
	err := vaultSt.Delete(id)
	a.store.auditNamed("ui", "vault.delete", "", id, err, "")
	return err
}

// VaultReveal returns one account's password for the eye button.
func (a *App) VaultReveal(id string) (string, error) {
	acc, pw, _, err := vaultSt.secrets(id)
	a.store.auditNamed("ui", "vault.reveal", acc.ProfileID, acc.Platform+" "+acc.Username, err, "")
	return pw, err
}

// VaultTOTP returns the current 2FA code of an account.
func (a *App) VaultTOTP(id string) (TOTPCode, error) {
	_, _, sec, err := vaultSt.secrets(id)
	if err != nil {
		return TOTPCode{}, err
	}
	if sec == "" {
		return TOTPCode{}, errors.New("这个账号没有绑定 2FA 密钥")
	}
	return totpNow(sec)
}

// VaultTOTPPreview checks a secret typed in the editor before it is saved.
func (a *App) VaultTOTPPreview(secret string) (TOTPCode, error) { return totpNow(secret) }

// VaultSummary maps profile ID -> its accounts (no secrets), for list chips.
func (a *App) VaultSummary() map[string][]VaultView {
	all, _ := vaultSt.List("")
	out := map[string][]VaultView{}
	for _, v := range all {
		out[v.ProfileID] = append(out[v.ProfileID], v)
	}
	return out
}

// VaultBackend names how the master key is protected (DPAPI on Windows).
func (a *App) VaultBackend() string { return vaultKeyBackend }

// VaultFillResult says what autofill typed.
type VaultFillResult struct {
	Filled []string `json:"filled"` // username | password | totp
	Host   string   `json:"host"`
}

// VaultFill types an account into the login form of the running
// environment's current tab, key by key like a person. what: "" = every field
// found, or username | password | totp. With an account URL set, it only types
// into a page on that site (a look-alike phishing page gets nothing).
func (a *App) VaultFill(profileID, accountID, what string) (VaultFillResult, error) {
	res, err := vaultFill(profileID, accountID, what)
	a.store.auditNamed("ui", "vault.fill", profileID, accountID, err, strings.Join(res.Filled, ","))
	return res, err
}

func sameSite(pageHost, accURL string) bool {
	u, err := url.Parse(accURL)
	if err != nil || u.Host == "" {
		u, err = url.Parse("https://" + strings.TrimPrefix(accURL, "//"))
		if err != nil {
			return false
		}
	}
	want := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	have := strings.TrimPrefix(strings.ToLower(pageHost), "www.")
	if want == "" {
		return true
	}
	return have == want || strings.HasSuffix(have, "."+want) || strings.HasSuffix(want, "."+have)
}

// platformHosts: the sites each platform logs in on, for the phishing check
// when an account has no URL of its own.
var platformHosts = map[string][]string{
	"x": {"x.com", "twitter.com"}, "tiktok": {"tiktok.com"}, "instagram": {"instagram.com"}, "facebook": {"facebook.com", "meta.com"},
	"reddit": {"reddit.com"}, "youtube": {"youtube.com", "google.com"}, "discord": {"discord.com"}, "linkedin": {"linkedin.com"},
	"telegram": {"telegram.org"}, "pinterest": {"pinterest.com"}, "amazon": {"amazon."}, "tiktokshop": {"tiktok.com", "tiktokshop.com"},
	"shopify": {"shopify.com"}, "shopee": {"shopee."}, "temu": {"temu.com"}, "ebay": {"ebay."}, "etsy": {"etsy.com"}, "walmart": {"walmart.com"},
	"google": {"google.com"}, "gmail": {"google.com"}, "outlook": {"live.com", "microsoft.com", "outlook.com"},
}

func platformAllows(platform, host string) bool {
	list, ok := platformHosts[platform]
	if !ok {
		return true // "web" and unknown platforms: no built-in site list
	}
	h := strings.ToLower(host)
	for _, s := range list {
		if strings.HasSuffix(s, ".") {
			if strings.Contains(h, s) {
				return true
			}
		} else if h == s || strings.HasSuffix(h, "."+s) {
			return true
		}
	}
	return false
}

const vaultFindJS = `(() => {
  const vis = (el) => { if (!el || el.disabled || el.readOnly) return false; const st = getComputedStyle(el); if (st.visibility === 'hidden' || st.display === 'none') return false; const r = el.getBoundingClientRect(); return r.width > 4 && r.height > 4; };
  document.querySelectorAll('[data-gb-fill]').forEach(e => e.removeAttribute('data-gb-fill'));
  const inputs = [...document.querySelectorAll('input')].filter(vis);
  const attr = (e) => [e.name, e.id, e.autocomplete, e.placeholder, e.getAttribute('aria-label'), e.type].join(' ').toLowerCase();
  const pass = inputs.find(e => e.type === 'password');
  let otp = inputs.find(e => /one-time-code/.test(e.autocomplete || '') || /otp|totp|2fa|two.?factor|verification|verify|auth.?code|security.?code|验证码|动态码/.test(attr(e)) && e.type !== 'password');
  if (!otp && !pass) otp = inputs.find(e => (e.maxLength === 6 || e.maxLength === 8) && /numeric|tel|text|number/.test(e.inputMode || e.type));
  let user = inputs.find(e => /username|email/.test(e.autocomplete || '')) ||
    inputs.find(e => e.type === 'email') ||
    inputs.find(e => e !== otp && e.type !== 'password' && /user|email|login|account|phone|mobile|identifier|账号|用户名|邮箱|手机/.test(attr(e)));
  if (!user && pass) { const i = inputs.indexOf(pass); for (let j = i - 1; j >= 0; j--) { const e = inputs[j]; if (/^(text|email|tel|)$/.test(e.type) && e !== otp) { user = e; break; } } }
  if (user) user.setAttribute('data-gb-fill', 'u');
  if (pass) pass.setAttribute('data-gb-fill', 'p');
  if (otp && otp !== user) otp.setAttribute('data-gb-fill', 't');
  return { host: location.hostname, u: !!user, p: !!pass, t: !!otp && otp !== user };
})()`

func vaultFill(profileID, accountID, what string) (VaultFillResult, error) {
	var res VaultFillResult
	acc, pw, sec, err := vaultSt.secrets(accountID)
	if err != nil {
		return res, err
	}
	if acc.ProfileID != profileID {
		return res, errors.New("这个账号不属于该环境")
	}
	rs, ok := runReg.get(profileID)
	if !ok || !strings.HasPrefix(rs.WSURL, "ws") {
		return res, errors.New("环境未运行（或是 Firefox 内核，不支持自动填充）")
	}
	drv, err := newCDPDriver(rs.WSURL)
	if err != nil {
		return res, err
	}
	defer drv.Close()
	d, ok := drv.(*cdpDriver)
	if !ok {
		return res, errors.New("不支持的浏览器连接")
	}
	var found struct {
		Host    string
		U, P, T bool
	}
	if err := d.eval(vaultFindJS, &found); err != nil {
		return res, err
	}
	res.Host = found.Host
	if acc.URL != "" && !sameSite(found.Host, acc.URL) {
		return res, errors.New("当前页面（" + found.Host + "）不是这个账号的登录网站，为防钓鱼已停止填充")
	}
	if acc.URL == "" && !platformAllows(acc.Platform, found.Host) {
		return res, errors.New("当前页面（" + found.Host + "）不属于 " + acc.Platform + "，为防钓鱼已停止填充；如确需填充，请在账号里填写登录网址")
	}
	want := func(k string) bool { return what == "" || what == k }
	if want("username") && found.U && acc.Username != "" {
		if err := d.HumanType(`[data-gb-fill="u"]`, acc.Username, true); err != nil {
			return res, err
		}
		res.Filled = append(res.Filled, "username")
	}
	if want("password") && found.P && pw != "" {
		if err := d.HumanType(`[data-gb-fill="p"]`, pw, true); err != nil {
			return res, err
		}
		res.Filled = append(res.Filled, "password")
	}
	if want("totp") && found.T && sec != "" {
		code, err := totpNow(sec)
		if err != nil {
			return res, err
		}
		if code.Remaining < 4 { // about to roll over: wait for the next one
			hsleep(float64(code.Remaining)*1000+300, float64(code.Remaining)*1000+600)
			code, _ = totpNow(sec)
		}
		if err := d.HumanType(`[data-gb-fill="t"]`, code.Code, true); err != nil {
			return res, err
		}
		res.Filled = append(res.Filled, "totp")
	}
	if len(res.Filled) == 0 {
		return res, errors.New("当前页面没有找到可填写的登录输入框")
	}
	return res, nil
}
