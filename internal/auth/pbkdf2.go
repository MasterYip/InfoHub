// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
)

const (
	// PBKDF2Iterations matches infohub/apps/auth.py ITERATIONS.
	PBKDF2Iterations = 600_000
	// SaltBytes is the per-user random salt length in bytes.
	SaltBytes = 16
	// KeyBytes is the derived SHA-256 key length in bytes.
	KeyBytes = 32
)

var (
	dummySaltHex = hex.EncodeToString(make([]byte, SaltBytes))
	dummyHashHex = hex.EncodeToString(make([]byte, KeyBytes))
)

// PBKDF2SHA256 derives a key of length keyLen using RFC 2898 PBKDF2-HMAC-SHA256.
// Pure stdlib implementation requiring zero external dependencies.
func PBKDF2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	if iterations <= 0 || keyLen <= 0 {
		return nil
	}
	const hashLen = sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, numBlocks*hashLen)

	var blockBuf [4]byte
	var u [hashLen]byte
	var t [hashLen]byte
	mac := hmac.New(sha256.New, password)

	for block := 1; block <= numBlocks; block++ {
		mac.Reset()
		mac.Write(salt)
		binary.BigEndian.PutUint32(blockBuf[:], uint32(block))
		mac.Write(blockBuf[:])
		sum := mac.Sum(u[:0])
		copy(t[:], sum)

		for i := 2; i <= iterations; i++ {
			mac.Reset()
			mac.Write(u[:])
			mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t[:]...)
	}
	return out[:keyLen]
}

func randomSaltHex() (string, error) {
	b := make([]byte, SaltBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func pbkdf2Hex(password, saltHex string, iterations int) (string, error) {
	salt, err := hex.DecodeString(saltHex)
	if err != nil {
		return "", errors.New("auth: invalid salt encoding")
	}
	if iterations <= 0 {
		iterations = PBKDF2Iterations
	}
	return hex.EncodeToString(PBKDF2SHA256([]byte(password), salt, iterations, KeyBytes)), nil
}

func constantTimeEqualHex(a, b string) bool {
	return hmac.Equal([]byte(a), []byte(b))
}
