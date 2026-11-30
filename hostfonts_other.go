//go:build !windows

package main

import (
	"os/exec"
	"strings"
)

func readHostFonts() []string {
	b, err := exec.Command("fc-list", ":", "family").Output()
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		for _, f := range strings.Split(l, ",") {
			out = append(out, strings.ReplaceAll(f, `\-`, "-"))
		}
	}
	return out
}
