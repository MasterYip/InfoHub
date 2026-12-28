// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
//go:build windows

package ark

import (
	"encoding/base64"
	"errors"
	"math"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	cryptProtectUIForbidden = 0x1
	dpapiTokenDescription   = "Info Hub ARK inbox token"
)

var (
	modCrypt32             = syscall.NewLazyDLL("crypt32.dll")
	procCryptProtectData   = modCrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = modCrypt32.NewProc("CryptUnprotectData")
)

type dpapiDataBlob struct {
	cbData uint32
	pbData *byte
}

// DPAPIProtector encrypts ARK tokens with Windows DPAPI (current-user scope, no UI prompts).
// It matches the legacy Python format: {"format": "dpapi", "data": "<base64>"}.
// Unprotect also accepts legacy "plain" records so existing plaintext files can be migrated losslessly.
type DPAPIProtector struct{}

func defaultTokenProtector() TokenProtector {
	return DPAPIProtector{}
}

// Protect encrypts raw using CryptProtectData and returns format "dpapi" with base64 ciphertext.
func (DPAPIProtector) Protect(raw []byte) (string, string, error) {
	blob, err := dpapiProtectBytes(raw, dpapiTokenDescription)
	if err != nil {
		return "", "", err
	}
	return "dpapi", base64.StdEncoding.EncodeToString(blob), nil
}

// Unprotect decrypts "dpapi" records and accepts legacy "plain" records for lossless migration.
func (DPAPIProtector) Unprotect(format, data string) ([]byte, error) {
	switch format {
	case "dpapi":
		cipher, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
		if err != nil {
			return nil, errors.New("ark: invalid dpapi token encoding")
		}
		return dpapiUnprotectBytes(cipher)
	case "plain":
		return []byte(data), nil
	default:
		return nil, errors.New("ark: unsupported token format")
	}
}

func dpapiProtectBytes(raw []byte, description string) ([]byte, error) {
	if int64(len(raw)) > math.MaxUint32 {
		return nil, errors.New("ark: dpapi input too large")
	}
	var inBlob dpapiDataBlob
	if len(raw) > 0 {
		inBlob.cbData = uint32(len(raw))
		inBlob.pbData = &raw[0]
	}
	var descPtr *uint16
	if description != "" {
		var err error
		descPtr, err = syscall.UTF16PtrFromString(description)
		if err != nil {
			return nil, errors.New("ark: invalid dpapi description")
		}
	}
	var outBlob dpapiDataBlob
	r1, _, _ := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		uintptr(unsafe.Pointer(descPtr)),
		0,
		0,
		0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	runtime.KeepAlive(raw)
	runtime.KeepAlive(descPtr)
	if r1 == 0 {
		return nil, errors.New("ark: dpapi protect failed")
	}
	return copyAndFreeDPAPIBlob(&outBlob)
}

func dpapiUnprotectBytes(cipher []byte) ([]byte, error) {
	if len(cipher) == 0 {
		return nil, errors.New("ark: dpapi blob is empty")
	}
	if int64(len(cipher)) > math.MaxUint32 {
		return nil, errors.New("ark: dpapi blob too large")
	}
	inBlob := dpapiDataBlob{
		cbData: uint32(len(cipher)),
		pbData: &cipher[0],
	}
	var outBlob dpapiDataBlob
	r1, _, _ := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0,
		0,
		0,
		0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	runtime.KeepAlive(cipher)
	if r1 == 0 {
		return nil, errors.New("ark: dpapi unprotect failed")
	}
	return copyAndFreeDPAPIBlob(&outBlob)
}

func copyAndFreeDPAPIBlob(blob *dpapiDataBlob) ([]byte, error) {
	if blob.pbData != nil {
		defer func() {
			_, _ = syscall.LocalFree(syscall.Handle(unsafe.Pointer(blob.pbData)))
		}()
	}
	if blob.cbData == 0 {
		return []byte{}, nil
	}
	if blob.pbData == nil {
		return nil, errors.New("ark: dpapi returned empty buffer")
	}
	out := make([]byte, int(blob.cbData))
	copy(out, unsafe.Slice(blob.pbData, int(blob.cbData)))
	return out, nil
}
