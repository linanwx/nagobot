package provider

import (
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func writePNG(t *testing.T, path string, seed int) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 200, 200))
	for y := range 200 {
		for x := range 200 {
			img.Set(x, y, color.NRGBA{uint8(x + seed), uint8(y), uint8(x * y / 200), 255})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestCompactPNG(t *testing.T) {
	if _, err := exec.LookPath("pngquant"); err != nil {
		t.Skip("pngquant not installed")
	}
	t.Setenv("HOME", t.TempDir())
	src := filepath.Join(t.TempDir(), "image.png")
	writePNG(t, src, 0)
	before, _ := os.ReadFile(src)

	first := compactPNG(src)
	if first == src {
		t.Fatal("png was not converted")
	}
	f, err := os.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := img.(*image.Paletted); !ok || len(p.Palette) > 256 || img.Bounds().Dx() != 200 {
		t.Fatalf("not a 256-color image of the same size: %T %v", img, img.Bounds())
	}

	// The encoded request bytes are the converted ones, and the original stays.
	b64, err := ReadFileAsBase64(src)
	want, _ := os.ReadFile(first)
	if err != nil || b64 != base64.StdEncoding.EncodeToString(want) {
		t.Fatalf("request does not carry the converted image (err=%v)", err)
	}
	if after, _ := os.ReadFile(src); string(after) != string(before) {
		t.Fatal("original file changed")
	}

	// Cached: a second call converts nothing.
	t.Run("cached", func(t *testing.T) {
		info, _ := os.Stat(first)
		if compactPNG(src) != first {
			t.Fatal("cache path changed")
		}
		if again, _ := os.Stat(first); !again.ModTime().Equal(info.ModTime()) {
			t.Fatal("image converted again")
		}
	})

	// A rewritten file is converted again.
	writePNG(t, src, 7)
	if err := os.Chtimes(src, time.Now(), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if compactPNG(src) == first {
		t.Fatal("stale copy served for a changed file")
	}
}

func TestCompactPNGFallsBackToTheOriginal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	jpg := filepath.Join(dir, "photo.jpg")
	broken := filepath.Join(dir, "broken.png")
	good := filepath.Join(dir, "good.png")
	os.WriteFile(jpg, []byte("\xff\xd8\xff not a png"), 0o644)
	os.WriteFile(broken, []byte("\x89PNG\r\n\x1a\nbroken"), 0o644)
	writePNG(t, good, 0)
	for _, path := range []string{jpg, broken} {
		if got := compactPNG(path); got != path {
			t.Errorf("compactPNG(%s) = %s, want the original", filepath.Base(path), got)
		}
	}
	t.Setenv("PATH", "")
	if got := compactPNG(good); got != good {
		t.Errorf("without pngquant: got %s, want the original", got)
	}
}
