package ui

import (
	"bytes"
	"testing"

	"github.com/zatxm/fego/v26"
)

func TestPreeditIsTransient(t *testing.T) {
	input := TextInput("原文").Width(260)
	host := NewTester(Column(input).Padding(16), 360, 120)
	defer host.Close()
	host.Key("Tab", false, false)
	before := host.Snapshot().Pix
	host.Send(fego.Event{Kind: fego.TextPreedit, Text: "拼音", Start: 3})
	if input.Text() != "原文" || bytes.Equal(before, host.Snapshot().Pix) {
		t.Fatal("IME preedit must show without changing the field value")
	}
	host.Send(fego.Event{Kind: fego.TextPreedit})
	if !bytes.Equal(before, host.Snapshot().Pix) {
		t.Fatal("cancelled IME preedit left pixels behind")
	}
}
