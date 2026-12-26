//go:build js || (linux && !android && !amd64 && !arm64) || (!android && !ios && !linux && !windows && !darwin)

package qr

func capture(s *stream, index int) error { return ErrUnsupported }
