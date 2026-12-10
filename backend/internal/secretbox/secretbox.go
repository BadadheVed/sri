// Package secretbox encrypts credentials at rest with AES-256-GCM. The
// credential's name is bound in as additional authenticated data, so a
// ciphertext copied onto another credential's row will not open.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"unicode/utf8"
)

// CurrentKeyVersion is stored beside every ciphertext. There is one key
// today; the column exists so a rotation can tell old rows from new.
const CurrentKeyVersion = 1

const keySize = 32

// ErrDecrypt is the only error Open returns. A wrong key, wrong version,
// wrong name and tampered data are deliberately indistinguishable.
var ErrDecrypt = errors.New("secretbox: cannot decrypt")

type Box struct {
	aead    cipher.AEAD
	version int
}

// New takes the key as standard base64 of exactly 32 bytes. Its errors never
// contain the key, nor anything derived from it.
func New(keyB64 string) (*Box, error) {
	key, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil {
		return nil, errors.New("secretbox: key must be standard base64 (generate one with: openssl rand -base64 32)")
	}
	if len(key) != keySize {
		return nil, errors.New("secretbox: key must decode to exactly 32 bytes (generate one with: openssl rand -base64 32)")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("secretbox: cannot initialise cipher")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errors.New("secretbox: cannot initialise cipher")
	}
	return &Box{aead: aead, version: CurrentKeyVersion}, nil
}

// Seal encrypts plaintext under a fresh random nonce, with name as AAD.
func (b *Box) Seal(name string, plaintext []byte) (ciphertext, nonce []byte, keyVersion int, err error) {
	if name == "" {
		return nil, nil, 0, errors.New("secretbox: credential name is required")
	}
	nonce = make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, 0, errors.New("secretbox: cannot generate nonce")
	}
	return b.aead.Seal(nil, nonce, plaintext, []byte(name)), nonce, b.version, nil
}

func (b *Box) Open(name string, ciphertext, nonce []byte, keyVersion int) ([]byte, error) {
	// The nonce length check matters: GCM panics on a wrong-size nonce, and
	// this value comes from a database row.
	if keyVersion != b.version || len(nonce) != b.aead.NonceSize() {
		return nil, ErrDecrypt
	}
	plain, err := b.aead.Open(nil, nonce, ciphertext, []byte(name))
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

// Last4 returns the final four characters of secret, but only when the secret
// is long enough (12+) that four characters give away little of it.
func Last4(secret string) string {
	if utf8.RuneCountInString(secret) < 12 {
		return ""
	}
	r := []rune(secret)
	return string(r[len(r)-4:])
}
