// Scan a QR code without logging, opening or displaying the payload.
package main

import (
	"context"
	"errors"
	"log"
	"runtime"
	"time"

	"github.com/zatxm/fego/v26"
	"github.com/zatxm/fego/v26/qr"
	"github.com/zatxm/fego/v26/ui"
)

func main() {
	var doc *ui.Document
	status := ui.WrappedText("Ready")
	done := func(text string, err error) {
		switch {
		case errors.Is(err, context.Canceled):
			status.SetText("Canceled")
		case err != nil:
			status.SetText(err.Error())
		default:
			status.SetText("QR code read")
		}
	}
	camera := ui.PrimaryButton("Scan with camera", func() {
		qr.ShowCamera(context.Background(), doc, qr.Options{}, done)
	})
	screen := ui.Button("Scan screen", nil)
	screen.OnClick(func() {
		screen.Disabled(true)
		post := doc.Dispatcher()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			text, err := qr.ScanScreen(ctx)
			post(func() { screen.Disabled(false); done(text, err) })
		}()
	})
	screen.Hidden(runtime.GOOS == "ios" || runtime.GOOS == "android" || runtime.GOOS == "js")
	doc = ui.View(ui.Column(camera, screen, status).Center().Padding(24))
	if err := fego.Run(fego.WindowOptions{Title: "QR scanner", Width: 420, Height: 510, Content: doc}); err != nil {
		log.Fatal(err)
	}
}
