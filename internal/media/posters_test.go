package media

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Valid 1bpp lossless WebP fixture (gopher-doc.1bpp.lossless.webp from golang.org/x/image testdata).
const testWebPBase64 = "UklGRrIBAABXRUJQVlA4TKUBAAAvSsAYAA8w//M///MfeJAkbXvaSG7m8Q3GfYSBJekwQztm/IcZlgwnmWImn2BK7aFmBtnVir6q//8VOkFE/xm4baTIu8c48ArEo6+B3zFKYln3pqClSCKX0begFTAXFOLXHSyF8cCNcZEG4OywuA4KVVfJCiArU7GAgJI8+lJP/OKMT/fBAjevg1cYB7YVkFuWga2lyPi5I0HFy5YTpWIHg0RZpkniRVW9odHAKOwosWuOGdxIyn2OvaCDvhg/we6TwadPBPbqBV58MsLmMJ8yZnOWk8SRz4N+QoyPL+MnamzMvcE1rHNEr91F9GKZPVUcS9w7PhhH36suB9qPeYb/oLk6cuTiJ0wOK3m5h1cKjW6EVZCYMK7dxcKCBdgP9HkKr9gkAO2P8GKZGWVdIAatQa+1IDpt6qyorVwdy01xdW8Jkfk6xjEXmVQQ+HQdFr6OKhIN34dXWq0+0qr6EJSCeeVLH9+gvGTLyqM65PQ44ihzlTXxQKjKbAvshXgir7Lil9w4L2bvMycmjQcqXaMCO6BlY28i+FOLzbfI1vEqxAhotocAAA=="

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 25, G: 120, B: 85, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 90, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeTestWebP(t *testing.T) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(testWebPBase64)
	if err != nil {
		t.Fatalf("decode webp fixture: %v", err)
	}
	return raw
}

func newTLSRedirectClient(ts *httptest.Server) *http.Client {
	targetAddr := ts.Listener.Addr().String()
	baseTransport := ts.Client().Transport.(*http.Transport).Clone()
	if baseTransport.TLSClientConfig == nil {
		baseTransport.TLSClientConfig = &tls.Config{}
	}
	baseTransport.TLSClientConfig.InsecureSkipVerify = true
	baseTransport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, targetAddr)
	}
	return &http.Client{Transport: baseTransport}
}

func assertValidSavedJPEG(t *testing.T, dataDir string, gotPath string, wantPath string) {
	t.Helper()
	if gotPath != wantPath {
		t.Fatalf("poster path: got %q, want %q", gotPath, wantPath)
	}
	rel := strings.TrimPrefix(gotPath, "/")
	diskPath := filepath.Join(dataDir, filepath.FromSlash(rel))
	f, err := os.Open(diskPath)
	if err != nil {
		t.Fatalf("open saved poster %s: %v", diskPath, err)
	}
	defer f.Close()

	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatalf("saved poster %s is not a valid JPEG: %v", diskPath, err)
	}
	if img.Bounds().Dx() <= 0 || img.Bounds().Dy() <= 0 {
		t.Fatalf("decoded JPEG has invalid bounds: %v", img.Bounds())
	}

	entries, err := os.ReadDir(filepath.Join(dataDir, "posters"))
	if err != nil {
		t.Fatalf("read posters dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".poster-") || strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("unexpected leftover temp file %q in posters dir", entry.Name())
		}
	}
}

func TestPosterStoreSaveFromURL_RejectsDisallowedAndSSRF(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store := NewPosterStore(dataDir)

	rejectedHosts := []struct {
		name string
		url  string
	}{
		{"loopback_http", "http://127.0.0.1/x.jpg"},
		{"metadata_ip_https", "https://169.254.169.254/latest"},
		{"non_allowlisted_host", "https://evil.com/x.jpg"},
		{"allowlisted_host_http", "http://s4.anilist.co/x.jpg"},
		{"file_scheme", "file:///etc/passwd"},
		{"ftp_scheme", "ftp://s4.anilist.co/x.jpg"},
		{"suffix_attack", "https://s4.anilist.co.evil.com/x.jpg"},
		{"subdomain_attack", "https://sub.s4.anilist.co/x.jpg"},
		{"non_443_port", "https://s4.anilist.co:8443/x.jpg"},
		{"userinfo_trick", "https://s4.anilist.co@evil.com/x.jpg"},
		{"empty_url", ""},
	}

	for _, tc := range rejectedHosts {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.SaveFromURL(ctx, 42, tc.url)
			if !errors.Is(err, ErrDisallowedHost) {
				t.Fatalf("SaveFromURL(%q): got err=%v, want ErrDisallowedHost", tc.url, err)
			}
		})
	}

	t.Run("invalid_work_id", func(t *testing.T) {
		for _, id := range []int64{0, -1} {
			if _, err := store.SaveFromURL(ctx, id, "https://s4.anilist.co/x.jpg"); err == nil {
				t.Fatalf("expected error for workID=%d", id)
			}
		}
	})
}

func TestPosterStoreSaveFromURL_RedirectsPayloadsAndPrivateDial(t *testing.T) {
	ctx := context.Background()
	pngBytes := makeTestPNG(t, 4, 4)

	var secretHits atomic.Int32
	secretSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secretHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pngBytes)
	}))
	defer secretSrv.Close()

	var allowlistedHits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowlistedHits.Add(1)
		switch r.URL.Path {
		case "/redirect-loopback":
			http.Redirect(w, r, secretSrv.URL+"/secret.jpg", http.StatusFound)
		case "/redirect-evil":
			http.Redirect(w, r, "https://evil.com/x.jpg", http.StatusFound)
		case "/redirect-allowlisted":
			http.Redirect(w, r, "https://image.tmdb.org/t/p/w500/final.png", http.StatusFound)
		case "/t/p/w500/final.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`))
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>not an image</body></html>`))
		case "/too-large":
			w.Header().Set("Content-Type", "image/png")
			oversized := bytes.Repeat([]byte("A"), (5<<20)+16)
			_, _ = w.Write(oversized)
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	t.Run("private_ip_blocked_even_for_allowlisted_host", func(t *testing.T) {
		beforeHits := allowlistedHits.Load()
		dataDir := t.TempDir()
		store := NewPosterStore(dataDir, WithHTTPClient(newTLSRedirectClient(upstream)))
		_, err := store.SaveFromURL(ctx, 10, "https://s4.anilist.co/ok.png")
		if !errors.Is(err, ErrPrivateIP) {
			t.Fatalf("got err=%v, want ErrPrivateIP", err)
		}
		if allowlistedHits.Load() != beforeHits {
			t.Fatalf("expected HTTP request not to reach private IP server")
		}
	})

	t.Run("redirect_from_allowlisted_to_loopback_rejected", func(t *testing.T) {
		dataDir := t.TempDir()
		store := NewPosterStore(dataDir,
			WithHTTPClient(newTLSRedirectClient(upstream)),
			WithAllowPrivateForTests(),
		)
		_, err := store.SaveFromURL(ctx, 11, "https://s4.anilist.co/redirect-loopback")
		if !errors.Is(err, ErrDisallowedHost) {
			t.Fatalf("got err=%v, want ErrDisallowedHost", err)
		}
		if secretHits.Load() != 0 {
			t.Fatalf("loopback redirect target must never be requested, hits=%d", secretHits.Load())
		}
	})

	t.Run("redirect_from_allowlisted_to_evil_rejected", func(t *testing.T) {
		dataDir := t.TempDir()
		store := NewPosterStore(dataDir,
			WithHTTPClient(newTLSRedirectClient(upstream)),
			WithAllowPrivateForTests(),
		)
		_, err := store.SaveFromURL(ctx, 12, "https://s4.anilist.co/redirect-evil")
		if !errors.Is(err, ErrDisallowedHost) {
			t.Fatalf("got err=%v, want ErrDisallowedHost", err)
		}
	})

	t.Run("rejects_svg_and_html", func(t *testing.T) {
		dataDir := t.TempDir()
		store := NewPosterStore(dataDir,
			WithHTTPClient(newTLSRedirectClient(upstream)),
			WithAllowPrivateForTests(),
		)
		for _, path := range []string{"/svg", "/html"} {
			_, err := store.SaveFromURL(ctx, 13, "https://s4.anilist.co"+path)
			if !errors.Is(err, ErrInvalidImage) {
				t.Fatalf("path %s: got err=%v, want ErrInvalidImage", path, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dataDir, "posters", "13.jpg")); !os.IsNotExist(err) {
			t.Fatalf("expected no poster file saved for invalid payload")
		}
	})

	t.Run("rejects_over_5mb", func(t *testing.T) {
		dataDir := t.TempDir()
		store := NewPosterStore(dataDir,
			WithHTTPClient(newTLSRedirectClient(upstream)),
			WithAllowPrivateForTests(),
		)
		_, err := store.SaveFromURL(ctx, 14, "https://s4.anilist.co/too-large")
		if !errors.Is(err, ErrImageTooLarge) {
			t.Fatalf("got err=%v, want ErrImageTooLarge", err)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "posters", "14.jpg")); !os.IsNotExist(err) {
			t.Fatalf("expected no poster file saved for oversized payload")
		}
	})

	t.Run("saves_valid_png_and_allowlisted_redirect_as_jpg", func(t *testing.T) {
		dataDir := t.TempDir()
		store := NewPosterStore(dataDir,
			WithHTTPClient(newTLSRedirectClient(upstream)),
			WithAllowPrivateForTests(),
		)
		got, err := store.SaveFromURL(ctx, 42, "https://s4.anilist.co/ok.png")
		if err != nil {
			t.Fatalf("SaveFromURL ok.png failed: %v", err)
		}
		assertValidSavedJPEG(t, dataDir, got, "/posters/42.jpg")

		got2, err := store.SaveFromURL(ctx, 43, "https://s4.anilist.co/redirect-allowlisted")
		if err != nil {
			t.Fatalf("SaveFromURL allowlisted redirect failed: %v", err)
		}
		assertValidSavedJPEG(t, dataDir, got2, "/posters/43.jpg")
	})
}

func TestPosterStoreSaveFromUpload(t *testing.T) {
	dataDir := t.TempDir()
	store := NewPosterStore(dataDir)

	t.Run("png_to_jpg", func(t *testing.T) {
		got, err := store.SaveFromUpload(101, bytes.NewReader(makeTestPNG(t, 8, 8)))
		if err != nil {
			t.Fatalf("SaveFromUpload PNG failed: %v", err)
		}
		assertValidSavedJPEG(t, dataDir, got, "/posters/101.jpg")
	})

	t.Run("jpeg_to_jpg", func(t *testing.T) {
		got, err := store.SaveFromUpload(102, bytes.NewReader(makeTestJPEG(t, 8, 8)))
		if err != nil {
			t.Fatalf("SaveFromUpload JPEG failed: %v", err)
		}
		assertValidSavedJPEG(t, dataDir, got, "/posters/102.jpg")
	})

	t.Run("webp_to_jpg", func(t *testing.T) {
		got, err := store.SaveFromUpload(103, bytes.NewReader(makeTestWebP(t)))
		if err != nil {
			t.Fatalf("SaveFromUpload WebP failed: %v", err)
		}
		assertValidSavedJPEG(t, dataDir, got, "/posters/103.jpg")
	})

	t.Run("transparent_png_flattens_to_white", func(t *testing.T) {
		img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("encode transparent png: %v", err)
		}
		got, err := store.SaveFromUpload(106, bytes.NewReader(buf.Bytes()))
		if err != nil {
			t.Fatalf("SaveFromUpload transparent PNG failed: %v", err)
		}
		assertValidSavedJPEG(t, dataDir, got, "/posters/106.jpg")

		f, err := os.Open(filepath.Join(dataDir, "posters", "106.jpg"))
		if err != nil {
			t.Fatalf("open 106.jpg: %v", err)
		}
		defer f.Close()
		decoded, err := jpeg.Decode(f)
		if err != nil {
			t.Fatalf("decode 106.jpg: %v", err)
		}
		r, g, b, _ := decoded.At(0, 0).RGBA()
		if r>>8 < 245 || g>>8 < 245 || b>>8 < 245 {
			t.Fatalf("expected transparent pixel flattened to white, got RGB(%d,%d,%d)", r>>8, g>>8, b>>8)
		}
	})

	t.Run("rejects_invalid_bytes", func(t *testing.T) {
		for _, payload := range [][]byte{
			[]byte(""),
			[]byte("<svg></svg>"),
			[]byte("<html><body>hello</body></html>"),
			[]byte("not-an-image-at-all"),
		} {
			_, err := store.SaveFromUpload(104, bytes.NewReader(payload))
			if !errors.Is(err, ErrInvalidImage) {
				t.Fatalf("payload %q: got err=%v, want ErrInvalidImage", string(payload), err)
			}
		}
	})

	t.Run("rejects_over_5mb", func(t *testing.T) {
		oversized := bytes.Repeat([]byte("X"), (5<<20)+1)
		_, err := store.SaveFromUpload(105, bytes.NewReader(oversized))
		if !errors.Is(err, ErrImageTooLarge) {
			t.Fatalf("got err=%v, want ErrImageTooLarge", err)
		}
	})

	t.Run("rejects_non_positive_work_id", func(t *testing.T) {
		if _, err := store.SaveFromUpload(0, bytes.NewReader(makeTestPNG(t, 2, 2))); err == nil {
			t.Fatal("expected error for workID=0")
		}
		if _, err := store.SaveFromUpload(-7, bytes.NewReader(makeTestPNG(t, 2, 2))); err == nil {
			t.Fatal("expected error for workID=-7")
		}
	})
}

func TestIsBlockedIPAndDialControl(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"127.255.255.254",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"172.31.255.254",
		"192.168.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"0.0.0.0",
		"::",
		"fc00::1",
		"fd12:3456:789a::1",
		"fe80::1",
		"224.0.0.1",
		"ff02::1",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:10.0.0.8",
	}
	for _, raw := range blocked {
		addr := netip.MustParseAddr(raw)
		if !isBlockedAddr(addr) {
			t.Fatalf("expected IP %s to be blocked", raw)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"151.101.1.69",
		"2606:4700:4700::1111",
	}
	for _, raw := range allowed {
		addr := netip.MustParseAddr(raw)
		if isBlockedAddr(addr) {
			t.Fatalf("expected public IP %s to be allowed", raw)
		}
	}

	// Verify net.Dialer.Control blocks a real loopback socket before connecting.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	defer ln.Close()

	d := &net.Dialer{Control: rejectPrivateDialControl}
	conn, err := d.Dial("tcp", ln.Addr().String())
	if conn != nil {
		_ = conn.Close()
	}
	if !errors.Is(err, ErrPrivateIP) {
		t.Fatalf("dial loopback with Control: got err=%v, want ErrPrivateIP", err)
	}
}

func TestPosterStoreReusesSharedClientAndTransport(t *testing.T) {
	store := NewPosterStore(t.TempDir())
	c1 := store.effectiveClient()
	c2 := store.effectiveClient()
	if c1 == nil || c1.Transport == nil {
		t.Fatal("expected non-nil default client and transport")
	}
	if c1 != c2 {
		t.Fatal("expected effectiveClient to reuse the same *http.Client instance across calls")
	}
	if c1.Transport != c2.Transport {
		t.Fatal("expected effectiveClient to reuse the same *http.Transport instance across calls")
	}

	// Verify HTTP keep-alive connection reuse across sequential SaveFromURL calls.
	pngBytes := makeTestPNG(t, 4, 4)
	var newConns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	ctx := context.Background()
	reuseStore := NewPosterStore(t.TempDir(),
		WithHTTPClient(newTLSRedirectClient(srv)),
		WithAllowPrivateForTests(),
	)
	if _, err := reuseStore.SaveFromURL(ctx, 201, "https://s4.anilist.co/p1.png"); err != nil {
		t.Fatalf("first SaveFromURL failed: %v", err)
	}
	if _, err := reuseStore.SaveFromURL(ctx, 202, "https://s4.anilist.co/p2.png"); err != nil {
		t.Fatalf("second SaveFromURL failed: %v", err)
	}
	if newConns.Load() != 1 {
		t.Fatalf("expected 1 reused TCP/TLS connection across 2 requests, got %d new connections", newConns.Load())
	}
}
