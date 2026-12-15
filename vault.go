package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 账号保险箱: per-environment logins (platform, account, password, 2FA secret).
// Kept in vault.json next to data.json and never synced: passwords and TOTP
// secrets are sealed with AES-256-GCM under a master key that DPAPI binds to
// the Windows user. A key that cannot be opened fails closed: the vault
// reports the error instead of silently making a new key over the old data.

type VaultAccount struct {
	ID        string `json:"id"`
	ProfileID string `json:"profileId"`
	Platform  string `json:"platform"` // x | tiktok | instagram | … | web
	Username  string `json:"username"`
	URL       string `json:"url,omitempty"` // login page; its host is the only one autofill types into
	Note      string `json:"note,omitempty"`
	PassEnc   string `json:"passEnc,omitempty"`
	TOTPEnc   string `json:"totpEnc,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// VaultView is what the UI sees: never the secrets themselves.
type VaultView struct {
	ID          string `json:"id"`
	ProfileID   string `json:"profileId"`
	Platform    string `json:"platform"`
	Username    string `json:"username"`
	URL         string `json:"url,omitempty"`
	Note        string `json:"note,omitempty"`
	HasPassword bool   `json:"hasPassword"`
	HasTOTP     bool   `json:"hasTotp"`
	UpdatedAt   int64  `json:"updatedAt"`
}

// VaultInput saves an account. Empty Password / TOTP keep the stored value;
// ClearPassword / ClearTOTP remove it.
type VaultInput struct {
	ID            string `json:"id"`
	ProfileID     string `json:"profileId"`
	Platform      string `json:"platform"`
	Username      string `json:"username"`
	URL           string `json:"url"`
	Note          string `json:"note"`
	Password      string `json:"password"`
	TOTP          string `json:"totp"`
	ClearPassword bool   `json:"clearPassword"`
	ClearTOTP     bool   `json:"clearTotp"`
}

type vaultStore struct {
	mu       sync.Mutex
	dir      string
	key      []byte
	keyErr   error
	loaded   bool
	Accounts []VaultAccount `json:"accounts"`
}

var vaultSt = &vaultStore{}

func (v *vaultStore) file() string    { return filepath.Join(v.dir, "vault.json") }
func (v *vaultStore) keyFile() string { return filepath.Join(v.dir, "vault.key") }

func (v *vaultStore) init(dir string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.dir = dir
	v.loaded = false
}

// open loads the account list and the master key (lazily, once).
func (v *vaultStore) open() error {
	if v.loaded {
		return v.keyErr
	}
	v.loaded = true
	v.Accounts = nil
	if b, err := os.ReadFile(v.file()); err == nil {
		var doc struct {
			Accounts []VaultAccount `json:"accounts"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			v.keyErr = fmt.Errorf("账号保险箱文件损坏：%w", err)
			return v.keyErr
		}
		v.Accounts = doc.Accounts
	}
	sealed, err := os.ReadFile(v.keyFile())
	switch {
	case err == nil:
		k, err := unprotectKey(sealed)
		if err != nil || len(k) != 32 {
			if err == nil {
				err = errors.New("主密钥长度不对")
			}
			v.keyErr = fmt.Errorf("打不开账号保险箱的主密钥，已停止读写以免覆盖数据：%w", err)
			return v.keyErr
		}
		v.key = k
	case os.IsNotExist(err):
		if v.hasSecrets() {
			v.keyErr = errors.New("账号保险箱的主密钥文件丢失，已加密的密码无法解开；删除这些账号的密码后可继续使用")
			return v.keyErr
		}
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			v.keyErr = err
			return err
		}
		s, err := protectKey(k)
		if err != nil {
			v.keyErr = err
			return err
		}
		if err := os.MkdirAll(v.dir, 0o700); err != nil {
			v.keyErr = err
			return err
		}
		if err := os.WriteFile(v.keyFile(), s, 0o600); err != nil {
			v.keyErr = err
			return err
		}
		v.key = k
	default:
		v.keyErr = err
		return err
	}
	return nil
}

func (v *vaultStore) hasSecrets() bool {
	for _, a := range v.Accounts {
		if a.PassEnc != "" || a.TOTPEnc != "" {
			return true
		}
	}
	return false
}

func (v *vaultStore) save() error {
	b, err := json.MarshalIndent(struct {
		Accounts []VaultAccount `json:"accounts"`
	}{v.Accounts}, "", "  ")
	if err != nil {
		return err
	}
	tmp := v.file() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.file())
}

func (v *vaultStore) seal(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	blk, err := aes.NewCipher(v.key)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return "v1:" + base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (v *vaultStore) unseal(enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, "v1:"))
	if err != nil {
		return "", err
	}
	blk, err := aes.NewCipher(v.key)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	if len(raw) < g.NonceSize() {
		return "", errors.New("密文太短")
	}
	out, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
	if err != nil {
		return "", errors.New("解密失败")
	}
	return string(out), nil
}

func view(a VaultAccount) VaultView {
	return VaultView{ID: a.ID, ProfileID: a.ProfileID, Platform: a.Platform, Username: a.Username, URL: a.URL, Note: a.Note,
		HasPassword: a.PassEnc != "", HasTOTP: a.TOTPEnc != "", UpdatedAt: a.UpdatedAt}
}

func (v *vaultStore) List(profileID string) ([]VaultView, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	err := v.open()
	out := []VaultView{}
	for _, a := range v.Accounts {
		if profileID == "" || a.ProfileID == profileID {
			out = append(out, view(a))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out, err
}

func (v *vaultStore) get(id string) (VaultAccount, error) {
	if err := v.open(); err != nil {
		return VaultAccount{}, err
	}
	for _, a := range v.Accounts {
		if a.ID == id {
			return a, nil
		}
	}
	return VaultAccount{}, errors.New("账号不存在")
}

func (v *vaultStore) Put(in VaultInput) (VaultView, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.open(); err != nil {
		return VaultView{}, err
	}
	in.Platform = strings.ToLower(strings.TrimSpace(in.Platform))
	if in.Platform == "" {
		in.Platform = "web"
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.ProfileID == "" {
		return VaultView{}, errors.New("缺少环境")
	}
	if in.Username == "" && in.Password == "" && in.TOTP == "" {
		return VaultView{}, errors.New("请至少填写账号、密码或 2FA 密钥中的一项")
	}
	if t := strings.TrimSpace(in.TOTP); t != "" {
		if _, err := parseTOTP(t); err != nil {
			return VaultView{}, err
		}
	}
	idx := -1
	for i, a := range v.Accounts {
		if in.ID != "" && a.ID == in.ID {
			idx = i
		}
	}
	now := time.Now().Unix()
	a := VaultAccount{ID: newID(), CreatedAt: now}
	if idx >= 0 {
		a = v.Accounts[idx]
	}
	a.ProfileID, a.Platform, a.Username, a.URL, a.Note, a.UpdatedAt = in.ProfileID, in.Platform, in.Username, strings.TrimSpace(in.URL), strings.TrimSpace(in.Note), now
	var err error
	if in.ClearPassword {
		a.PassEnc = ""
	} else if in.Password != "" {
		if a.PassEnc, err = v.seal(in.Password); err != nil {
			return VaultView{}, err
		}
	}
	if in.ClearTOTP {
		a.TOTPEnc = ""
	} else if t := strings.TrimSpace(in.TOTP); t != "" {
		if a.TOTPEnc, err = v.seal(t); err != nil {
			return VaultView{}, err
		}
	}
	if idx >= 0 {
		v.Accounts[idx] = a
	} else {
		v.Accounts = append(v.Accounts, a)
	}
	return view(a), v.save()
}

func (v *vaultStore) Delete(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.open(); err != nil && !v.loaded {
		return err
	}
	out := v.Accounts[:0]
	for _, a := range v.Accounts {
		if a.ID != id {
			out = append(out, a)
		}
	}
	v.Accounts = out
	return v.save()
}

// DeleteProfile drops every account of a profile (called when it is purged).
func (v *vaultStore) DeleteProfile(profileID string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.open() != nil && len(v.Accounts) == 0 {
		return
	}
	out := v.Accounts[:0]
	changed := false
	for _, a := range v.Accounts {
		if a.ProfileID == profileID {
			changed = true
			continue
		}
		out = append(out, a)
	}
	v.Accounts = out
	if changed {
		_ = v.save()
	}
}

func (v *vaultStore) secrets(id string) (VaultAccount, string, string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	a, err := v.get(id)
	if err != nil {
		return a, "", "", err
	}
	pw, err := v.unseal(a.PassEnc)
	if err != nil {
		return a, "", "", err
	}
	tt, err := v.unseal(a.TOTPEnc)
	return a, pw, tt, err
}

// ---- TOTP (RFC 6238) ----

type totpCfg struct {
	secret []byte
	digits int
	period int64
	algo   string
}

// parseTOTP takes a base32 secret (spaces allowed) or an otpauth:// URI.
func parseTOTP(s string) (totpCfg, error) {
	c := totpCfg{digits: 6, period: 30, algo: "SHA1"}
	raw := strings.TrimSpace(s)
	if strings.HasPrefix(strings.ToLower(raw), "otpauth://") {
		u, err := url.Parse(raw)
		if err != nil {
			return c, fmt.Errorf("otpauth 链接无法解析")
		}
		q := u.Query()
		raw = q.Get("secret")
		if d, err := strconv.Atoi(q.Get("digits")); err == nil && d >= 6 && d <= 8 {
			c.digits = d
		}
		if p, err := strconv.Atoi(q.Get("period")); err == nil && p > 0 {
			c.period = int64(p)
		}
		if a := strings.ToUpper(q.Get("algorithm")); a != "" {
			c.algo = a
		}
	}
	clean := strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "=", "").Replace(raw))
	if clean == "" {
		return c, errors.New("2FA 密钥为空")
	}
	sec, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(clean)
	if err != nil || len(sec) < 5 {
		return c, errors.New("2FA 密钥不是有效的 Base32（或 otpauth:// 链接）")
	}
	c.secret = sec
	return c, nil
}

func (c totpCfg) code(t time.Time) string {
	var h func() hash.Hash = sha1.New
	switch c.algo {
	case "SHA256":
		h = sha256.New
	case "SHA512":
		h = sha512.New
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(t.Unix()/c.period))
	m := hmac.New(h, c.secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := (uint32(sum[off])&0x7f)<<24 | uint32(sum[off+1])<<16 | uint32(sum[off+2])<<8 | uint32(sum[off+3])
	mod := uint32(1)
	for i := 0; i < c.digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", c.digits, bin%mod)
}

type TOTPCode struct {
	Code      string `json:"code"`
	Remaining int    `json:"remaining"` // seconds left in this window
	Period    int    `json:"period"`
}

func totpNow(secret string) (TOTPCode, error) {
	c, err := parseTOTP(secret)
	if err != nil {
		return TOTPCode{}, err
	}
	now := time.Now()
	return TOTPCode{Code: c.code(now), Remaining: int(c.period - now.Unix()%c.period), Period: int(c.period)}, nil
}
