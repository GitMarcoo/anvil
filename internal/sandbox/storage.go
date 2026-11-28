package sandbox

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// DiskUsage is a sandbox VM's root filesystem as df inside the sandbox reports
// it: images, installed tools and caches, but not the mounted workspace.
type DiskUsage struct {
	Used  uint64
	Total uint64
}

// ReadDiskUsage runs df in a running sandbox. sbx may start a stopped sandbox
// to exec into it, so only call this for running ones.
func ReadDiskUsage(ctx context.Context, run CommandRunner, name string) (DiskUsage, error) {
	data, err := run(ctx, "exec", name, "--", "df", "-Pk", "/")
	if err != nil {
		return DiskUsage{}, err
	}
	return ParseDiskUsage(data)
}

// ParseDiskUsage reads POSIX `df -Pk` output: a header, then
// filesystem, 1024-blocks, used, available, capacity, mount point.
func ParseDiskUsage(data []byte) (DiskUsage, error) {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 {
		return DiskUsage{}, fmt.Errorf("unsupported df output")
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return DiskUsage{}, fmt.Errorf("unsupported df output")
	}
	total, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return DiskUsage{}, fmt.Errorf("unsupported df output")
	}
	used, err := strconv.ParseUint(fields[2], 10, 64)
	if err != nil {
		return DiskUsage{}, fmt.Errorf("unsupported df output")
	}
	return DiskUsage{Used: used * 1024, Total: total * 1024}, nil
}
