package text

import (
	"sync"

	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/sfnt"
)

var monoRegular = sync.OnceValue(func() *source {
	f, err := sfnt.Parse(gomono.TTF)
	if err != nil {
		panic(err) // Compiled into the executable.
	}
	return &source{font: f, name: "Go Mono"}
})

var monoBold = sync.OnceValue(func() *source {
	f, err := sfnt.Parse(gomonobold.TTF)
	if err != nil {
		panic(err) // Compiled into the executable.
	}
	return &source{font: f, name: "Go Mono"}
})

func monoFont(weight int) *source {
	if weight == 1 {
		return monoBold()
	}
	return monoRegular()
}

// NewMonospace uses Go Mono with the same CJK and symbol fallback as New.
// Each weight is parsed lazily on first use.
func NewMonospace() *System {
	s := New()
	s.mono = true
	return s
}

func NewMonospaceWith(regular, bold *sfnt.Font) *System {
	if bold == nil {
		bold = regular
	}
	s := New()
	s.regular = [2]*source{{font: regular}, {font: bold}}
	return s
}
