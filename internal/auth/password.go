package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DefaultIterations follows OWASP's PBKDF2-HMAC-SHA256 recommendation.
const DefaultIterations = 600_000

const (
	minPasswordRunes = 10
	maxPasswordRunes = 128
	saltBytes        = 16
	keyBytes         = 32
	hashScheme       = "pbkdf2-sha256"
)

// FieldError names an input field whose value broke a rule.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

func fieldError(field, format string, args ...any) *FieldError {
	return &FieldError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// ValidatePassword checks that password meets length and encoding rules
// without trimming leading or trailing spaces that a user intended, while
// refusing an all-whitespace password.
func ValidatePassword(field, password string) *FieldError {
	if !utf8.ValidString(password) {
		return fieldError(field, "%s must be valid UTF-8 text.", field)
	}
	n := utf8.RuneCountInString(password)
	if n == 0 {
		return fieldError(field, "%s is required.", field)
	}
	if n < minPasswordRunes {
		return fieldError(field, "%s must be at least %d characters long.", field, minPasswordRunes)
	}
	if n > maxPasswordRunes {
		return fieldError(field, "%s is %d characters long; it may be at most %d.", field, n, maxPasswordRunes)
	}
	if strings.TrimSpace(password) == "" {
		return fieldError(field, "%s cannot be only spaces.", field)
	}
	if strings.IndexFunc(password, func(r rune) bool { return r < 0x20 || r == 0x7f || (unicode.IsControl(r) && r != '\t') }) >= 0 {
		return fieldError(field, "%s cannot hold a control character such as a line break.", field)
	}
	return nil
}

// HashPassword derives a salted PBKDF2-HMAC-SHA256 hash encoded as
// pbkdf2-sha256$<iterations>$<salt_b64>$<key_b64>.
func HashPassword(password string, iterations int) (string, error) {
	if iterations <= 0 {
		iterations = DefaultIterations
	}
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyBytes)
	if err != nil {
		return "", fmt.Errorf("auth: derive key: %w", err)
	}
	return fmt.Sprintf("%s$%d$%s$%s",
		hashScheme,
		iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword compares password against an encoded hash in constant time.
func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != hashScheme {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

var dummySalt = []byte("mangest-dummy-salt")

// DummyVerify spends roughly the same work as a real password verification so
// login failures for unknown emails do not disclose account existence by timing.
func DummyVerify(password string, iterations int) {
	if iterations <= 0 {
		iterations = DefaultIterations
	}
	_, _ = pbkdf2.Key(sha256.New, password, dummySalt, iterations, keyBytes)
}
