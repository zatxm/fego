//go:build darwin && !ios

package qr

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
)

// ScanScreen asks the user to select a region with the system screenshot tool.
func ScanScreen(ctx context.Context) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	dir, err := os.MkdirTemp("", "fego-qr-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "selection.png")
	err = exec.CommandContext(ctx, "/usr/sbin/screencapture", "-i", "-x", "-t", "png", path).Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if _, e := os.Stat(path); os.IsNotExist(e) {
		return "", context.Canceled
	}
	if err != nil {
		return "", err
	}
	return DecodeFile(path)
}
