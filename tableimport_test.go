package main

import (
	"archive/zip"
	"bytes"
	"testing"
)

func TestImportReaders(t *testing.T) {
	h, rows, err := readImportTable("a.csv", []byte("\xef\xbb\xbf窗口名称,acc_id,代理类型,代理主机,代理端口,代理账号,代理密码,平台,用户名,密码,2FA密钥,备注\nshop-1,A1,http,1.2.3.4,8080,u,p,TikTok,@a,pw,JBSWY3DPEHPK3PXP,hello\n"))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	m := mapHeaders(h)
	want := map[string]bool{"name": true, "external_id": true, "proxy_type": true, "proxy_host": true, "proxy_port": true, "proxy_user": true, "proxy_pass": true, "platform": true, "username": true, "password": true, "totp": true, "remark": true}
	got := map[string]bool{}
	for _, v := range m {
		got[v] = true
	}
	for k := range want {
		if !got[k] {
			t.Fatalf("header %s not mapped: %v", k, m)
		}
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("xl/sharedStrings.xml")
	w.Write([]byte(`<sst><si><t>name</t></si><si><t>proxy</t></si><si><t>shop-x</t></si></sst>`))
	w, _ = zw.Create("xl/worksheets/sheet1.xml")
	w.Write([]byte(`<worksheet><sheetData><row><c r="A1" t="s"><v>0</v></c><c r="C1" t="s"><v>1</v></c></row><row><c r="A2" t="s"><v>2</v></c><c r="C2" t="inlineStr"><is><t>socks5://a:b@h:1080</t></is></c></row></sheetData></worksheet>`))
	zw.Close()
	h, rows, err = readImportTable("x.xlsx", buf.Bytes())
	if err != nil || len(rows) != 1 || rows[0][0] != "shop-x" || rows[0][2] != "socks5://a:b@h:1080" || h[2] != "proxy" {
		t.Fatalf("xlsx: %v %v %v", err, h, rows)
	}
	h, rows, err = readImportTable("x.json", []byte(`{"data":[{"name":"j1","proxy":"h:1"}]}`))
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	if js, ok := normCookies(`[{"name":"a","value":"b","domain":".x.com"}]`); !ok || js == "" {
		t.Fatal("cookies")
	}
}
