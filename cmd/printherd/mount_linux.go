package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// isMountPoint reports whether dir is the root of a mounted file system:
// it is on a different device from its parent, or it is "/".
func isMountPoint(dir string) (bool, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return false, err
	}
	pfi, err := os.Stat(filepath.Dir(abs))
	if err != nil {
		return false, err
	}
	st, ok1 := fi.Sys().(*syscall.Stat_t)
	pst, ok2 := pfi.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false, errors.New("no device numbers")
	}
	return st.Dev != pst.Dev || st.Ino == pst.Ino, nil
}
