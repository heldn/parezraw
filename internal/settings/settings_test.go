package settings

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"parezraw/internal/db"
)

type memoryRepo struct {
	rows map[string]storedSetting
}

func newMemoryRepo() *memoryRepo {
	return &memoryRepo{rows: make(map[string]storedSetting)}
}

func (m *memoryRepo) GetRaw(_ context.Context, key string) ([]byte, bool, error) {
	row, ok := m.rows[key]
	if !ok {
		return nil, false, nil
	}
	cp := make([]byte, len(row.Encrypted))
	copy(cp, row.Encrypted)
	return cp, true, nil
}

func (m *memoryRepo) ListAll(_ context.Context) (map[string]storedSetting, error) {
	out := make(map[string]storedSetting, len(m.rows))
	for k, v := range m.rows {
		cp := make([]byte, len(v.Encrypted))
		copy(cp, v.Encrypted)
		out[k] = storedSetting{
			Key:       v.Key,
			Encrypted: cp,
			IsSecret:  v.IsSecret,
		}
	}
	return out, nil
}

func (m *memoryRepo) SaveChanges(_ context.Context, upserts []storedSetting, deletes []string) error {
	for _, k := range deletes {
		delete(m.rows, k)
	}
	for _, item := range upserts {
		cp := make([]byte, len(item.Encrypted))
		copy(cp, item.Encrypted)
		m.rows[item.Key] = storedSetting{
			Key:       item.Key,
			Encrypted: cp,
			IsSecret:  item.IsSecret,
		}
	}
	return nil
}

func TestEncryptAndDecryptValue(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	otherSecret := []byte("fedcba9876543210fedcba9876543210")

	ct1, err := EncryptValue(secret, "tmdb-secret-value")
	if err != nil {
		t.Fatalf("EncryptValue failed: %v", err)
	}
	if bytes.Contains(ct1, []byte("tmdb-secret-value")) {
		t.Fatal("ciphertext must not contain plaintext")
	}

	ct2, err := EncryptValue(secret, "tmdb-secret-value")
	if err != nil {
		t.Fatalf("second EncryptValue failed: %v", err)
	}
	if bytes.Equal(ct1, ct2) {
		t.Fatal("expected random AES-GCM nonces to produce distinct ciphertexts")
	}

	plain, err := DecryptValue(secret, ct1)
	if err != nil {
		t.Fatalf("DecryptValue failed: %v", err)
	}
	if plain != "tmdb-secret-value" {
		t.Fatalf("want %q, got %q", "tmdb-secret-value", plain)
	}

	// Tampered ciphertext must fail authentication.
	tampered := make([]byte, len(ct1))
	copy(tampered, ct1)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := DecryptValue(secret, tampered); err == nil {
		t.Fatal("expected tampered ciphertext to fail decryption")
	}

	// Wrong key must fail authentication.
	if _, err := DecryptValue(otherSecret, ct1); err == nil {
		t.Fatal("expected wrong secret key to fail decryption")
	}

	// Truncated ciphertext must fail.
	if _, err := DecryptValue(secret, []byte{1, 2, 3}); err == nil {
		t.Fatal("expected short ciphertext to fail decryption")
	}

	// Short encryption key must be rejected.
	if _, err := EncryptValue([]byte("too-short"), "abc"); err == nil {
		t.Fatal("expected EncryptValue to reject non-32-byte key")
	}
	if _, err := DecryptValue([]byte("too-short"), ct1); err == nil {
		t.Fatal("expected DecryptValue to reject non-32-byte key")
	}
}

func TestMaskSecret(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"a", "••••"},
		{"abcd", "••••"},
		{"abcde", "••••bcde"},
		{"real-tmdb-key", "••••-key"},
		{"کوردی۱۲۳۴", "••••۱۲۳۴"},
	}

	for _, tc := range cases {
		if got := MaskSecret(tc.in); got != tc.want {
			t.Errorf("MaskSecret(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestShouldPreserveSecret(t *testing.T) {
	if !ShouldPreserveSecret("••••-key", "") {
		t.Fatal("expected masked value without clear flag to preserve secret")
	}
	if !ShouldPreserveSecret("", "") {
		t.Fatal("expected empty value without clear flag to preserve secret")
	}
	if !ShouldPreserveSecret("   ••••1234 ", "") {
		t.Fatal("expected whitespace-padded mask to preserve secret")
	}
	if ShouldPreserveSecret("new-api-key", "") {
		t.Fatal("expected new secret value not to preserve old secret")
	}
	if ShouldPreserveSecret("••••-key", "1") {
		t.Fatal("expected clear flag to override masked placeholder")
	}
	if ShouldPreserveSecret("", "1") {
		t.Fatal("expected clear flag to override empty placeholder")
	}
}

func TestStoreSaveBulkPreservesMaskedSecretOffline(t *testing.T) {
	t.Setenv("TMDB_API_KEY", "")
	t.Setenv("RAWG_API_KEY", "")
	t.Setenv("TRANSLATE_API_KEY", "")

	secret := []byte("0123456789abcdef0123456789abcdef")
	store, err := newStoreWithRepo(newMemoryRepo(), secret)
	if err != nil {
		t.Fatalf("newStoreWithRepo failed: %v", err)
	}
	ctx := context.Background()

	// Empty DB still returns all canonical keys.
	initialList, err := store.GetMaskedList(ctx)
	if err != nil {
		t.Fatalf("GetMaskedList on empty store failed: %v", err)
	}
	if len(initialList) != len(canonicalSpecs) {
		t.Fatalf("want %d canonical settings, got %d", len(canonicalSpecs), len(initialList))
	}
	wantKeys := []struct {
		key      string
		isSecret bool
	}{
		{"tmdb_api_key", true},
		{"rawg_api_key", true},
		{"translate_api_key", true},
		{"kurdolphin_banner_text", false},
		{"kurdolphin_banner_url", false},
		{"gemini_api_key", true},
		{"gemini_model", false},
		{"dtdd_api_key", true},
	}
	for i, wk := range wantKeys {
		if initialList[i].Key != wk.key || initialList[i].IsSecret != wk.isSecret || initialList[i].HasValue || initialList[i].Value != "" {
			t.Fatalf("unexpected initial row %d: %+v", i, initialList[i])
		}
	}

	// Save real TMDB key + Kurdolphin banner.
	if err := store.SaveBulk(ctx, map[string]string{
		"tmdb_api_key":           "real-tmdb-key",
		"kurdolphin_banner_text": "Watch clean anime on Kurdolphin",
		"kurdolphin_banner_url":  "https://kurdolphin.example/clean",
	}); err != nil {
		t.Fatalf("initial SaveBulk failed: %v", err)
	}

	gotTMDB, err := store.Get(ctx, "tmdb_api_key")
	if err != nil || gotTMDB != "real-tmdb-key" {
		t.Fatalf("Get(tmdb_api_key) = %q, err=%v; want %q", gotTMDB, err, "real-tmdb-key")
	}

	listAfterSave, err := store.GetMaskedList(ctx)
	if err != nil {
		t.Fatalf("GetMaskedList after save failed: %v", err)
	}
	if listAfterSave[0].Value != "••••-key" || !listAfterSave[0].HasValue {
		t.Fatalf("expected masked TMDB key, got %+v", listAfterSave[0])
	}
	if listAfterSave[3].Value != "Watch clean anime on Kurdolphin" || !listAfterSave[3].HasValue {
		t.Fatalf("unexpected banner text view: %+v", listAfterSave[3])
	}

	// SaveBulk with masked TMDB placeholder and empty translate key must preserve existing TMDB secret.
	if err := store.SaveBulk(ctx, map[string]string{
		"tmdb_api_key":           "••••-key",
		"rawg_api_key":           "",
		"kurdolphin_banner_text": "Updated banner",
	}); err != nil {
		t.Fatalf("second SaveBulk failed: %v", err)
	}

	gotTMDBAfterMask, err := store.Get(ctx, "tmdb_api_key")
	if err != nil || gotTMDBAfterMask != "real-tmdb-key" {
		t.Fatalf("masked SaveBulk overwrote secret: got %q, err=%v", gotTMDBAfterMask, err)
	}
	gotBanner, err := store.Get(ctx, "kurdolphin_banner_text")
	if err != nil || gotBanner != "Updated banner" {
		t.Fatalf("expected updated banner, got %q, err=%v", gotBanner, err)
	}

	// SaveBulk with empty secret (without clear flag) must also preserve existing secret.
	if err := store.SaveBulk(ctx, map[string]string{
		"tmdb_api_key": "",
	}); err != nil {
		t.Fatalf("empty secret SaveBulk failed: %v", err)
	}
	gotTMDBAfterEmpty, err := store.Get(ctx, "tmdb_api_key")
	if err != nil || gotTMDBAfterEmpty != "real-tmdb-key" {
		t.Fatalf("empty SaveBulk without clear flag overwrote secret: got %q, err=%v", gotTMDBAfterEmpty, err)
	}

	// Explicit clear removes stored secret even if masked placeholder is still in form input.
	if err := store.SaveBulk(ctx, map[string]string{
		"tmdb_api_key":       "••••-key",
		"clear_tmdb_api_key": "1",
	}); err != nil {
		t.Fatalf("explicit clear SaveBulk failed: %v", err)
	}
	gotAfterClear, err := store.Get(ctx, "tmdb_api_key")
	if err != nil || gotAfterClear != "" {
		t.Fatalf("expected cleared secret to be empty, got %q, err=%v", gotAfterClear, err)
	}

	// Env fallback applies when DB value is unset, and DB value overrides env.
	t.Setenv("TMDB_API_KEY", "env-tmdb-fallback")
	t.Setenv("RAWG_API_KEY", "env-rawg-fallback")
	t.Setenv("TRANSLATE_API_KEY", "env-tr-fallback")

	if v, err := store.Get(ctx, "tmdb_api_key"); err != nil || v != "env-tmdb-fallback" {
		t.Fatalf("expected TMDB env fallback, got %q, err=%v", v, err)
	}
	if v, err := store.Get(ctx, "rawg_api_key"); err != nil || v != "env-rawg-fallback" {
		t.Fatalf("expected RAWG env fallback, got %q, err=%v", v, err)
	}
	if v, err := store.Get(ctx, "translate_api_key"); err != nil || v != "env-tr-fallback" {
		t.Fatalf("expected TRANSLATE env fallback, got %q, err=%v", v, err)
	}

	if err := store.SaveBulk(ctx, map[string]string{"tmdb_api_key": "db-overrides-env"}); err != nil {
		t.Fatalf("SaveBulk override failed: %v", err)
	}
	if v, err := store.Get(ctx, "tmdb_api_key"); err != nil || v != "db-overrides-env" {
		t.Fatalf("expected DB value to override env fallback, got %q, err=%v", v, err)
	}

	// Non-masked replacement updates the stored secret cleanly.
	if err := store.SaveBulk(ctx, map[string]string{"tmdb_api_key": "brand-new-secret"}); err != nil {
		t.Fatalf("SaveBulk replacement failed: %v", err)
	}
	if v, err := store.Get(ctx, "tmdb_api_key"); err != nil || v != "brand-new-secret" {
		t.Fatalf("expected replaced secret, got %q, err=%v", v, err)
	}

	// Constructor validation.
	if _, err := NewStore(nil, secret); err == nil {
		t.Fatal("expected NewStore(nil, secret) to return error")
	}
	if _, err := newStoreWithRepo(newMemoryRepo(), []byte("short")); err == nil {
		t.Fatal("expected newStoreWithRepo with short key to return error")
	}
}

func TestSettingsStorePostgresRoundtrip(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping settings Postgres integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := db.ConnectAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("ConnectAndMigrate failed: %v", err)
	}
	defer pool.Close()

	secret := []byte("0123456789abcdef0123456789abcdef")
	store, err := NewStore(pool, secret)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	t.Cleanup(func() {
		_ = store.SaveBulk(context.Background(), map[string]string{
			"clear_tmdb_api_key":           "1",
			"clear_kurdolphin_banner_text": "1",
		})
	})

	if err := store.SaveBulk(ctx, map[string]string{
		"tmdb_api_key":           "pg-tmdb-secret",
		"kurdolphin_banner_text": "PG Banner",
	}); err != nil {
		t.Fatalf("Postgres SaveBulk failed: %v", err)
	}

	if err := store.SaveBulk(ctx, map[string]string{
		"tmdb_api_key": "••••cret",
	}); err != nil {
		t.Fatalf("Postgres masked SaveBulk failed: %v", err)
	}

	got, err := store.Get(ctx, "tmdb_api_key")
	if err != nil || got != "pg-tmdb-secret" {
		t.Fatalf("Postgres Get(tmdb_api_key) = %q, err=%v; want %q", got, err, "pg-tmdb-secret")
	}
}
