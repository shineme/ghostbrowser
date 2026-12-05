package nexcore

import (
	"strconv"
	"strings"
)

// ParseANGLEString parses one ANGLE renderer string.
func ParseANGLEString(s string) ANGLEInfo { return ParseANGLEInfo(s) }

// AngleReleaseYear guesses the hardware era from the driver version (0 = unknown).
func AngleReleaseYear(a ANGLEInfo) int {
	if a.DriverVer == "" {
		return 0
	}
	p := strings.Split(a.DriverVer, ".")
	major, err := strconv.Atoi(p[0])
	if err != nil {
		return 0
	}
	switch a.DriverFamily() {
	case "nvidia":
		switch {
		case major >= 550:
			return 2024
		case major >= 450:
			return 2021
		case major >= 30:
			return 2018
		}
	case "intel":
		switch {
		case major >= 31:
			return 2023
		case major >= 27:
			return 2019
		}
	case "amd":
		switch {
		case major >= 23:
			return 2023
		case major >= 20:
			return 2019
		}
	}
	return 0
}
