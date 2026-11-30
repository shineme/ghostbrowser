package main

import "testing"

func TestGreaseBrands(t *testing.T) {
	for _, c := range []struct {
		major  int
		chrome bool
		want   string
	}{
		{156, false, `"Not:A-Brand";v="8", "Chromium";v="156"`},
		{131, true, `"Google Chrome";v="131", "Chromium";v="131", "Not_A Brand";v="24"`},
		{124, true, `"Chromium";v="124", "Google Chrome";v="124", "Not-A.Brand";v="99"`},
	} {
		b, _ := greaseBrands(c.major, "", c.chrome)
		if got := brandHeader(b); got != c.want {
			t.Errorf("%d: %s, want %s", c.major, got, c.want)
		}
	}
	if h := acceptLanguageHeader([]string{"es-CO", "es", "en"}); h != "es-CO,es;q=0.9,en;q=0.8" {
		t.Error(h)
	}
}
