//go:build !windows

package core

// Elsewhere the key file relies on its permissions: only the owner can read it.

func protect(b []byte) ([]byte, error)   { return b, nil }
func unprotect(b []byte) ([]byte, error) { return b, nil }
