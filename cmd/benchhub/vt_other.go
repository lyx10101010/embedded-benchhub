//go:build !windows

package main

// enableVT is needed on Windows only.
func enableVT() {}
