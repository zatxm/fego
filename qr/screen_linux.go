//go:build linux && !android && (amd64 || arm64)

package qr

import (
	"context"
	"net/url"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
	"github.com/zatxm/fego/v26/internal/platform"
)

// ScanScreen reads a single code from the X11 desktop or a user-approved
// portal screenshot on Wayland. Call only in response to an explicit action.
func ScanScreen(ctx context.Context) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("XDG_SESSION_TYPE") == "wayland" {
		return portalScreen(ctx)
	}
	if os.Getenv("DISPLAY") == "" {
		return "", ErrUnsupported
	}
	img, err := platform.X11Screen()
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return DecodeImage(img)
}

func portalScreen(ctx context.Context) (string, error) {
	const name = "org.freedesktop.portal.Desktop"
	const request = "org.freedesktop.portal.Request"
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		return "", err
	}
	defer bus.Close()
	signals := make(chan *dbus.Signal, 4)
	bus.Signal(signals)
	defer bus.RemoveSignal(signals)
	if err = bus.AddMatchSignalContext(ctx, dbus.WithMatchSender(name), dbus.WithMatchInterface(request), dbus.WithMatchMember("Response")); err != nil {
		return "", err
	}
	obj := bus.Object(name, "/org/freedesktop/portal/desktop")
	options := map[string]dbus.Variant{"interactive": dbus.MakeVariant(true), "modal": dbus.MakeVariant(true)}
	var handle dbus.ObjectPath
	if err = obj.CallWithContext(ctx, "org.freedesktop.portal.Screenshot.Screenshot", 0, "", options).Store(&handle); err != nil {
		return "", err
	}
	for {
		select {
		case <-ctx.Done():
			bus.Object(name, handle).Call(request+".Close", dbus.FlagNoReplyExpected)
			return "", ctx.Err()
		case sig, ok := <-signals:
			if !ok {
				return "", ErrUnsupported
			}
			if sig.Path != handle || sig.Name != request+".Response" {
				continue
			}
			var status uint32
			var reply map[string]dbus.Variant
			if dbus.Store(sig.Body, &status, &reply) != nil {
				return "", ErrImage
			}
			if status == 1 {
				return "", context.Canceled
			}
			if status != 0 {
				return "", ErrPermission
			}
			raw, _ := reply["uri"].Value().(string)
			u, err := url.Parse(raw)
			if err != nil || u.Scheme != "file" || u.Host != "" || !strings.HasPrefix(u.Path, "/") {
				return "", ErrImage
			}
			// The portal owns this URI. It may point to a user-managed document.
			return DecodeFile(u.Path)
		}
	}
}
