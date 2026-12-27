//go:build !openbsd && !linux

package main

import "errors"

// Portable unit tests exercise run directly. Never process data unconfined.
func confine() error { return errors.New("requires OpenBSD") }
