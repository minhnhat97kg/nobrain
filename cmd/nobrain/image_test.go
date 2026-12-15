package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderImageAndMarkdownLookup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	img.Set(1, 1, color.RGBA{0, 255, 0, 255})
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()

	out, err := renderImage(path, 20, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "▀") || !strings.Contains(out, "\x1b[38;2;") {
		t.Fatalf("unexpected render: %q", out)
	}
	if rows := strings.Count(out, "\n") + 1; rows > 10 {
		t.Fatalf("too many rows: %d", rows)
	}
	md := "look ![sample](sample.png)"
	imgs := localImages(md, dir)
	if len(imgs) != 1 || imgs[0] != path {
		t.Fatalf("localImages = %v", imgs)
	}
}
