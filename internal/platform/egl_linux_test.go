//go:build linux && !android && (amd64 || arm64)

package platform

import "testing"

func TestSelectEGLConfig(t *testing.T) {
	configs := map[uintptr]struct{ visual, depth, stencil, samples int32 }{
		1: {7, 0, 0, 4},
		2: {7, 24, 8, 0},
		3: {8, 0, 0, 0},
		4: {7, 24, 0, 0},
		5: {7, 16, 8, 0},
		6: {7, 0, 0, 0},
		7: {7, -1, 0, 0},
		8: {7, 0, -1, 0},
		9: {7, 0, 0, -1},
	}
	attr := func(id uintptr, name int32) (int32, bool) {
		c, ok := configs[id]
		switch name {
		case eglNativeVisualID:
			return c.visual, ok
		case eglDepthSize:
			return c.depth, c.depth >= 0
		case eglStencilSize:
			return c.stencil, c.stencil >= 0
		case eglSamples:
			return c.samples, c.samples >= 0
		default:
			t.Fatalf("unexpected config attribute %#x", name)
			return 0, false
		}
	}
	visual := uintptr(7)
	for _, tc := range []struct {
		name    string
		configs []uintptr
		visual  *uintptr
		want    uintptr
	}{
		{"Wayland", []uintptr{1, 2, 3, 6}, nil, 3},
		{"X11", []uintptr{1, 2, 3, 6}, &visual, 6},
		{"no matching visual", []uintptr{3, 10}, &visual, 0},
		{"avoid MSAA", []uintptr{1, 2}, nil, 2},
		{"lowest combined size and first tie", []uintptr{2, 4, 5}, &visual, 4},
		{"unknown sizes", []uintptr{3, 7, 8, 9}, &visual, 7},
		{"known sizes preferred", []uintptr{7, 8, 9, 2}, nil, 2},
		{"empty", nil, nil, 0},
	} {
		if got := selectEGLConfig(tc.configs, tc.visual, attr); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}
