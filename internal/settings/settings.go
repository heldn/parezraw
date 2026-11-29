package settings

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const secretKeyLen = 32

type settingSpec struct {
	Key      string
	Label    string
	IsSecret bool
	EnvVar   string
}

var canonicalSpecs = []settingSpec{
	{Key: "tmdb_api_key", Label: "TMDB API Key", IsSecret: true, EnvVar: "TMDB_API_KEY"},
	{Key: "rawg_api_key", Label: "RAWG API Key", IsSecret: true, EnvVar: "RAWG_API_KEY"},
	{Key: "translate_api_key", Label: "Translation API Key", IsSecret: true, EnvVar: "TRANSLATE_API_KEY"},
	{Key: "kurdolphin_banner_text", Label: "Kurdolphin Banner Text", IsSecret: false},
	{Key: "kurdolphin_banner_url", Label: "Kurdolphin Banner URL", IsSecret: false},
	{Key: "gemini_api_key", Label: "Gemini API Key", IsSecret: true, EnvVar: "GEMINI_API_KEY"},
	{Key: "gemini_model", Label: "Gemini Model", IsSecret: false, EnvVar: "GEMINI_MODEL"},
	{Key: "dtdd_api_key", Label: "DoesTheDogDie API Key", IsSecret: true, EnvVar: "DTDD_API_KEY"},
}

// SettingView represents a configurable application setting prepared for Admin UI rendering.
type SettingView struct {
	Key      string
	Label    string
	Value    string
	IsSecret bool
	HasValue bool
}

type storedSetting struct {
	Key       string
	Encrypted []byte
	IsSecret  bool
}

type settingRepo interface {
	GetRaw(ctx context.Context, key string) ([]byte, bool, error)
	ListAll(ctx context.Context) (map[string]storedSetting, error)
	SaveChanges(ctx context.Context, upserts []storedSetting, deletes []string) error
}

type pgxRepo struct {
	pool *pgxpool.Pool
}

func (r *pgxRepo) GetRaw(ctx context.Context, key string) ([]byte, bool, error) {
	var raw []byte
	err := r.pool.QueryRow(ctx, `SELECT value_encrypted FROM app_settings WHERE key = $1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading app_setting %q: %w", key, err)
	}
	return raw, true, nil
}

func (r *pgxRepo) ListAll(ctx context.Context) (map[string]storedSetting, error) {
	rows, err := r.pool.Query(ctx, `SELECT key, value_encrypted, is_secret FROM app_settings`)
	if err != nil {
		return nil, fmt.Errorf("listing app_settings: %w", err)
	}
	defer rows.Close()

	out := make(map[string]storedSetting)
	for rows.Next() {
		var item storedSetting
		if err := rows.Scan(&item.Key, &item.Encrypted, &item.IsSecret); err != nil {
			return nil, fmt.Errorf("scanning app_setting row: %w", err)
		}
		out[item.Key] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating app_settings: %w", err)
	}
	return out, nil
}

func (r *pgxRepo) SaveChanges(ctx context.Context, upserts []storedSetting, deletes []string) error {
	if len(upserts) == 0 && len(deletes) == 0 {
		return nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting settings transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	for _, key := range deletes {
		if _, err := tx.Exec(ctx, `DELETE FROM app_settings WHERE key = $1`, key); err != nil {
			return fmt.Errorf("deleting app_setting %q: %w", key, err)
		}
	}

	for _, item := range upserts {
		if _, err := tx.Exec(ctx, `
			INSERT INTO app_settings (key, value_encrypted, is_secret, updated_at)
			VALUES ($1, $2, $3, NOW())
			ON CONFLICT (key) DO UPDATE
				SET value_encrypted = EXCLUDED.value_encrypted,
					is_secret = EXCLUDED.is_secret,
					updated_at = NOW()
		`, item.Key, item.Encrypted, item.IsSecret); err != nil {
			return fmt.Errorf("upserting app_setting %q: %w", item.Key, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing settings transaction: %w", err)
	}
	return nil
}

// Store provides AES-256-GCM encrypted read/write access to application settings.
type Store struct {
	repo   settingRepo
	secret []byte
}

// NewStore creates a settings Store backed by PostgreSQL and encrypted with a 32-byte secret.
func NewStore(pool *pgxpool.Pool, secret []byte) (*Store, error) {
	if pool == nil {
		return nil, errors.New("settings store requires a database pool")
	}
	return newStoreWithRepo(&pgxRepo{pool: pool}, secret)
}

func newStoreWithRepo(repo settingRepo, secret []byte) (*Store, error) {
	if repo == nil {
		return nil, errors.New("settings repository is required")
	}
	if len(secret) != secretKeyLen {
		return nil, fmt.Errorf("settings secret must be %d bytes, got %d", secretKeyLen, len(secret))
	}
	keyCopy := make([]byte, secretKeyLen)
	copy(keyCopy, secret)
	return &Store{repo: repo, secret: keyCopy}, nil
}

// EncryptValue encrypts plain using AES-256-GCM with a random nonce prepended to ciphertext.
func EncryptValue(secret []byte, plain string) ([]byte, error) {
	if len(secret) != secretKeyLen {
		return nil, fmt.Errorf("encryption secret must be %d bytes", secretKeyLen)
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, fmt.Errorf("creating AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("creating GCM cipher: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generating AES-GCM nonce: %w", err)
	}
	return gcm.Seal(nonce, nonce, []byte(plain), nil), nil
}

// DecryptValue decrypts and authenticates an AES-256-GCM payload produced by EncryptValue.
func DecryptValue(secret, ciphertext []byte) (string, error) {
	if len(secret) != secretKeyLen {
		return "", fmt.Errorf("decryption secret must be %d bytes", secretKeyLen)
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return "", fmt.Errorf("creating AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("creating GCM cipher: %w", err)
	}
	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return "", errors.New("ciphertext too short")
	}
	nonce, payload := ciphertext[:nonceSize], ciphertext[nonceSize:]
	plain, err := gcm.Open(nil, nonce, payload, nil)
	if err != nil {
		return "", fmt.Errorf("decrypting setting value: %w", err)
	}
	return string(plain), nil
}

// MaskSecret masks a secret for display, returning "" when empty, "••••" when <= 4 runes,
// or "••••" followed by the last 4 runes.
func MaskSecret(plain string) string {
	if plain == "" {
		return ""
	}
	runes := []rune(plain)
	if len(runes) <= 4 {
		return "••••"
	}
	return "••••" + string(runes[len(runes)-4:])
}

// ShouldPreserveSecret reports whether incoming should preserve an existing secret value
// instead of overwriting it (true for empty or masked "••••..." inputs unless cleared).
func ShouldPreserveSecret(incoming, clearFlag string) bool {
	if isClearFlag(clearFlag) {
		return false
	}
	trimmed := strings.TrimSpace(incoming)
	return trimmed == "" || strings.HasPrefix(trimmed, "••••")
}

func isClearFlag(v string) bool {
	trimmed := strings.TrimSpace(v)
	return trimmed == "1" || strings.EqualFold(trimmed, "true")
}

// Get returns the decrypted database value for key, falling back to environment variables
// for tmdb_api_key, rawg_api_key, and translate_api_key when unset in the database.
func (s *Store) Get(ctx context.Context, key string) (string, error) {
	if s == nil || s.repo == nil {
		return "", errors.New("settings store is not initialized")
	}
	raw, found, err := s.repo.GetRaw(ctx, key)
	if err != nil {
		return "", err
	}
	if found && len(raw) > 0 {
		plain, err := DecryptValue(s.secret, raw)
		if err != nil {
			return "", err
		}
		if plain != "" {
			return plain, nil
		}
	}
	for _, spec := range canonicalSpecs {
		if spec.Key == key && spec.EnvVar != "" {
			return strings.TrimSpace(os.Getenv(spec.EnvVar)), nil
		}
	}
	return "", nil
}

// GetMaskedList returns all canonical settings with secret values masked.
func (s *Store) GetMaskedList(ctx context.Context) ([]SettingView, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("settings store is not initialized")
	}
	rows, err := s.repo.ListAll(ctx)
	if err != nil {
		return nil, err
	}

	views := make([]SettingView, 0, len(canonicalSpecs))
	for _, spec := range canonicalSpecs {
		view := SettingView{
			Key:      spec.Key,
			Label:    spec.Label,
			IsSecret: spec.IsSecret,
		}
		if row, ok := rows[spec.Key]; ok && len(row.Encrypted) > 0 {
			plain, err := DecryptValue(s.secret, row.Encrypted)
			if err != nil {
				return nil, fmt.Errorf("decrypting %q: %w", spec.Key, err)
			}
			if plain != "" {
				view.HasValue = true
				if spec.IsSecret {
					view.Value = MaskSecret(plain)
				} else {
					view.Value = plain
				}
			}
		}
		views = append(views, view)
	}
	return views, nil
}

// SaveBulk persists updates to canonical settings while preserving existing secrets
// when incoming secret fields are blank or masked unless "clear_<key>" = "1" is provided.
func (s *Store) SaveBulk(ctx context.Context, updates map[string]string) error {
	if s == nil || s.repo == nil {
		return errors.New("settings store is not initialized")
	}

	var upserts []storedSetting
	var deletes []string

	for _, spec := range canonicalSpecs {
		clearVal := updates["clear_"+spec.Key]
		if isClearFlag(clearVal) {
			deletes = append(deletes, spec.Key)
			continue
		}

		val, provided := updates[spec.Key]
		if !provided {
			continue
		}

		if spec.IsSecret {
			if ShouldPreserveSecret(val, clearVal) {
				continue
			}
			encrypted, err := EncryptValue(s.secret, val)
			if err != nil {
				return fmt.Errorf("encrypting %q: %w", spec.Key, err)
			}
			upserts = append(upserts, storedSetting{
				Key:       spec.Key,
				Encrypted: encrypted,
				IsSecret:  true,
			})
			continue
		}

		if strings.TrimSpace(val) == "" {
			deletes = append(deletes, spec.Key)
			continue
		}

		encrypted, err := EncryptValue(s.secret, val)
		if err != nil {
			return fmt.Errorf("encrypting %q: %w", spec.Key, err)
		}
		upserts = append(upserts, storedSetting{
			Key:       spec.Key,
			Encrypted: encrypted,
			IsSecret:  false,
		})
	}

	return s.repo.SaveChanges(ctx, upserts, deletes)
}
