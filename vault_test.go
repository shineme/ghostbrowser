package main

import (
	"testing"
	"time"
)

func TestTOTPRFC6238(t *testing.T) {
	// RFC 6238 SHA1 secret "12345678901234567890" = base32 GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ
	c, err := parseTOTP("otpauth://totp/x?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&digits=8")
	if err != nil {
		t.Fatal(err)
	}
	for ts, want := range map[int64]string{59: "94287082", 1111111109: "07081804", 1234567890: "89005924"} {
		if got := c.code(time.Unix(ts, 0)); got != want {
			t.Fatalf("t=%d got %s want %s", ts, got, want)
		}
	}
	if _, err := parseTOTP("not base32!!"); err == nil {
		t.Fatal("bad secret accepted")
	}
}

func TestVaultSealRoundTrip(t *testing.T) {
	v := &vaultStore{}
	v.init(t.TempDir())
	if _, err := v.Put(VaultInput{ProfileID: "p1", Platform: "x", Username: "@me", Password: "s3cret", TOTP: "JBSW Y3DP EHPK 3PXP"}); err != nil {
		t.Fatal(err)
	}
	l, _ := v.List("p1")
	if len(l) != 1 || !l[0].HasPassword || !l[0].HasTOTP {
		t.Fatalf("list %+v", l)
	}
	v2 := &vaultStore{}
	v2.init(v.dir)
	_, pw, sec, err := v2.secrets(l[0].ID)
	if err != nil || pw != "s3cret" || sec == "" {
		t.Fatalf("reopen: %v %q %q", err, pw, sec)
	}
	if !sameSite("accounts.x.com", "https://x.com/login") || sameSite("x-login.evil.com", "https://x.com") {
		t.Fatal("sameSite")
	}
	if !platformAllows("amazon", "www.amazon.co.jp") || platformAllows("x", "x.com.evil.io") {
		t.Fatal("platformAllows")
	}
}
