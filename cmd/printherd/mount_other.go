//go:build !linux

package main

import "errors"

// isMountPoint cannot tell off Linux; the library then trusts that -library-dir is mounted.
func isMountPoint(string) (bool, error) {
	return false, errors.New("mount check is only available on Linux")
}
