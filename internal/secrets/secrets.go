// Package secrets encrypts and decrypts stored credentials using AES-256-GCM
// with a 32-byte master key kept outside the database.
package secrets

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// KeySize is the required length of a raw AES-256 master key in bytes.
const KeySize = 32

var (
	// ErrMissingKey reports that an explicit master key file could not be found.
	ErrMissingKey = errors.New("master key file does not exist")
	// ErrInvalidKey reports that a master key file is empty, malformed, or the wrong length.
	ErrInvalidKey = errors.New("invalid master key")
	// ErrInsecurePermissions reports that a master key file is group- or world-accessible.
	ErrInsecurePermissions = errors.New("master key file permissions are too open")
	// ErrDecrypt reports that ciphertext failed authenticated decryption.
	ErrDecrypt = errors.New("cannot decrypt credential")
)

// Key holds a 32-byte AES-256-GCM master key.
type Key struct {
	raw [KeySize]byte
}

// NewKey constructs a Key from exactly 32 raw bytes.
func NewKey(raw []byte) (*Key, error) {
	if len(raw) != KeySize {
		return nil, fmt.Errorf("%w: expected %d bytes, got %d", ErrInvalidKey, KeySize, len(raw))
	}
	var k Key
	copy(k.raw[:], raw)
	return &k, nil
}

// GenerateKey generates a fresh cryptographically random 32-byte master key.
func GenerateKey() (*Key, error) {
	var raw [KeySize]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}
	return &Key{raw: raw}, nil
}

// ParseKey accepts either 32 raw bytes or a 64-character hex string (with
// optional surrounding whitespace).
func ParseKey(data []byte) (*Key, error) {
	if len(data) == KeySize {
		return NewKey(data)
	}
	trimmed := strings.TrimSpace(string(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})))
	if len(trimmed) != hex.EncodedLen(KeySize) {
		return nil, fmt.Errorf("%w: must be 32 raw bytes or 64 hex characters", ErrInvalidKey)
	}
	decoded, err := hex.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: decode hex: %v", ErrInvalidKey, err)
	}
	return NewKey(decoded)
}

// Load reads and validates a master key from path. On Unix, it refuses files
// that are group- or world-accessible (mode & 0077 != 0).
func Load(path string) (*Key, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrMissingKey, path)
		}
		return nil, fmt.Errorf("stat master key %s: %w", path, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%w: %s has mode %04o; restrict permissions with chmod 600", ErrInsecurePermissions, path, info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrMissingKey, path)
		}
		return nil, fmt.Errorf("read master key %s: %w", path, err)
	}
	defer Zero(data)
	return ParseKey(data)
}

// SaveHex writes k to path as 64 lowercase hex characters with mode 0600,
// replacing any previous file atomically.
func SaveHex(path string, k *Key) error {
	if k == nil {
		return fmt.Errorf("%w: nil key", ErrInvalidKey)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create key folder: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".master.key.*")
	if err != nil {
		return fmt.Errorf("create temporary key file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set key file permissions: %w", err)
	}
	buf := make([]byte, hex.EncodedLen(KeySize)+1)
	hex.Encode(buf[:hex.EncodedLen(KeySize)], k.raw[:])
	buf[len(buf)-1] = '\n'
	_, werr := tmp.Write(buf)
	Zero(buf)
	if werr != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary key file: %w", werr)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temporary key file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary key file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install master key file: %w", err)
	}
	cleanup = false
	return nil
}

// LoadOrCreate loads the master key from keyFile if non-empty (failing if it
// does not exist), or loads/creates <dataDir>/master.key with 0600 permissions.
func LoadOrCreate(dataDir, keyFile string) (*Key, string, error) {
	if keyFile != "" {
		k, err := Load(keyFile)
		if err != nil {
			return nil, "", err
		}
		return k, keyFile, nil
	}
	target := filepath.Join(dataDir, "master.key")
	k, err := Load(target)
	if err == nil {
		return k, target, nil
	}
	if !errors.Is(err, ErrMissingKey) {
		return nil, "", err
	}
	k, err = GenerateKey()
	if err != nil {
		return nil, "", err
	}
	if err := SaveHex(target, k); err != nil {
		return nil, "", err
	}
	return k, target, nil
}

// AAD builds the authenticated associated data binding a ciphertext to its row.
func AAD(projectID, credID int64, kind string) []byte {
	return []byte(fmt.Sprintf("mangest:credential:v1:%d:%d:%s", projectID, credID, kind))
}

// Seal encrypts plaintext with AES-256-GCM and a fresh 12-byte random nonce.
func (k *Key) Seal(plaintext, aad []byte) (ciphertext, nonce []byte, err error) {
	if k == nil {
		return nil, nil, fmt.Errorf("%w: nil key", ErrInvalidKey)
	}
	block, err := aes.NewCipher(k.raw[:])
	if err != nil {
		return nil, nil, fmt.Errorf("init cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, fmt.Errorf("init gcm: %w", err)
	}
	nonce = make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, fmt.Errorf("generate nonce: %w", err)
	}
	ciphertext = gcm.Seal(nil, nonce, plaintext, aad)
	return ciphertext, nonce, nil
}

// Open decrypts ciphertext with AES-256-GCM and verifies aad.
func (k *Key) Open(ciphertext, nonce, aad []byte) ([]byte, error) {
	if k == nil {
		return nil, fmt.Errorf("%w: nil key", ErrInvalidKey)
	}
	block, err := aes.NewCipher(k.raw[:])
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, fmt.Errorf("%w: invalid nonce length", ErrDecrypt)
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecrypt, err)
	}
	return plaintext, nil
}

// Zero overwrites b with zeroes in an effort to clear secrets from memory.
func Zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// ValidateDB authenticates every stored credential with key.
func ValidateDB(ctx context.Context, db *sql.DB, key *Key) error {
	if key == nil {
		return fmt.Errorf("%w: key is required", ErrInvalidKey)
	}
	rows, err := db.QueryContext(ctx, `SELECT id, project_id, kind, ciphertext, nonce FROM credentials ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read credentials for validation: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, projectID int64
		var kind string
		var ciphertext, nonce []byte
		if err := rows.Scan(&id, &projectID, &kind, &ciphertext, &nonce); err != nil {
			return fmt.Errorf("scan credential for validation: %w", err)
		}
		plain, err := key.Open(ciphertext, nonce, AAD(projectID, id, kind))
		if err != nil {
			return fmt.Errorf("credential %d: %w", id, err)
		}
		Zero(plain)
		Zero(ciphertext)
		Zero(nonce)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate credentials for validation: %w", err)
	}
	return nil
}

// RotateDB re-encrypts every row in credentials from oldKey to newKey inside a
// single transaction, returning the number of rotated credentials.
func RotateDB(ctx context.Context, db *sql.DB, oldKey, newKey *Key) (int, error) {
	if oldKey == nil || newKey == nil {
		return 0, fmt.Errorf("%w: both old and new keys are required", ErrInvalidKey)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin key rotation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	type row struct {
		id         int64
		projectID  int64
		kind       string
		ciphertext []byte
		nonce      []byte
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, project_id, kind, ciphertext, nonce FROM credentials ORDER BY id`)
	if err != nil {
		return 0, fmt.Errorf("read credentials for rotation: %w", err)
	}
	var list []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.projectID, &r.kind, &r.ciphertext, &r.nonce); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan credential for rotation: %w", err)
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate credentials for rotation: %w", err)
	}
	_ = rows.Close()

	for _, r := range list {
		aad := AAD(r.projectID, r.id, r.kind)
		plain, err := oldKey.Open(r.ciphertext, r.nonce, aad)
		if err != nil {
			return 0, fmt.Errorf("credential %d: %w", r.id, err)
		}
		newCT, newNonce, err := newKey.Seal(plain, aad)
		Zero(plain)
		if err != nil {
			return 0, fmt.Errorf("re-encrypt credential %d: %w", r.id, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE credentials SET ciphertext = ?, nonce = ? WHERE id = ?`, newCT, newNonce, r.id); err != nil {
			return 0, fmt.Errorf("save rotated credential %d: %w", r.id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit key rotation: %w", err)
	}
	return len(list), nil
}
