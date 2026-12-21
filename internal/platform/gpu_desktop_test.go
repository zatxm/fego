//go:build ((linux && !android) || windows || (darwin && !ios)) && (amd64 || arm64)

package platform

import (
	"image"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

func TestGLPresenterLazyVertexArray(t *testing.T) {
	var generated, bound int
	success := func(_ uint32, _ uint32, status *int32) { *status = 1 }
	g := glAPI{
		blitFramebuffer:  1,
		getInteger:       func(uint32, *int32) {},
		getError:         func() uint32 { return 0 },
		genTextures:      func(int32, *uint32) {},
		bindTexture:      func(uint32, uint32) {},
		textureParameter: func(uint32, uint32, int32) {},
		genVertexArrays: func(n int32, vao *uint32) {
			generated += int(n)
			*vao = 42
		},
		bindVertexArray: func(vao uint32) {
			if vao != 42 {
				t.Fatalf("bound VAO %d", vao)
			}
			bound++
		},
		createShader:    func(uint32) uint32 { return 1 },
		shaderSource:    func(uint32, int32, **byte, *int32) {},
		compileShader:   func(uint32) {},
		getShader:       success,
		deleteShader:    func(uint32) {},
		createProgram:   func() uint32 { return 2 },
		attachShader:    func(uint32, uint32) {},
		linkProgram:     func(uint32) {},
		getProgram:      success,
		useProgram:      func(uint32) {},
		deleteProgram:   func(uint32) {},
		uniformLocation: func(uint32, string) int32 { return 0 },
		uniform1i:       func(int32, int32) {},
	}
	p := glPresenter{gl: g}
	if err := p.init(); err != nil {
		t.Fatal(err)
	}
	if err := p.shader(FrameFragmentDefault); err != nil || generated != 0 || bound != 0 || p.vao != 0 || p.program != 0 {
		t.Fatalf("blit path allocated GL objects: generated=%d bound=%d err=%v", generated, bound, err)
	}
	for _, src := range []string{FrameFragmentDefault + "\n", "", FrameFragmentDefault + "\n"} {
		if err := p.shader(src); err != nil || generated != 1 || bound != 1 || p.vao != 42 || (p.program != 0) != (src != "") {
			t.Fatalf("shader switch: generated=%d bound=%d program=%d err=%v", generated, bound, p.program, err)
		}
	}
	p = glPresenter{gl: g}
	p.gl.blitFramebuffer = 0
	if err := p.init(); err != nil || generated != 2 || bound != 2 || p.program == 0 {
		t.Fatalf("fallback: generated=%d bound=%d program=%d err=%v", generated, bound, p.program, err)
	}
}

type testGLContext struct {
	glContext
	current          bool
	makeCalls, swaps int
	rects            []int32
	calls            [][3]uint32
}

func (c *testGLContext) MakeCurrent() bool {
	c.makeCalls++
	return c.current
}

func (c *testGLContext) Swap() bool {
	c.swaps++
	return true
}

func (c *testGLContext) SwapDamage(rects []int32) bool {
	c.rects = slices.Clone(rects)
	return true
}

func testScratchPresenter(t *testing.T) (*glPresenter, *testGLContext) {
	c := &testGLContext{current: true}
	p := glPresenter{
		ctx: c, texture: 5, scratch: 6, scratchSize: image.Pt(50, 60), scratchUsed: time.Now(),
		framebuffers: [2]uint32{7, 8}, readBuffer: 7,
	}
	p.gl.bindFramebuffer = purego.NewCallback(func(target, fbo uint32) uintptr {
		c.calls = append(c.calls, [3]uint32{target, fbo})
		return 0
	})
	p.gl.framebufferTexture = func(target, attachment, kind, tex uint32, level int32) {
		if kind != 0x0de1 || level != 0 {
			t.Errorf("attachment type=%#x level=%d", kind, level)
		}
		c.calls = append(c.calls, [3]uint32{target, attachment, tex})
	}
	p.gl.bindTexture = func(target, tex uint32) {
		c.calls = append(c.calls, [3]uint32{target, tex})
	}
	p.gl.textureImage = func(target uint32, _ int32, _ int32, width, height, _ int32, _, _ uint32, _ unsafe.Pointer) {
		c.calls = append(c.calls, [3]uint32{target, uint32(width), uint32(height)})
	}
	return &p, c
}

func TestGLPresenterReleaseScratch(t *testing.T) {
	p, c := testScratchPresenter(t)
	p.releaseScratch()
	p.releaseScratch()
	calls := c.calls
	want := [][3]uint32{
		{0x8ca9, 8}, {0x8ca9, 0x8ce0, 0}, {0x8ca9, 0},
		{0x0de1, 6}, {0x0de1, 0, 0}, {0x0de1, 5},
	}
	if !slices.Equal(calls, want) || p.readBuffer != 7 || !p.scratchUsed.IsZero() || p.scratchSize != (image.Point{}) {
		t.Fatalf("release calls=%#v read=%d size=%v used=%v", calls, p.readBuffer, p.scratchSize, p.scratchUsed)
	}
}

func TestGPUStateReleaseScratch(t *testing.T) {
	var s gpuState
	s.releaseScratch()
	p, c := testScratchPresenter(t)
	s.renderer = p
	s.trimScratch(p.scratchUsed)
	if c.makeCalls != 0 {
		t.Fatal("idle trim ran before its deadline")
	}
	c.current = false
	s.releaseScratch()
	if c.makeCalls != 1 || len(c.calls) != 0 || p.scratchSize != image.Pt(50, 60) || s.scratchDeadline().IsZero() {
		t.Fatal("failed MakeCurrent must preserve scratch for a later retry")
	}
	c.current = true
	s.releaseScratch()
	s.releaseScratch()
	if c.makeCalls != 2 || len(c.calls) != 6 || p.scratchSize != (image.Point{}) || !p.scratchUsed.IsZero() || s.renderer != p {
		t.Fatalf("immediate release: MakeCurrent=%d calls=%v size=%v used=%v", c.makeCalls, c.calls, p.scratchSize, p.scratchUsed)
	}
}

func TestGLPresenterSwapTrimsDamage(t *testing.T) {
	for _, full := range []bool{false, true} {
		for _, capacity := range []int{64, 65} {
			c := &testGLContext{}
			p := glPresenter{ctx: c, size: image.Pt(100, 100), fullDamage: full,
				damage: make([]image.Rectangle, capacity), swapRects: make([]int32, 4, capacity)}
			for i := range p.damage {
				p.damage[i] = image.Rect(i, 2, i+1, 5)
			}
			if !p.swap() || p.fullDamage || len(p.damage) != 0 || len(p.swapRects) != 0 {
				t.Fatal("swap did not reset the frame")
			}
			wantCap := 64
			if capacity > 64 {
				wantCap = 0
			}
			if cap(p.damage) != wantCap || cap(p.swapRects) != wantCap {
				t.Fatalf("full=%v capacity=%d: retained %d, %d", full, capacity, cap(p.damage), cap(p.swapRects))
			}
			if full {
				if c.swaps != 1 || c.rects != nil {
					t.Fatal("full frame was not swapped normally")
				}
			} else if c.swaps != 0 || !slices.Equal(c.rects, []int32{0, 95, int32(capacity), 3}) {
				t.Fatalf("lost damage during swap: %v", c.rects)
			}
		}
	}
}
