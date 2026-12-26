//go:build ios || android || (linux && !amd64 && !arm64) || js || (!linux && !windows && !darwin)

package qr

import "context"

// ScanScreen is only available on desktop systems.
func ScanScreen(context.Context) (string, error) { return "", ErrUnsupported }
