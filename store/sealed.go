package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Sealed encrypts everything written to an untrusted Store. The storage
// provider sees object sizes, how many there are, and device names, and
// nothing else: object names are keyed hashes and contents are AES-256-GCM.
// Encryption is deterministic per object, so writing the same object twice
// is still idempotent and identical objects still deduplicate.
type Sealed struct {
	S       Store
	encKey  []byte
	nameKey []byte
	aead    cipher.AEAD
}

type sealedConfig struct {
	V     int    `json:"v"`
	KDF   string `json:"kdf"`
	Iter  int    `json:"iter"`
	Salt  string `json:"salt"`
	Check string `json:"check"`
}

const sealedConfigKey = "config/seal"

var ErrWrongPassphrase = errors.New("store: wrong passphrase")

// OpenSealed derives the keys for s from a passphrase. The first device
// creates the parameters; every later one must present the same passphrase.
func OpenSealed(s Store, passphrase string) (*Sealed, error) {
	var cfg sealedConfig
	raw, err := s.Get(sealedConfigKey)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, err
		}
	case errors.Is(err, ErrNotFound):
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
		cfg = sealedConfig{V: 1, KDF: "pbkdf2-sha256", Iter: 600000, Salt: hex.EncodeToString(salt)}
	default:
		return nil, err
	}
	if cfg.V != 1 || cfg.KDF != "pbkdf2-sha256" {
		return nil, fmt.Errorf("store: unsupported seal parameters v=%d kdf=%s", cfg.V, cfg.KDF)
	}
	salt, err := hex.DecodeString(cfg.Salt)
	if err != nil {
		return nil, err
	}
	master, err := pbkdf2.Key(sha256.New, passphrase, salt, cfg.Iter, 32)
	if err != nil {
		return nil, err
	}
	sub := func(label string) []byte {
		m := hmac.New(sha256.New, master)
		m.Write([]byte(label))
		return m.Sum(nil)
	}
	sl := &Sealed{S: s, encKey: sub("weave enc v1"), nameKey: sub("weave name v1")}
	block, err := aes.NewCipher(sl.encKey)
	if err != nil {
		return nil, err
	}
	if sl.aead, err = cipher.NewGCM(block); err != nil {
		return nil, err
	}
	check := hex.EncodeToString(sub("weave check v1"))
	if cfg.Check == "" {
		cfg.Check = check
		out, _ := json.Marshal(cfg)
		if err := s.Put(sealedConfigKey, out); err != nil {
			return nil, err
		}
	} else if !hmac.Equal([]byte(cfg.Check), []byte(check)) {
		return nil, ErrWrongPassphrase
	}
	return sl, nil
}

// name hides object names. Other keys (head pointers: device and generation)
// stay readable so they can be listed in order.
func (s *Sealed) name(key string) string {
	if !strings.HasPrefix(key, "o/") {
		return key
	}
	m := hmac.New(sha256.New, s.nameKey)
	m.Write([]byte(key))
	h := hex.EncodeToString(m.Sum(nil))
	return "o/" + h[:2] + "/" + h
}

// nonce is derived from the key name and the content, so sealing is
// deterministic, yet two different contents can never share a nonce.
func (s *Sealed) nonce(key string, data []byte) []byte {
	sum := sha256.Sum256(data)
	m := hmac.New(sha256.New, s.nameKey)
	m.Write([]byte("nonce\x00" + key + "\x00"))
	m.Write(sum[:])
	return m.Sum(nil)[:s.aead.NonceSize()]
}

func (s *Sealed) Put(key string, data []byte) error {
	// The key is bound as associated data: a provider cannot swap two
	// objects, or replay an old head pointer under a newer name.
	nonce := s.nonce(key, data)
	return s.S.Put(s.name(key), s.aead.Seal(nonce, nonce, data, []byte(key)))
}

func (s *Sealed) Get(key string) ([]byte, error) {
	ct, err := s.S.Get(s.name(key))
	if err != nil {
		return nil, err
	}
	n := s.aead.NonceSize()
	if len(ct) < n {
		return nil, fmt.Errorf("store: %s failed authentication", key)
	}
	pt, err := s.aead.Open(nil, ct[:n], ct[n:], []byte(key))
	if err != nil {
		return nil, fmt.Errorf("store: %s failed authentication", key)
	}
	if pt == nil {
		pt = []byte{}
	}
	return pt, nil
}

func (s *Sealed) Has(key string) (bool, error) { return s.S.Has(s.name(key)) }
func (s *Sealed) Delete(key string) error      { return s.S.Delete(s.name(key)) }

// List works for readable prefixes only (head pointers); object names cannot
// be listed back.
func (s *Sealed) List(prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, "o/") {
		return nil, errors.New("store: sealed objects cannot be listed by name")
	}
	keys, err := s.S.List(prefix)
	if err != nil {
		return nil, err
	}
	out := keys[:0]
	for _, k := range keys {
		if !strings.HasPrefix(k, "o/") && k != sealedConfigKey {
			out = append(out, k)
		}
	}
	return out, nil
}
