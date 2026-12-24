//go:build !linux && !darwin && !freebsd && !windows

package library

import "errors"

func diskUsage(dir string) (used, free, total uint64, err error) {
	return 0, 0, 0, errors.New("disk usage not supported on this platform")
}
