package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"sync"

	"github.com/i-Naji/gramux/internal/engine"
)

// sealer hides what a cursor says from the caller that carries it. Its key
// lives as long as the process, and a cursor is good for one account.
type sealer struct {
	once sync.Once
	aead cipher.AEAD
}

func (s *sealer) key() cipher.AEAD {
	s.once.Do(func() {
		key := make([]byte, 32)
		_, _ = rand.Read(key) // it never fails
		block, err := aes.NewCipher(key)
		if err == nil {
			s.aead, err = cipher.NewGCMWithRandomNonce(block)
		}
		if err != nil {
			panic(err) // the length of the key is right
		}
	})
	return s.aead
}

func (s *sealer) seal(cursor string, a engine.Account) string {
	if cursor == "" {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(s.key().Seal(nil, nil, []byte(cursor), []byte(a.Tenant+"/"+a.User)))
}

func (s *sealer) open(sealed string, a engine.Account) (string, bool) {
	if sealed == "" {
		return "", true
	}
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil {
		return "", false
	}
	cursor, err := s.key().Open(nil, nil, raw, []byte(a.Tenant+"/"+a.User))
	return string(cursor), err == nil
}
