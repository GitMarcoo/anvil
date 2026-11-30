package server

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"anvil/internal/sandbox"
)

// Walking workspaces and exec'ing into every sandbox is too slow for each
// System refresh, so storage is measured in the background at most this often.
const sandboxStorageInterval = 5 * time.Minute

type sandboxStorage struct {
	WorkspaceBytes *uint64   `json:"workspaceBytes,omitempty"`
	DiskUsedBytes  *uint64   `json:"diskUsedBytes,omitempty"`
	DiskTotalBytes *uint64   `json:"diskTotalBytes,omitempty"`
	CheckedAt      time.Time `json:"checkedAt"`
}

// storageRoots are the folders Anvil keeps workspaces in. The inventory can
// name any host path, and Anvil only walks paths inside these.
func storageRoots() []string {
	var roots []string
	for _, root := range []string{os.Getenv("ANVIL_WORKSPACE_ROOT"), "/var/lib/anvil/workspaces"} {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		if abs, err := filepath.Abs(root); err == nil {
			roots = append(roots, abs)
		}
	}
	return roots
}

func insideRoot(path string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// directorySize adds up the files under path without following symlinks,
// skipping what it cannot read.
func directorySize(ctx context.Context, path string) (uint64, error) {
	var total uint64
	err := filepath.WalkDir(path, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			if current == path {
				return err
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				total += uint64(info.Size())
			}
		}
		return nil
	})
	return total, err
}

func (s *Server) collectSandboxStorage(ctx context.Context, rows []sandbox.InventoryEntry) map[string]sandboxStorage {
	roots := storageRoots()
	result := make(map[string]sandboxStorage, len(rows))
	for _, row := range rows {
		var item sandboxStorage
		var workspace uint64
		measured := false
		for _, path := range row.Workspaces {
			path, err := filepath.Abs(path)
			if err != nil || !insideRoot(path, roots) {
				continue
			}
			if size, err := directorySize(ctx, path); err == nil {
				workspace += size
				measured = true
			}
		}
		if measured {
			item.WorkspaceBytes = &workspace
		}
		if strings.EqualFold(row.Status, "running") {
			execCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if usage, err := sandbox.ReadDiskUsage(execCtx, s.monitorRunner(), row.Name); err == nil {
				item.DiskUsedBytes, item.DiskTotalBytes = &usage.Used, &usage.Total
			}
			cancel()
		}
		item.CheckedAt = time.Now().UTC()
		result[row.Name] = item
	}
	return result
}

// refreshStorage starts a background measurement when the last one is old.
func (s *Server) refreshStorage(rows []sandbox.InventoryEntry) {
	s.storageMu.Lock()
	defer s.storageMu.Unlock()
	if s.storageRunning || time.Since(s.storageCheckedAt) < sandboxStorageInterval {
		return
	}
	s.storageRunning = true
	collect := s.systemStorage
	if collect == nil {
		collect = s.collectSandboxStorage
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		result := collect(ctx, rows)
		s.storageMu.Lock()
		s.storage, s.storageCheckedAt, s.storageRunning = result, time.Now(), false
		s.storageMu.Unlock()
	}()
}

func (s *Server) storageSnapshot() map[string]sandboxStorage {
	s.storageMu.Lock()
	defer s.storageMu.Unlock()
	return s.storage
}
