// Package credentials manages encrypted project credentials and validates SSH keys.
package credentials

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// ValidateSSHPrivateKey parses an unencrypted OpenSSH or PEM SSH private key
// and returns its OpenSSH SHA256 fingerprint (e.g. "SHA256:...").
// Encrypted/passphrased keys and public keys are rejected.
func ValidateSSHPrivateKey(raw string) (string, error) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	trimmed := strings.TrimSpace(normalized)
	if trimmed == "" {
		return "", &FieldError{Field: "value", Message: "Paste an SSH private key."}
	}
	block, rest := pem.Decode([]byte(trimmed))
	if block == nil {
		return "", &FieldError{Field: "value", Message: "This does not look like an SSH private key. Paste a PEM or OpenSSH private key block."}
	}
	if len(bytes.TrimSpace(rest)) > 0 {
		return "", &FieldError{Field: "value", Message: "Paste only one SSH private key."}
	}
	if strings.Contains(strings.ToUpper(block.Headers["Proc-Type"]), "ENCRYPTED") || block.Type == "ENCRYPTED PRIVATE KEY" {
		return "", &FieldError{Field: "value", Message: "Encrypted SSH keys with a passphrase are not supported. Use an unencrypted deploy key."}
	}

	switch block.Type {
	case "OPENSSH PRIVATE KEY":
		fp, err := parseOpenSSHPrivateKey(block.Bytes)
		if err != nil {
			var fe *FieldError
			if errors.As(err, &fe) {
				return "", err
			}
			return "", &FieldError{Field: "value", Message: fmt.Sprintf("Cannot read OpenSSH private key: %v.", err)}
		}
		return fp, nil
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return "", &FieldError{Field: "value", Message: fmt.Sprintf("Cannot read RSA private key: %v.", err)}
		}
		return fingerprintFromPublic(&key.PublicKey)
	case "EC PRIVATE KEY":
		key, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return "", &FieldError{Field: "value", Message: fmt.Sprintf("Cannot read EC private key: %v.", err)}
		}
		return fingerprintFromPublic(&key.PublicKey)
	case "PRIVATE KEY":
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return "", &FieldError{Field: "value", Message: fmt.Sprintf("Cannot read PKCS#8 private key: %v.", err)}
		}
		switch k := key.(type) {
		case *rsa.PrivateKey:
			return fingerprintFromPublic(&k.PublicKey)
		case *ecdsa.PrivateKey:
			return fingerprintFromPublic(&k.PublicKey)
		case ed25519.PrivateKey:
			return fingerprintFromPublic(k.Public())
		default:
			return "", &FieldError{Field: "value", Message: fmt.Sprintf("Unsupported SSH private key type %T.", key)}
		}
	default:
		return "", &FieldError{Field: "value", Message: fmt.Sprintf("Expected an SSH private key, got %q.", block.Type)}
	}
}

func normalizeSSHKey(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.TrimSpace(s)
	return s + "\n"
}

func parseOpenSSHPrivateKey(data []byte) (string, error) {
	const magic = "openssh-key-v1\x00"
	if !bytes.HasPrefix(data, []byte(magic)) {
		return "", errors.New("missing openssh-key-v1 header")
	}
	cur := data[len(magic):]

	cipherName, cur, err := readSSHString(cur)
	if err != nil {
		return "", fmt.Errorf("read ciphername: %w", err)
	}
	kdfName, cur, err := readSSHString(cur)
	if err != nil {
		return "", fmt.Errorf("read kdfname: %w", err)
	}
	_, cur, err = readSSHString(cur) // kdfoptions
	if err != nil {
		return "", fmt.Errorf("read kdfoptions: %w", err)
	}
	if string(cipherName) != "none" || string(kdfName) != "none" {
		return "", &FieldError{Field: "value", Message: "Encrypted SSH keys with a passphrase are not supported. Use an unencrypted deploy key."}
	}

	numKeys, cur, err := readUint32(cur)
	if err != nil {
		return "", fmt.Errorf("read key count: %w", err)
	}
	if numKeys != 1 {
		return "", fmt.Errorf("expected 1 key, got %d", numKeys)
	}
	pubBlob, cur, err := readSSHString(cur)
	if err != nil {
		return "", fmt.Errorf("read public key: %w", err)
	}
	privBlob, cur, err := readSSHString(cur)
	if err != nil {
		return "", fmt.Errorf("read private section: %w", err)
	}
	if len(cur) != 0 {
		return "", errors.New("unexpected trailing data")
	}
	if err := validateOpenSSHPrivateBlob(privBlob, pubBlob); err != nil {
		return "", err
	}
	return sha256Fingerprint(pubBlob), nil
}

func validateOpenSSHPrivateBlob(privBlob, pubBlob []byte) error {
	c1, cur, err := readUint32(privBlob)
	if err != nil {
		return fmt.Errorf("read checkint1: %w", err)
	}
	c2, cur, err := readUint32(cur)
	if err != nil {
		return fmt.Errorf("read checkint2: %w", err)
	}
	if c1 != c2 {
		return errors.New("checkints do not match")
	}
	keyTypeBytes, cur, err := readSSHString(cur)
	if err != nil {
		return fmt.Errorf("read private key type: %w", err)
	}
	pubKeyType, _, err := readSSHString(pubBlob)
	if err != nil {
		return fmt.Errorf("read public key type: %w", err)
	}
	if string(keyTypeBytes) != string(pubKeyType) {
		return errors.New("public and private key types differ")
	}

	switch string(keyTypeBytes) {
	case "ssh-ed25519":
		pub, rest, err := readSSHString(cur)
		if err != nil {
			return fmt.Errorf("read ed25519 public bytes: %w", err)
		}
		priv, rest, err := readSSHString(rest)
		if err != nil {
			return fmt.Errorf("read ed25519 private bytes: %w", err)
		}
		if len(pub) != ed25519.PublicKeySize || len(priv) != ed25519.PrivateKeySize {
			return errors.New("invalid ed25519 key length")
		}
		if !bytes.Equal(priv[32:], pub) {
			return errors.New("ed25519 public/private mismatch")
		}
		cur = rest
	case "ssh-rsa":
		for _, label := range []string{"n", "e", "d", "iqmp", "p", "q"} {
			v, rest, err := readSSHString(cur)
			if err != nil {
				return fmt.Errorf("read rsa %s: %w", label, err)
			}
			if len(v) == 0 {
				return fmt.Errorf("empty rsa %s", label)
			}
			cur = rest
		}
	case "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521":
		for _, label := range []string{"curve", "point", "scalar"} {
			v, rest, err := readSSHString(cur)
			if err != nil {
				return fmt.Errorf("read ecdsa %s: %w", label, err)
			}
			if len(v) == 0 {
				return fmt.Errorf("empty ecdsa %s", label)
			}
			cur = rest
		}
	default:
		return fmt.Errorf("unsupported OpenSSH key type %q", string(keyTypeBytes))
	}

	// Comment and OpenSSH deterministic padding (1, 2, 3, ...).
	_, cur, err = readSSHString(cur)
	if err != nil {
		return fmt.Errorf("read key comment: %w", err)
	}
	for i, b := range cur {
		if b != byte(i+1) {
			return errors.New("invalid OpenSSH padding")
		}
	}
	return nil
}

func fingerprintFromPublic(pub any) (string, error) {
	var buf bytes.Buffer
	switch k := pub.(type) {
	case *rsa.PublicKey:
		writeSSHString(&buf, []byte("ssh-rsa"))
		writeSSHMPInt(&buf, big.NewInt(int64(k.E)))
		writeSSHMPInt(&buf, k.N)
	case ed25519.PublicKey:
		writeSSHString(&buf, []byte("ssh-ed25519"))
		writeSSHString(&buf, k)
	case *ecdsa.PrivateKey:
		return fingerprintFromPublic(&k.PublicKey)
	case *ecdsa.PublicKey:
		ecdhKey, err := k.ECDH()
		if err != nil {
			return "", fmt.Errorf("encode ecdsa public key: %w", err)
		}
		var curve string
		switch k.Curve.Params().BitSize {
		case 256:
			curve = "nistp256"
		case 384:
			curve = "nistp384"
		case 521:
			curve = "nistp521"
		default:
			return "", fmt.Errorf("unsupported ECDSA curve size %d", k.Curve.Params().BitSize)
		}
		writeSSHString(&buf, []byte("ecdsa-sha2-"+curve))
		writeSSHString(&buf, []byte(curve))
		writeSSHString(&buf, ecdhKey.Bytes())
	default:
		return "", fmt.Errorf("unsupported public key type %T", pub)
	}
	return sha256Fingerprint(buf.Bytes()), nil
}

func sha256Fingerprint(pubBlob []byte) string {
	sum := sha256.Sum256(pubBlob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func readUint32(b []byte) (uint32, []byte, error) {
	if len(b) < 4 {
		return 0, nil, errors.New("unexpected end of key data")
	}
	return binary.BigEndian.Uint32(b[:4]), b[4:], nil
}

func readSSHString(b []byte) ([]byte, []byte, error) {
	n, rest, err := readUint32(b)
	if err != nil {
		return nil, nil, err
	}
	if uint64(len(rest)) < uint64(n) {
		return nil, nil, errors.New("truncated SSH field")
	}
	return rest[:n], rest[n:], nil
}

func writeSSHString(buf *bytes.Buffer, b []byte) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(b)))
	buf.Write(lenBuf[:])
	buf.Write(b)
}

func writeSSHMPInt(buf *bytes.Buffer, v *big.Int) {
	if v == nil || v.Sign() == 0 {
		writeSSHString(buf, nil)
		return
	}
	raw := v.Bytes()
	if raw[0]&0x80 != 0 {
		padded := make([]byte, len(raw)+1)
		copy(padded[1:], raw)
		writeSSHString(buf, padded)
		return
	}
	writeSSHString(buf, raw)
}
