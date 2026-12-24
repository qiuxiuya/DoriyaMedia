package bangumi

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	encryptedPrefix = "v1:"
	// tokenKeyFile lives beside the database in the data directory. Keeping the
	// key there (instead of deriving it from config.json's secret) means
	// restarting the server, regenerating config.json or changing its secret
	// does not orphan every viewer's stored Bangumi token.
	tokenKeyFile = "bangumi.key"
	tokenKeySize = 32
)

// encryptTokenWithKey keeps personal access tokens out of plaintext SQLite
// files and backups.
func encryptTokenWithKey(key []byte, userID int64, token string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", fmt.Errorf("令牌为空")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(token), tokenAAD(userID))
	return encryptedPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func decryptTokenWithKey(key []byte, userID int64, encoded string) (string, error) {
	if !strings.HasPrefix(encoded, encryptedPrefix) {
		return "", fmt.Errorf("令牌存储格式未知")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(encoded, encryptedPrefix))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", fmt.Errorf("令牌存储数据不完整")
	}
	nonce, sealed := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, sealed, tokenAAD(userID))
	if err != nil {
		return "", fmt.Errorf("无法解密 Bangumi 令牌(密钥已变更)")
	}
	return string(plain), nil
}

// Binding the ciphertext to the Doriya user prevents a copied database row from
// being reassigned to another account.
func tokenAAD(userID int64) []byte {
	return []byte("doriyamedia:bangumi:" + strconv.FormatInt(userID, 10))
}

// tokenKey is the legacy key derivation from config.json's secret. It is kept
// so existing databases can be decrypted once and re-encrypted with the key
// file during migration.
func tokenKey(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// userTokenKey returns the per-install key used to encrypt Bangumi tokens.
// When the data directory is unavailable it falls back to the old
// config-secret derivation instead of failing authentication outright.
func (s *Service) userTokenKey() []byte {
	s.tokenKeyOnce.Do(func() {
		var dir string
		if s.Cfg != nil && strings.TrimSpace(s.Cfg.DataDir) != "" {
			dir = s.Cfg.Abs()
		}
		if key := loadOrCreateTokenKey(dir); len(key) == tokenKeySize {
			s.tokenKeyRaw = key
			return
		}
		secret := ""
		if s.Cfg != nil {
			secret = s.Cfg.Secret
		}
		s.tokenKeyRaw = tokenKey(secret)
	})
	return s.tokenKeyRaw
}

func (s *Service) encryptUserToken(userID int64, token string) (string, error) {
	return encryptTokenWithKey(s.userTokenKey(), userID, token)
}

// decryptUserToken tries the data-dir key first, then the legacy config-secret
// key. legacy reports that the token still needs to be re-encrypted with the
// current key so it survives future config changes.
func (s *Service) decryptUserToken(userID int64, encoded string) (token string, legacy bool, err error) {
	token, err = decryptTokenWithKey(s.userTokenKey(), userID, encoded)
	if err == nil {
		return token, false, nil
	}
	if s.Cfg != nil {
		if old, oldErr := decryptTokenWithKey(tokenKey(s.Cfg.Secret), userID, encoded); oldErr == nil {
			return old, true, nil
		}
	}
	return "", false, err
}

func loadOrCreateTokenKey(dir string) []byte {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	path := filepath.Join(dir, tokenKeyFile)
	if key, ok := readTokenKeyFile(path); ok {
		return key
	}
	if _, err := os.Stat(path); err == nil {
		// The file exists but is unreadable or corrupt. Never overwrite it: that
		// would permanently orphan every token encrypted with it.
		return nil
	}
	key := make([]byte, tokenKeySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			if existing, ok := readTokenKeyFile(path); ok {
				return existing
			}
		}
		return nil
	}
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return nil
	}
	return key
}

func readTokenKeyFile(path string) ([]byte, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) != tokenKeySize {
		return nil, false
	}
	return raw, true
}
