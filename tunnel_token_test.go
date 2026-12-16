package main

import "testing"

func TestCFTokenOf(t *testing.T) {
	tok := "eyJhIjoiMTIzNDU2Nzg5MCIsInQiOiJhYmNkZWYiLCJzIjoiWFlaIn0abcdefgh"
	for _, in := range []string{tok, " " + tok + " ", "cloudflared.exe service install " + tok, "sudo cloudflared tunnel run --token " + tok, `cloudflared service install "` + tok + `"`} {
		if got := cfTokenOf(in); got != tok {
			t.Fatalf("%q -> %q", in, got)
		}
	}
	if cfTokenOf("") != "" {
		t.Fatal("empty")
	}
}
