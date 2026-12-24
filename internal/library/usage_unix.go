//go:build linux || darwin || freebsd

package library

import "syscall"

func diskUsage(dir string) (used, free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, 0, err
	}
	bs := uint64(st.Bsize)
	total = uint64(st.Blocks) * bs
	free = uint64(st.Bavail) * bs
	used = total - uint64(st.Bfree)*bs
	return used, free, total, nil
}
