package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"unicode"
)

// 表格导入: move environments in from Excel / CSV / JSON, including AdsPower
// and BitBrowser exports. Headers are matched by alias (Chinese or English,
// any case / spacing; the alias table comes from Moltskin-Browser's
// table_import.py, MIT). Every row is applied on its own, so one bad row does
// not stop the rest, and a row's external ID (acc_id / serial number / 外部ID)
// makes re-imports idempotent: the same row updates the environment it made
// last time instead of creating a duplicate.

const importMaxRows = 2000

var importAliases = map[string][]string{
	"name":        {"窗口名称", "窗口名", "窗口编号", "环境名称", "环境名", "环境编号", "浏览器名称", "浏览器名", "名称", "店铺名称", "店铺名", "name", "profile", "profilename", "window", "windowname", "accountname", "title", "envname", "browsername", "accname", "shopname"},
	"external_id": {"acc_id", "accid", "user_id", "userid", "serial_number", "serialnumber", "serial", "external_id", "externalid", "env_id", "envid", "browser_id", "browserid", "外部id", "外部编号", "原平台id", "原平台编号", "环境id", "账号id", "序列号", "序号"},
	"platform":    {"平台", "账号平台", "打开平台", "社媒平台", "所属平台", "站点", "渠道", "platform", "platformname", "accountplatform", "socialplatform", "site", "channel"},
	"username":    {"账号", "账户", "账号邮箱", "账号/邮箱", "平台账号", "用户名", "邮箱", "登录账号", "登录名", "登录用户名", "account", "username", "user", "email", "mail", "login", "accountusername", "platformusername", "accountuser", "accusername"},
	"password":    {"密码", "账号密码", "登录密码", "账户密码", "平台密码", "password", "pass", "pwd", "accountpassword", "platformpassword"},
	"totp":        {"2fa", "totp", "2fa密钥", "2fa/totp", "2fa/totp密钥", "totp密钥", "二步验证", "二步验证密钥", "谷歌验证", "谷歌验证码", "谷歌验证密钥", "动态码密钥", "验证码密钥", "密钥", "secret", "otp", "totpsecret", "fasecretkey", "fakey", "twofa", "2fasecret", "googleauth"},
	"proxy":       {"代理", "代理ip", "代理地址", "代理信息", "代理串", "代理ip整串", "代理配置", "代理ip端口", "代理服务器", "proxy", "proxyurl", "proxystring", "proxyinfo", "proxyconfig", "proxyaddress"},
	"proxy_type":  {"代理协议", "代理类型", "代理方式", "代理软件", "协议类型", "协议", "protocol", "proxyprotocol", "proxytype", "proxysoft"},
	"proxy_host":  {"代理主机", "主机", "代理ip地址", "代理ip域名", "代理服务器地址", "ip地址", "服务器", "proxyhost", "host", "server", "iphost", "proxyip", "ipaddress", "ip"},
	"proxy_port":  {"代理端口", "端口", "proxyport", "port"},
	"proxy_user":  {"代理账号", "代理用户名", "代理账户", "proxyuser", "proxyusername", "proxyaccount"},
	"proxy_pass":  {"代理密码", "proxypass", "proxypassword"},
	"group":       {"分组", "所属分组", "分组名称", "分组名", "窗口分组", "环境分组", "组名", "团队分组", "文件夹", "group", "groupname", "folder"},
	"urls":        {"起始页", "起始页网址", "启动页", "启动网址", "打开网址", "指定网址", "指定打开网址", "平台网址", "网址", "目标网址", "url", "urls", "tab", "tabs", "opentabs", "taburl", "taburls", "startupurl", "startupurls", "website", "openurl", "openurls", "domainname", "extopenurls", "extraurl", "platformurl"},
	"tags":        {"标签", "tag", "tags", "label", "labels"},
	"remark":      {"备注", "备注信息", "窗口备注", "环境备注", "说明", "描述", "remark", "remarks", "profileremark", "note", "notes", "memo", "comment"},
	"cookies":     {"cookie", "cookies", "cookie信息", "cookie数据", "cookie内容", "cookiejson", "cookiestr", "cookiebase64"},
	"os":          {"操作系统", "系统", "系统类型", "内核系统", "平台系统", "os", "ostype", "osfamily", "system", "operatingsystem"},
	"resolution":  {"屏幕分辨率", "分辨率", "resolution", "screenresolution"},
	"ua":          {"useragent", "ua", "浏览器ua", "自定义ua", "chromiumuseragent"},
}

var importFieldCN = map[string]string{"name": "名称", "external_id": "外部ID", "platform": "平台", "username": "账号", "password": "密码", "totp": "2FA", "proxy": "代理", "proxy_type": "代理类型", "proxy_host": "代理主机", "proxy_port": "代理端口", "proxy_user": "代理账号", "proxy_pass": "代理密码", "group": "分组", "urls": "启动网址", "tags": "标签", "remark": "备注", "cookies": "Cookie", "os": "系统", "resolution": "分辨率", "ua": "UA"}

func normHeader(h string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))) {
		if unicode.IsSpace(r) || r == '-' || r == '_' || r == '(' || r == ')' || r == '（' || r == '）' || r == ':' || r == '：' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

var importAliasIndex = func() map[string]string {
	m := map[string]string{}
	for k, list := range importAliases {
		for _, a := range list {
			m[normHeader(a)] = k
		}
	}
	return m
}()

// mapHeaders returns column index -> field key; unknown columns are skipped.
func mapHeaders(headers []string) map[int]string {
	out := map[int]string{}
	used := map[string]bool{}
	for i, h := range headers {
		if k, ok := importAliasIndex[normHeader(h)]; ok && !used[k] {
			out[i], used[k] = k, true
		}
	}
	return out
}

// ---- readers ----

func readImportTable(name string, data []byte) ([]string, [][]string, error) {
	ext := strings.ToLower(path.Ext(name))
	switch {
	case ext == ".xlsx" || bytes.HasPrefix(data, []byte("PK\x03\x04")):
		return readXLSX(data)
	case ext == ".json" || bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) || bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")):
		return readJSONTable(data)
	case ext == ".xls":
		return nil, nil, errors.New("不支持旧版 .xls，请在 Excel 里另存为 .xlsx 或 CSV")
	default:
		return readCSV(data)
	}
}

func readCSV(data []byte) ([]string, [][]string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	first := string(data)
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	if strings.Count(first, "\t") > strings.Count(first, ",") {
		r.Comma = '\t'
	} else if strings.Count(first, ";") > strings.Count(first, ",") {
		r.Comma = ';'
	}
	all, err := r.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("CSV 解析失败：%w", err)
	}
	if len(all) == 0 {
		return nil, nil, errors.New("文件是空的")
	}
	return all[0], all[1:], nil
}

func readJSONTable(data []byte) ([]string, [][]string, error) {
	var arr []map[string]any
	if err := json.Unmarshal(data, &arr); err != nil {
		var wrap map[string]any
		if json.Unmarshal(data, &wrap) != nil {
			return nil, nil, errors.New("JSON 需要是对象数组")
		}
		for _, k := range []string{"data", "list", "items", "profiles", "rows"} {
			if v, ok := wrap[k]; ok {
				b, _ := json.Marshal(v)
				if json.Unmarshal(b, &arr) == nil {
					break
				}
			}
		}
		if arr == nil {
			return nil, nil, errors.New("JSON 里找不到环境列表")
		}
	}
	var headers []string
	seen := map[string]bool{}
	for _, o := range arr {
		for k := range o {
			if !seen[k] {
				seen[k] = true
				headers = append(headers, k)
			}
		}
	}
	rows := make([][]string, 0, len(arr))
	for _, o := range arr {
		row := make([]string, len(headers))
		for i, h := range headers {
			switch v := o[h].(type) {
			case nil:
			case string:
				row[i] = v
			case float64:
				row[i] = strconv.FormatFloat(v, 'f', -1, 64)
			default:
				b, _ := json.Marshal(v)
				row[i] = string(b)
			}
		}
		rows = append(rows, row)
	}
	return headers, rows, nil
}

// readXLSX reads the first worksheet of an .xlsx file (shared + inline strings).
func readXLSX(data []byte) ([]string, [][]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, fmt.Errorf("xlsx 打不开：%w", err)
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[strings.TrimPrefix(f.Name, "/")] = f
	}
	read := func(n string) []byte {
		f := files[n]
		if f == nil {
			return nil
		}
		rc, err := f.Open()
		if err != nil {
			return nil
		}
		defer rc.Close()
		b, _ := io.ReadAll(io.LimitReader(rc, 200<<20))
		return b
	}
	var shared []string
	if b := read("xl/sharedStrings.xml"); b != nil {
		var sst struct {
			SI []struct {
				T string `xml:"t"`
				R []struct {
					T string `xml:"t"`
				} `xml:"r"`
			} `xml:"si"`
		}
		_ = xml.Unmarshal(b, &sst)
		for _, si := range sst.SI {
			s := si.T
			for _, r := range si.R {
				s += r.T
			}
			shared = append(shared, s)
		}
	}
	sheet := "xl/worksheets/sheet1.xml"
	if wb := read("xl/workbook.xml"); wb != nil {
		var w struct {
			Sheets []struct {
				RID string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
			} `xml:"sheets>sheet"`
		}
		var rels struct {
			R []struct {
				ID     string `xml:"Id,attr"`
				Target string `xml:"Target,attr"`
			} `xml:"Relationship"`
		}
		if xml.Unmarshal(wb, &w) == nil && len(w.Sheets) > 0 && xml.Unmarshal(read("xl/_rels/workbook.xml.rels"), &rels) == nil {
			for _, r := range rels.R {
				if r.ID == w.Sheets[0].RID {
					t := strings.TrimPrefix(r.Target, "/")
					if !strings.HasPrefix(t, "xl/") {
						t = "xl/" + t
					}
					sheet = t
				}
			}
		}
	}
	b := read(sheet)
	if b == nil {
		return nil, nil, errors.New("xlsx 里没有工作表")
	}
	var ws struct {
		Rows []struct {
			C []struct {
				R  string `xml:"r,attr"`
				T  string `xml:"t,attr"`
				V  string `xml:"v"`
				IS struct {
					T string `xml:"t"`
					R []struct {
						T string `xml:"t"`
					} `xml:"r"`
				} `xml:"is"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
	}
	if err := xml.Unmarshal(b, &ws); err != nil {
		return nil, nil, fmt.Errorf("工作表解析失败：%w", err)
	}
	var table [][]string
	for _, row := range ws.Rows {
		var cells []string
		for i, c := range row.C {
			col := i
			if c.R != "" {
				col = colIndex(c.R)
			}
			for len(cells) <= col {
				cells = append(cells, "")
			}
			v := c.V
			switch c.T {
			case "s":
				if n, err := strconv.Atoi(c.V); err == nil && n >= 0 && n < len(shared) {
					v = shared[n]
				}
			case "inlineStr":
				v = c.IS.T
				for _, r := range c.IS.R {
					v += r.T
				}
			}
			cells[col] = v
		}
		table = append(table, cells)
	}
	if len(table) == 0 {
		return nil, nil, errors.New("工作表是空的")
	}
	return table[0], table[1:], nil
}

func colIndex(ref string) int {
	n := 0
	for _, r := range ref {
		if r >= 'A' && r <= 'Z' {
			n = n*26 + int(r-'A'+1)
		} else if r >= 'a' && r <= 'z' {
			n = n*26 + int(r-'a'+1)
		} else {
			break
		}
	}
	return n - 1
}

// ---- preview + import ----

type ImportColumn struct {
	Header string `json:"header"`
	Field  string `json:"field"` // "" = ignored
	Label  string `json:"label"`
}

type ImportPreview struct {
	Columns []ImportColumn `json:"columns"`
	Rows    int            `json:"rows"`
	Sample  [][]string     `json:"sample"`
	Source  string         `json:"source"` // AdsPower | BitBrowser | 通用表格
	Warn    string         `json:"warn,omitempty"`
}

type ImportOptions struct {
	Kernel      string `json:"kernel"`      // "" = template / default
	OS          string `json:"os"`          // "" = row's system, else template
	Group       string `json:"group"`       // default group when the row has none
	OnDuplicate string `json:"onDuplicate"` // update (default) | skip
}

type ImportRowError struct {
	Row   int    `json:"row"` // 1-based data row (header excluded)
	Name  string `json:"name"`
	Error string `json:"error"`
}

type ImportResult struct {
	Created  int              `json:"created"`
	Updated  int              `json:"updated"`
	Skipped  int              `json:"skipped"`
	Failed   []ImportRowError `json:"failed"`
	Accounts int              `json:"accounts"`
	Proxies  int              `json:"proxies"`
}

func decodeUpload(b64 string) ([]byte, error) {
	if i := strings.Index(b64, ","); i >= 0 && strings.HasPrefix(b64, "data:") {
		b64 = b64[i+1:]
	}
	return base64.StdEncoding.DecodeString(b64)
}

func guessSource(headers []string) string {
	j := strings.ToLower(strings.Join(headers, "|"))
	switch {
	case strings.Contains(j, "acc_id") || strings.Contains(j, "fakey") || strings.Contains(j, "domain_name") || strings.Contains(j, "proxysoft"):
		return "AdsPower"
	case strings.Contains(j, "serial") || strings.Contains(j, "序号") && strings.Contains(j, "代理类型"):
		return "BitBrowser"
	}
	return "通用表格"
}

// ImportTablePreview reads a file (base64) and shows how its columns map.
func (a *App) ImportTablePreview(fileName, b64 string) (ImportPreview, error) {
	data, err := decodeUpload(b64)
	if err != nil {
		return ImportPreview{}, errors.New("文件读取失败")
	}
	headers, rows, err := readImportTable(fileName, data)
	if err != nil {
		return ImportPreview{}, err
	}
	m := mapHeaders(headers)
	pv := ImportPreview{Rows: len(rows), Source: guessSource(headers)}
	for i, h := range headers {
		pv.Columns = append(pv.Columns, ImportColumn{Header: h, Field: m[i], Label: importFieldCN[m[i]]})
	}
	for i := 0; i < len(rows) && i < 5; i++ {
		pv.Sample = append(pv.Sample, rows[i])
	}
	if len(rows) > importMaxRows {
		pv.Warn = fmt.Sprintf("一次最多导入 %d 行，这个文件有 %d 行，超出部分请分批导入", importMaxRows, len(rows))
	}
	if !mappedAny(m, "name", "external_id", "proxy", "proxy_host", "username") {
		pv.Warn = "没有认出任何列（需要至少有名称、外部ID、代理或账号中的一列）"
	}
	return pv, nil
}

func mappedAny(m map[int]string, keys ...string) bool {
	for _, v := range m {
		for _, k := range keys {
			if v == k {
				return true
			}
		}
	}
	return false
}

// ImportTable creates (or, by external ID, updates) one environment per row.
func (a *App) ImportTable(fileName, b64 string, opt ImportOptions) (ImportResult, error) {
	var res ImportResult
	data, err := decodeUpload(b64)
	if err != nil {
		return res, errors.New("文件读取失败")
	}
	headers, rows, err := readImportTable(fileName, data)
	if err != nil {
		return res, err
	}
	if len(rows) > importMaxRows {
		rows = rows[:importMaxRows]
	}
	m := mapHeaders(headers)
	byExt := map[string]Profile{}
	for _, p := range a.store.ListProfiles() {
		if p.ExternalID != "" {
			byExt[p.ExternalID] = p
		}
	}
	proxyKey := map[string]string{}
	for _, px := range a.store.ListProxies() {
		proxyKey[strings.ToLower(fmt.Sprintf("%s:%d:%s", px.Host, px.Port, px.User))] = px.ID
	}
	for i, raw := range rows {
		rec := map[string]string{}
		empty := true
		for col, key := range m {
			if col < len(raw) {
				if v := strings.TrimSpace(raw[col]); v != "" {
					rec[key], empty = v, false
				}
			}
		}
		if empty {
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					res.Failed = append(res.Failed, ImportRowError{Row: i + 1, Name: rec["name"], Error: fmt.Sprint(r)})
				}
			}()
			if err := a.importRow(rec, opt, byExt, proxyKey, &res); err != nil {
				res.Failed = append(res.Failed, ImportRowError{Row: i + 1, Name: rec["name"], Error: err.Error()})
			}
		}()
	}
	a.store.auditNamed("ui", "profile.import", "", fileName, nil, fmt.Sprintf("新建 %d · 更新 %d · 跳过 %d · 失败 %d", res.Created, res.Updated, res.Skipped, len(res.Failed)))
	return res, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '，' || r == '\n' || r == ';' || r == '；' || r == '|' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func normImportOS(s string) string {
	l := strings.ToLower(s)
	switch {
	case strings.Contains(l, "mac") || strings.Contains(l, "苹果"):
		return "macos"
	case strings.Contains(l, "win"):
		return "windows"
	case strings.Contains(l, "linux"):
		return "linux"
	case strings.Contains(l, "android") || strings.Contains(l, "安卓"):
		return "android"
	case strings.Contains(l, "ios") || strings.Contains(l, "iphone"):
		return "ios"
	}
	return ""
}

func normPlatform(s string) string {
	l := strings.ToLower(strings.TrimSpace(s))
	for _, k := range []string{"tiktokshop", "tiktok", "instagram", "facebook", "reddit", "youtube", "discord", "linkedin", "telegram", "pinterest", "amazon", "shopify", "shopee", "temu", "ebay", "etsy", "walmart", "gmail", "google", "outlook"} {
		if strings.Contains(strings.ReplaceAll(l, " ", ""), k) {
			return k
		}
	}
	if l == "x" || strings.Contains(l, "twitter") || strings.Contains(l, "x.com") {
		return "x"
	}
	return "web"
}

// importProxy turns a row's proxy columns into a saved proxy ID ("" = none).
func (a *App) importProxy(rec map[string]string, keys map[string]string, res *ImportResult) (string, error) {
	line := rec["proxy"]
	typ := strings.ToLower(rec["proxy_type"])
	if strings.Contains(typ, "noproxy") || typ == "no_proxy" || typ == "不使用代理" || typ == "直连" || typ == "none" {
		return "", nil
	}
	if line == "" && rec["proxy_host"] != "" {
		line = rec["proxy_host"]
		if rec["proxy_port"] != "" {
			line += ":" + rec["proxy_port"]
		}
		if rec["proxy_user"] != "" {
			line += ":" + rec["proxy_user"] + ":" + rec["proxy_pass"]
		}
	}
	if line == "" {
		return "", nil
	}
	def := "auto"
	switch {
	case strings.Contains(typ, "socks"):
		def = "socks5"
	case strings.Contains(typ, "https"):
		def = "https"
	case strings.Contains(typ, "http"):
		def = "http"
	}
	px, err := ParseProxyLine(line, def)
	if err != nil {
		return "", fmt.Errorf("代理无法识别：%v", err)
	}
	k := strings.ToLower(fmt.Sprintf("%s:%d:%s", px.Host, px.Port, px.User))
	if id, ok := keys[k]; ok {
		return id, nil
	}
	px.Tag = "表格导入"
	saved := a.store.PutProxy(px)
	keys[k] = saved.ID
	res.Proxies++
	return saved.ID, nil
}

func (a *App) importRow(rec map[string]string, opt ImportOptions, byExt map[string]Profile, proxyKeys map[string]string, res *ImportResult) error {
	ext := rec["external_id"]
	name := rec["name"]
	if name == "" {
		name = ext
	}
	if name == "" && rec["username"] != "" {
		name = rec["username"]
	}
	if name == "" {
		name = "导入环境"
	}
	pxID, err := a.importProxy(rec, proxyKeys, res)
	if err != nil {
		return err
	}
	var p Profile
	existing, dup := byExt[ext]
	if ext != "" && dup {
		if opt.OnDuplicate == "skip" {
			res.Skipped++
			return nil
		}
		p = existing
	} else {
		osName := normImportOS(rec["os"])
		if osName == "" {
			osName = opt.OS
		}
		if osName == "" || osName == "tpl" {
			osName = "tpl"
		}
		made := a.CreateTypedProfilesKernel(name, "desktop", osName, 1, pxID, firstNonEmpty(rec["group"], opt.Group), opt.Kernel)
		if len(made) == 0 {
			return errors.New("创建失败")
		}
		p = made[0]
		res.Created++
	}
	p.Name = name
	p.ExternalID = ext
	if g := firstNonEmpty(rec["group"], opt.Group); g != "" {
		p.Group = g
	}
	if pxID != "" {
		p.ProxyID, p.InlineProxy = pxID, nil
	}
	if r := rec["remark"]; r != "" {
		p.Notes = r
	}
	for _, t := range splitList(rec["tags"]) {
		if !containsStr(p.Tags, t) {
			p.Tags = append(p.Tags, t)
		}
	}
	if u := splitList(rec["urls"]); len(u) > 0 {
		for i, s := range u {
			if !strings.Contains(s, "://") {
				u[i] = "https://" + s
			}
		}
		p.StartURLs = u
	}
	if c := rec["cookies"]; c != "" {
		if js, ok := normCookies(c); ok {
			p.Cookies = js
		}
	}
	if ua := rec["ua"]; strings.HasPrefix(ua, "Mozilla/") {
		p.Fingerprint.UserAgent = ua
		if p.Kernel == "nexcore" {
			p.Fingerprint.NexUAMode = "custom"
		}
	}
	if w, h, ok := parseRes(rec["resolution"]); ok {
		p.Fingerprint.ScreenWidth, p.Fingerprint.ScreenHeight = w, h
	}
	saved := a.store.PutProfile(p)
	if dup && ext != "" {
		res.Updated++
	}
	byExt[ext] = saved
	if rec["username"] != "" || rec["password"] != "" || rec["totp"] != "" {
		in := VaultInput{ProfileID: saved.ID, Platform: normPlatform(rec["platform"]), Username: rec["username"], Password: rec["password"], TOTP: rec["totp"]}
		if l, _ := vaultSt.List(saved.ID); len(l) > 0 {
			for _, v := range l {
				if v.Username == in.Username && v.Platform == in.Platform {
					in.ID = v.ID
				}
			}
		}
		if _, err := vaultSt.Put(in); err != nil {
			return fmt.Errorf("环境已导入，账号保存失败：%v", err)
		}
		res.Accounts++
	}
	return nil
}

func parseRes(s string) (int, int, bool) {
	s = strings.NewReplacer("×", "x", "*", "x", "X", "x", " ", "").Replace(s)
	a, b, ok := strings.Cut(s, "x")
	if !ok {
		return 0, 0, false
	}
	w, e1 := strconv.Atoi(a)
	h, e2 := strconv.Atoi(b)
	if e1 != nil || e2 != nil || w < 200 || h < 200 {
		return 0, 0, false
	}
	return w, h, true
}

// normCookies accepts a JSON cookie array (or object with "cookies"), plain or base64.
func normCookies(s string) (string, bool) {
	try := func(b []byte) (string, bool) {
		var arr []map[string]any
		if json.Unmarshal(b, &arr) == nil && len(arr) > 0 {
			out, _ := json.Marshal(arr)
			return string(out), true
		}
		var obj struct {
			Cookies []map[string]any `json:"cookies"`
		}
		if json.Unmarshal(b, &obj) == nil && len(obj.Cookies) > 0 {
			out, _ := json.Marshal(obj.Cookies)
			return string(out), true
		}
		return "", false
	}
	if js, ok := try([]byte(s)); ok {
		return js, true
	}
	if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s)); err == nil {
		return try(b)
	}
	return "", false
}
