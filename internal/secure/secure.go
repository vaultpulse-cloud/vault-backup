// Package secure provides application-level (envelope-free) AES-256-GCM
// encryption for sensitive database columns, so that credentials such as
// cloud provider access keys/secrets are never persisted, dumped, backed up,
// or replicated as plaintext. Encryption/decryption is transparent to GORM
// via the EncryptedString type's Scanner/Valuer implementation.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
)

var gcm cipher.AEAD

// Init configures the package-level AEAD cipher used by every
// EncryptedString value. base64Key must decode to exactly 32 bytes
// (AES-256). Call this once at startup, before the database is opened,
// since reading/writing any CloudAccount row depends on it.
func Init(base64Key string) error {
	if base64Key == "" {
		return errors.New("secure: CREDENTIALS_ENCRYPTION_KEY must not be empty")
	}
	raw, err := base64.StdEncoding.DecodeString(base64Key)
	if err != nil {
		return fmt.Errorf("secure: CREDENTIALS_ENCRYPTION_KEY must be base64-encoded: %w", err)
	}
	if len(raw) != 32 {
		return fmt.Errorf("secure: CREDENTIALS_ENCRYPTION_KEY must decode to 32 bytes (AES-256), got %d", len(raw))
	}

	block, err := aes.NewCipher(raw)
	if err != nil {
		return fmt.Errorf("secure: failed to initialize AES cipher: %w", err)
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("secure: failed to initialize AES-GCM: %w", err)
	}
	gcm = g
	return nil
}

// Ready reports whether Init has completed successfully.
func Ready() bool { return gcm != nil }

// EncryptedString is a string column that is transparently AES-256-GCM
// encrypted before it reaches Postgres (via Value) and decrypted when read
// back (via Scan). Use it for any column holding a credential secret.
type EncryptedString string

// Value encrypts the string for storage with a fresh random nonce on every
// write. Empty strings are stored as SQL NULL rather than encrypting an
// empty value, since several CloudAccount auth types (e.g. AssumeRole)
// legitimately leave these fields blank.
func (e EncryptedString) Value() (driver.Value, error) {
	if e == "" {
		return nil, nil
	}
	if gcm == nil {
		return nil, errors.New("secure: encryption key not initialized; call secure.Init at startup")
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("secure: failed to generate nonce: %w", err)
	}

	ciphertext := gcm.Seal(nonce, nonce, []byte(e), nil)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

// Scan decrypts a value read back from Postgres. As a one-time migration
// path for rows written before encryption was introduced, values that cannot
// be ciphertext are treated as legacy plaintext. Authentication failures are
// errors: treating ciphertext encrypted with a different key as plaintext
// would corrupt credentials during the startup migration.
func (e *EncryptedString) Scan(src any) error {
	if src == nil {
		*e = ""
		return nil
	}

	var encoded string
	switch v := src.(type) {
	case string:
		encoded = v
	case []byte:
		encoded = string(v)
	default:
		return fmt.Errorf("secure: cannot scan type %T into EncryptedString", src)
	}
	if encoded == "" {
		*e = ""
		return nil
	}
	if gcm == nil {
		return errors.New("secure: encryption key not initialized; call secure.Init at startup")
	}

	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		*e = EncryptedString(encoded) // legacy plaintext row
		return nil
	}
	nonceSize := gcm.NonceSize()
	if len(raw) < nonceSize+gcm.Overhead() {
		*e = EncryptedString(encoded) // legacy plaintext row
		return nil
	}
	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return errors.New("secure: credential authentication failed; check CREDENTIALS_ENCRYPTION_KEY or migrate legacy plaintext explicitly")
	}
	*e = EncryptedString(plaintext)
	return nil
}

// GormDataType tells GORM's AutoMigrate to create this column as text
// (ciphertext is base64, larger than the original plaintext credential).
func (EncryptedString) GormDataType() string {
	return "text"
}

// String exposes the decrypted value for callers that need a plain string
// (e.g. passing credentials into an AWS/Azure SDK client).
func (e EncryptedString) String() string {
	return string(e)
}
