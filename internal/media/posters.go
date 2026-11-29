package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxPosterBytes     = 5 << 20 // 5 MB
	maxPosterDimension = 8192
	maxPosterPixels    = 25_000_000
	// Cards and the detail poster render at ~195-280 CSS px wide; 400 px stays sharp
	// on phones, and quality 78 roughly halves the file vs. the old 460px/q95 output.
	posterJPEGQuality = 78
	maxPosterWidth    = 400
	// shrinkMarker records that existing posters were re-encoded at the
	// current size/quality, so the startup pass runs once per version.
	shrinkMarker       = ".shrunk-w400-q78"
	maxPosterRedirects = 5
)

var (
	// ErrDisallowedHost is returned when a poster URL uses a non-HTTPS scheme or non-allowlisted host.
	ErrDisallowedHost = errors.New("poster host not allowlisted")
	// ErrPrivateIP is returned when a poster host resolves or dials a private, loopback, or link-local IP.
	ErrPrivateIP = errors.New("poster resolved to private or loopback IP")
	// ErrInvalidImage is returned when poster bytes are empty, corrupted, or not JPEG/PNG/WebP.
	ErrInvalidImage = errors.New("invalid or unsupported image data")
	// ErrImageTooLarge is returned when a poster payload exceeds 5 MB.
	ErrImageTooLarge = errors.New("image exceeds 5 MB limit")

	allowedPosterHosts = map[string]bool{
		"s4.anilist.co":          true,
		"image.tmdb.org":         true,
		"media.rawg.io":          true,
		"covers.openlibrary.org": true,
		"cdn.myanimelist.net":    true,
	}

	extraBlockedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001:db8::/32"),
	}
)

// Option configures a PosterStore.
type Option func(*PosterStore)

// WithHTTPClient overrides the HTTP client used by SaveFromURL (intended for testing).
// Scheme, host allowlist, redirect checks, and private-IP protection (unless WithAllowPrivateForTests is set)
// remain enforced.
func WithHTTPClient(c *http.Client) Option {
	return func(p *PosterStore) {
		p.httpClient = c
	}
}

// WithAllowPrivateForTests disables private/loopback IP dial rejection for local httptest servers.
// Must NEVER be enabled in production.
func WithAllowPrivateForTests() Option {
	return func(p *PosterStore) {
		p.allowPrivateForTests = true
	}
}

// PosterStore validates, decodes, and caches work posters locally as JPEG files.
type PosterStore struct {
	dataDir              string
	httpClient           *http.Client
	client               *http.Client
	allowPrivateForTests bool
}

// NewPosterStore creates a PosterStore writing cached posters under {dataDir}/posters.
func NewPosterStore(dataDir string, opts ...Option) *PosterStore {
	p := &PosterStore{dataDir: dataDir}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	p.client = p.buildClient()
	return p
}

// SaveFromURL downloads an image from an allowlisted HTTPS URL, validates it against SSRF and size limits,
// decodes JPEG/PNG/WebP, and saves a re-encoded JPEG to {dataDir}/posters/{workID}.jpg.
func (p *PosterStore) SaveFromURL(ctx context.Context, workID int64, rawURL string) (string, error) {
	if p == nil || strings.TrimSpace(p.dataDir) == "" {
		return "", errors.New("poster store dataDir is required")
	}
	if workID <= 0 {
		return "", errors.New("work id must be positive")
	}

	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDisallowedHost, err)
	}
	if err := validatePosterURL(parsed); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDisallowedHost, err)
	}
	req.Header.Set("User-Agent", "Parezraw/1.0")
	req.Header.Set("Accept", "image/jpeg,image/png,image/webp,*/*;q=0.8")

	resp, err := p.effectiveClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("unexpected poster HTTP status %d", resp.StatusCode)
	}
	if resp.ContentLength > maxPosterBytes {
		return "", ErrImageTooLarge
	}

	return p.SaveFromUpload(workID, resp.Body)
}

// SaveFromUpload reads up to 5 MB from r, decodes JPEG/PNG/WebP, scales it to at most
// maxPosterWidth px wide, and atomically writes a re-encoded JPEG to {dataDir}/posters/{workID}.jpg, returning "/posters/{workID}.jpg".
func (p *PosterStore) SaveFromUpload(workID int64, r io.Reader) (string, error) {
	if p == nil || strings.TrimSpace(p.dataDir) == "" {
		return "", errors.New("poster store dataDir is required")
	}
	if workID <= 0 {
		return "", errors.New("work id must be positive")
	}
	if r == nil {
		return "", ErrInvalidImage
	}

	raw, err := io.ReadAll(io.LimitReader(r, maxPosterBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading poster stream: %w", err)
	}
	if len(raw) > maxPosterBytes {
		return "", ErrImageTooLarge
	}
	if len(raw) == 0 {
		return "", ErrInvalidImage
	}

	img, err := decodeSupportedImage(raw)
	if err != nil {
		return "", err
	}

	return p.writeJPEGAtomically(workID, img)
}

func decodeSupportedImage(raw []byte) (image.Image, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}
	switch format {
	case "jpeg", "png", "webp":
	default:
		return nil, fmt.Errorf("%w: unsupported format %q", ErrInvalidImage, format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxPosterDimension || cfg.Height > maxPosterDimension ||
		int64(cfg.Width)*int64(cfg.Height) > maxPosterPixels {
		return nil, fmt.Errorf("%w: dimensions %dx%d out of bounds", ErrInvalidImage, cfg.Width, cfg.Height)
	}

	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}
	return fitWidth(flattenAlpha(img), maxPosterWidth), nil
}

// fitWidth scales img down (never up) to at most maxW pixels wide, keeping its aspect ratio.
func fitWidth(img image.Image, maxW int) image.Image {
	b := img.Bounds()
	if b.Dx() <= maxW {
		return img
	}
	h := int(int64(b.Dy()) * int64(maxW) / int64(b.Dx()))
	if h < 1 {
		h = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, maxW, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
	return dst
}

func flattenAlpha(img image.Image) image.Image {
	type opaquer interface {
		Opaque() bool
	}
	if op, ok := img.(opaquer); ok && op.Opaque() {
		return img
	}
	bounds := img.Bounds()
	dst := image.NewRGBA(bounds)
	draw.Draw(dst, bounds, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, bounds, img, bounds.Min, draw.Over)
	return dst
}

func (p *PosterStore) writeJPEGAtomically(workID int64, img image.Image) (string, error) {
	postersDir := filepath.Join(p.dataDir, "posters")
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		return "", fmt.Errorf("creating posters dir: %w", err)
	}

	tmp, err := os.CreateTemp(postersDir, fmt.Sprintf(".poster-%d-*.tmp", workID))
	if err != nil {
		return "", fmt.Errorf("creating temp poster file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := jpeg.Encode(tmp, img, &jpeg.Options{Quality: posterJPEGQuality}); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("encoding JPEG poster: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("closing temp poster file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return "", fmt.Errorf("chmod poster file: %w", err)
	}

	finalPath := filepath.Join(postersDir, fmt.Sprintf("%d.jpg", workID))
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", fmt.Errorf("renaming poster file: %w", err)
	}
	cleanup = false

	return fmt.Sprintf("/posters/%d.jpg", workID), nil
}

func (p *PosterStore) effectiveClient() *http.Client {
	if p.client != nil {
		return p.client
	}
	return p.buildClient()
}

func (p *PosterStore) buildClient() *http.Client {
	if p.httpClient == nil {
		return &http.Client{
			Timeout:       20 * time.Second,
			Transport:     p.newDefaultTransport(),
			CheckRedirect: p.checkRedirect(nil),
		}
	}

	clone := *p.httpClient
	clone.CheckRedirect = p.checkRedirect(p.httpClient.CheckRedirect)

	if p.allowPrivateForTests {
		return &clone
	}

	if clone.Transport == nil {
		clone.Transport = p.newDefaultTransport()
		return &clone
	}

	if tr, ok := clone.Transport.(*http.Transport); ok {
		trClone := tr.Clone()
		switch {
		case trClone.DialContext != nil:
			origDial := trClone.DialContext
			trClone.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := origDial(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				if isBlockedRemoteAddr(conn.RemoteAddr()) {
					_ = conn.Close()
					return nil, ErrPrivateIP
				}
				return conn, nil
			}
		case trClone.Dial != nil:
			origDial := trClone.Dial
			trClone.Dial = func(network, addr string) (net.Conn, error) {
				conn, err := origDial(network, addr)
				if err != nil {
					return nil, err
				}
				if isBlockedRemoteAddr(conn.RemoteAddr()) {
					_ = conn.Close()
					return nil, ErrPrivateIP
				}
				return conn, nil
			}
		default:
			dialer := &net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
				Control:   rejectPrivateDialControl,
			}
			trClone.DialContext = dialer.DialContext
		}
		clone.Transport = trClone
	}

	return &clone
}

func (p *PosterStore) newDefaultTransport() *http.Transport {
	var control func(network, address string, c syscall.RawConn) error
	if !p.allowPrivateForTests {
		control = rejectPrivateDialControl
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   control,
	}
	return &http.Transport{
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
}

func (p *PosterStore) checkRedirect(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxPosterRedirects {
			return errors.New("too many poster redirects")
		}
		if err := validatePosterURL(req.URL); err != nil {
			return err
		}
		if next != nil {
			return next(req, via)
		}
		return nil
	}
}

func validatePosterURL(u *url.URL) error {
	if u == nil {
		return ErrDisallowedHost
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return ErrDisallowedHost
	}
	if u.User != nil {
		return ErrDisallowedHost
	}
	if port := u.Port(); port != "" && port != "443" {
		return ErrDisallowedHost
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || !allowedPosterHosts[host] {
		return ErrDisallowedHost
	}
	return nil
}

func rejectPrivateDialControl(_, address string, _ syscall.RawConn) error {
	host := address
	if h, _, err := net.SplitHostPort(address); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || isBlockedAddr(addr) {
		return ErrPrivateIP
	}
	return nil
}

func isBlockedRemoteAddr(remote net.Addr) bool {
	if remote == nil {
		return true
	}
	switch v := remote.(type) {
	case *net.TCPAddr:
		addr, ok := netip.AddrFromSlice(v.IP)
		if !ok {
			return true
		}
		if v.Zone != "" {
			return true
		}
		return isBlockedAddr(addr)
	default:
		host := remote.String()
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return true
		}
		return isBlockedAddr(addr)
	}
}

func isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	if addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		!addr.IsGlobalUnicast() {
		return true
	}
	for _, prefix := range extraBlockedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

var posterFileName = regexp.MustCompile(`^([0-9]+)\.jpg$`)

// ShrinkExisting re-encodes cached posters that are wider than maxPosterWidth or
// were saved at a higher quality, once per size/quality version (a marker file
// in the posters dir records completion). It returns how many files changed and
// the bytes saved. Files that fail to decode are left untouched.
func (p *PosterStore) ShrinkExisting(ctx context.Context) (changed int, saved int64, err error) {
	if p == nil || strings.TrimSpace(p.dataDir) == "" {
		return 0, 0, nil
	}
	dir := filepath.Join(p.dataDir, "posters")
	marker := filepath.Join(dir, shrinkMarker)
	if _, err := os.Stat(marker); err == nil {
		return 0, 0, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			return changed, saved, ctx.Err()
		}
		m := posterFileName.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			continue
		}
		workID, perr := strconv.ParseInt(m[1], 10, 64)
		if perr != nil || workID <= 0 {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil || len(raw) > maxPosterBytes {
			continue
		}
		img, derr := decodeSupportedImage(raw) // also scales to maxPosterWidth
		if derr != nil {
			continue
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: posterJPEGQuality}); err != nil {
			continue
		}
		// Keep the original when re-encoding would not make it smaller.
		if int64(buf.Len()) >= info.Size() {
			continue
		}
		// Back up the original first (never overwriting an earlier backup) so
		// the shrink can be undone by copying posters/.originals/* back.
		backupDir := filepath.Join(dir, ".originals")
		if err := os.MkdirAll(backupDir, 0o755); err != nil {
			return changed, saved, fmt.Errorf("creating poster backup dir: %w", err)
		}
		backup := filepath.Join(backupDir, e.Name())
		if _, serr := os.Stat(backup); errors.Is(serr, os.ErrNotExist) {
			if err := os.WriteFile(backup, raw, 0o644); err != nil {
				return changed, saved, fmt.Errorf("backing up %s: %w", e.Name(), err)
			}
		}
		if _, werr := p.writeJPEGAtomically(workID, img); werr != nil {
			continue
		}
		if st, serr := os.Stat(path); serr == nil {
			saved += info.Size() - st.Size()
		}
		changed++
	}
	if err := os.WriteFile(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		return changed, saved, err
	}
	return changed, saved, nil
}
