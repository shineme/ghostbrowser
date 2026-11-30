//go:build windows

package main

import (
	"regexp"
	"strings"

	"golang.org/x/sys/windows/registry"
)

var fontKind = regexp.MustCompile(`\s*\((TrueType|OpenType|All res|VGA res|8514/a res|Type 1)[^)]*\)\s*$`)

func readHostFonts() []string {
	var out []string
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		k, err := registry.OpenKey(root, `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Fonts`, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		names, _ := k.ReadValueNames(-1)
		k.Close()
		for _, n := range names {
			n = fontKind.ReplaceAllString(n, "")
			for _, f := range strings.Split(n, " & ") {
				out = append(out, f)
			}
		}
	}
	return out
}
