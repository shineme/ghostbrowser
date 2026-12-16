package main

import (
	"runtime"
	"strings"
)

// softGLLimits returns the WebGL limits of the GPU a fingerprint claims, for
// runs where Chrome renders WebGL in software (server mode on Linux:
// SwiftShader). Without them the renderer string says "NVIDIA ... Direct3D11"
// while MAX_TEXTURE_SIZE, the viewport limits and the extension list are
// SwiftShader's, which fingerprint checkers report as a WebGL exception.
// On a desktop with a real GPU the real values are the right ones: nil.
func softGLLimits(renderer string) (map[int]any, []string) {
	if !headless || runtime.GOOS == "windows" || renderer == "" {
		return nil, nil
	}
	if !strings.Contains(renderer, "Direct3D11") && !strings.Contains(renderer, "D3D11") {
		return nil, nil
	}
	// Chrome on Windows (ANGLE / D3D11, feature level 11_0+), any vendor.
	return map[int]any{
			0x0D33: 16384,               // MAX_TEXTURE_SIZE
			0x851C: 16384,               // MAX_CUBE_MAP_TEXTURE_SIZE
			0x84E8: 16384,               // MAX_RENDERBUFFER_SIZE
			0x0D3A: []int{32767, 32767}, // MAX_VIEWPORT_DIMS
			0x8DFB: 4096,                // MAX_VERTEX_UNIFORM_VECTORS
			0x8DFD: 1024,                // MAX_FRAGMENT_UNIFORM_VECTORS
			0x8DFC: 30,                  // MAX_VARYING_VECTORS
			0x8869: 16,                  // MAX_VERTEX_ATTRIBS
			0x8B4C: 16,                  // MAX_VERTEX_TEXTURE_IMAGE_UNITS
			0x8872: 16,                  // MAX_TEXTURE_IMAGE_UNITS
			0x8B4D: 32,                  // MAX_COMBINED_TEXTURE_IMAGE_UNITS
			0x846D: []float32{1, 1024},  // ALIASED_POINT_SIZE_RANGE
			0x846E: []float32{1, 1},     // ALIASED_LINE_WIDTH_RANGE
			0x8073: 2048,                // MAX_3D_TEXTURE_SIZE (webgl2)
			0x88FF: 2048,                // MAX_ARRAY_TEXTURE_LAYERS
			0x8824: 8,                   // MAX_DRAW_BUFFERS
			0x8CDF: 8,                   // MAX_COLOR_ATTACHMENTS
		}, []string{
			// ASTC / ETC are not exposed by Chrome on Windows (D3D11)
			"WEBGL_compressed_texture_astc", "WEBGL_compressed_texture_etc", "WEBGL_compressed_texture_etc1",
		}
}
