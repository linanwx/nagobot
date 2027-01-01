package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/logger"
)

// compactPNG returns the path of a 256-color copy of a PNG file, or path
// itself when the file is not a PNG or cannot be converted. The original file
// is never changed.
//
// Copies are cached on disk: every image in the history is sent again on every
// request, and the bytes must stay the same for prompt caching.
func compactPNG(path string) string {
	info, err := os.Stat(path)
	if err != nil || !isPNG(path) {
		return path
	}
	pngquant, err := exec.LookPath("pngquant")
	if err != nil {
		return path // optional tool; the Docker image ships it
	}
	dir, err := config.ConfigDir()
	if err != nil {
		return path
	}
	dir = filepath.Join(dir, "cache", "png256")
	key := sha256.Sum256(fmt.Appendf(nil, "%s|%d|%d", path, info.Size(), info.ModTime().UnixNano()))
	cached := filepath.Join(dir, hex.EncodeToString(key[:])+".png")
	if _, err := os.Stat(cached); err == nil {
		return cached
	}
	if err := quantizePNG(pngquant, path, dir, cached); err != nil {
		logger.Warn("png not compacted, sending the original", "path", path, "err", err)
		return path
	}
	return cached
}

func quantizePNG(pngquant, src, dir, dst string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	// Written aside and renamed, so a concurrent request never reads half a file.
	tmp, err := os.CreateTemp(dir, "tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, pngquant, "--strip", "256", "-")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, tmp, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pngquant: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

func isPNG(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [8]byte
	_, err = io.ReadFull(f, head[:])
	return err == nil && string(head[:]) == "\x89PNG\r\n\x1a\n"
}
