//go:build !windows

package main

// Development builds only: the shipped app is Windows, where DPAPI seals the key.
const vaultKeyBackend = "file"

func protectKey(key []byte) ([]byte, error)      { return append([]byte(nil), key...), nil }
func unprotectKey(sealed []byte) ([]byte, error) { return append([]byte(nil), sealed...), nil }
