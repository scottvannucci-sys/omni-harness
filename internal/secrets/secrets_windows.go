//go:build windows

// Package secrets resolves API keys from the Windows Credential Manager
// (v1.1 secret hygiene): keys stop living in plaintext config; the config
// holds a *reference* (the credential name) instead. Read via CredReadW
// through stdlib syscalls — the zero-dependency principle holds.
package secrets

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

var (
	modadvapi32  = syscall.NewLazyDLL("advapi32.dll")
	procCredRead = modadvapi32.NewProc("CredReadW")
	procCredFree = modadvapi32.NewProc("CredFree")
)

type credBlob struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        syscall.Filetime
	CredentialBlobSize uint32
	_                  uint32 // padding (natural 8-byte alignment of the pointer field)
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

// Read returns the secret stored under a Generic credential name.
// Create it with: cmdkey /generic:omni:openai /user:whatever /pass:sk-...
func Read(name string) (string, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return "", err
	}
	var credPtr unsafe.Pointer
	// signature: CredReadW(TargetName, Type=CRED_TYPE_GENERIC(1), Flags=0, *Credentials)
	r1, _, callErr := procCredRead.Call(
		uintptr(unsafe.Pointer(namePtr)),
		1,
		0,
		uintptr(unsafe.Pointer(&credPtr)),
	)
	if r1 == 0 {
		return "", fmt.Errorf("credential %q not found in the Windows Credential Manager — create it with: cmdkey /generic:%s /user:anything /pass:YOUR-KEY (%v)", name, name, callErr)
	}
	// CredRead allocates the Credential struct with the credential heap;
	// Windows requires CredFree (LocalFree is the wrong deallocator here).
	defer procCredFree.Call(uintptr(credPtr))

	c := (*credBlob)(credPtr)
	if c.CredentialBlobSize == 0 {
		return "", fmt.Errorf("credential %q exists but holds no secret blob", name)
	}
	// CredentialBlob points into a C-allocated buffer; copy it into Go
	// memory immediately (one boundary conversion, then plain Go values).
	blobStart := (*byte)(c.CredentialBlob)
	src := unsafe.Slice(blobStart, int(c.CredentialBlobSize))
	blob := make([]byte, len(src))
	copy(blob, src)
	if len(blob) >= 2 && blob[1] == 0 && blob[0] != 0 {
		// UTF-16LE (cmdkey-created)
		u16 := make([]uint16, len(blob)/2)
		for i := range u16 {
			u16[i] = uint16(blob[2*i]) | uint16(blob[2*i+1])<<8
		}
		return strings.TrimSpace(syscall.UTF16ToString(u16)), nil
	}
	return strings.TrimSpace(string(blob)), nil
}
