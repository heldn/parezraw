package media

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

// noisyJPEG makes a w×h JPEG with enough detail that quality matters for size.
func noisyJPEG(t *testing.T, w, h, quality int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 7 % 256), uint8(y * 13 % 256), uint8((x ^ y) % 256), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSaveFromUploadScalesToMaxWidth(t *testing.T) {
	ps := NewPosterStore(t.TempDir())
	if _, err := ps.SaveFromUpload(5, bytes.NewReader(noisyJPEG(t, 1200, 1800, 95))); err != nil {
		t.Fatal(err)
	}
	cfg := decodeConfig(t, filepath.Join(ps.dataDir, "posters", "5.jpg"))
	if cfg.Width != maxPosterWidth || cfg.Height != maxPosterWidth*3/2 {
		t.Fatalf("want %dx%d (aspect kept), got %dx%d", maxPosterWidth, maxPosterWidth*3/2, cfg.Width, cfg.Height)
	}

	// Small images are never upscaled.
	if _, err := ps.SaveFromUpload(6, bytes.NewReader(noisyJPEG(t, 300, 450, 90))); err != nil {
		t.Fatal(err)
	}
	if cfg := decodeConfig(t, filepath.Join(ps.dataDir, "posters", "6.jpg")); cfg.Width != 300 {
		t.Fatalf("small poster must keep its width, got %d", cfg.Width)
	}
}

func TestShrinkExistingOnceAndSafely(t *testing.T) {
	dir := t.TempDir()
	posters := filepath.Join(dir, "posters")
	if err := os.MkdirAll(posters, 0o755); err != nil {
		t.Fatal(err)
	}
	big := noisyJPEG(t, 1000, 1500, 95)
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(posters, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("1.jpg", big)
	write("2.jpg", []byte("not an image"))
	write("notes.txt", big)
	write("abc.jpg", big)

	ps := NewPosterStore(dir)
	n, saved, err := ps.ShrinkExisting(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || saved <= 0 {
		t.Fatalf("want 1 poster shrunk with savings, got n=%d saved=%d", n, saved)
	}
	if cfg := decodeConfig(t, filepath.Join(posters, "1.jpg")); cfg.Width != maxPosterWidth {
		t.Fatalf("1.jpg width %d", cfg.Width)
	}
	if orig, err := os.ReadFile(filepath.Join(posters, ".originals", "1.jpg")); err != nil || !bytes.Equal(orig, big) {
		t.Fatalf("original must be backed up byte-for-byte before overwrite (err=%v)", err)
	}
	for _, name := range []string{"2.jpg", "notes.txt", "abc.jpg"} {
		b, _ := os.ReadFile(filepath.Join(posters, name))
		if name == "2.jpg" && string(b) != "not an image" || name != "2.jpg" && !bytes.Equal(b, big) {
			t.Fatalf("%s must be left untouched", name)
		}
	}
	if _, err := os.Stat(filepath.Join(posters, shrinkMarker)); err != nil {
		t.Fatal("marker must be written after the pass")
	}

	// Second run is a no-op thanks to the marker.
	write("3.jpg", big)
	n, _, err = ps.ShrinkExisting(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("second run must skip (n=%d err=%v)", n, err)
	}
}

func decodeConfig(t *testing.T, path string) image.Config {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
