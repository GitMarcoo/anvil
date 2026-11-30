package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"anvil/internal/sandbox"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/mem"
)

const systemRefreshInterval = 15 * time.Second

type hostStats struct {
	OS              string   `json:"os"`
	CPUs            int      `json:"cpus"`
	CPUPercent      *float64 `json:"cpuPercent,omitempty"`
	MemoryTotal     uint64   `json:"memoryTotal"`
	MemoryAvailable uint64   `json:"memoryAvailable"`
	SwapTotal       uint64   `json:"swapTotal"`
	SwapUsed        uint64   `json:"swapUsed"`
	DiskPath        string   `json:"diskPath"`
	DiskTotal       uint64   `json:"diskTotal"`
	DiskAvailable   uint64   `json:"diskAvailable"`
	Errors          []string `json:"errors"`
}

type systemSandbox struct {
	sandbox.InventoryEntry
	SessionID    string          `json:"sessionId,omitempty"`
	OwnerName    string          `json:"ownerName,omitempty"`
	Mine         bool            `json:"mine"`
	SessionTitle string          `json:"sessionTitle,omitempty"`
	SessionRepo  string          `json:"sessionRepo,omitempty"`
	TaskID       string          `json:"taskId,omitempty"`
	Storage      *sandboxStorage `json:"storage,omitempty"`
}

type systemSnapshot struct {
	CollectedAt          time.Time       `json:"collectedAt"`
	InventoryCollectedAt *time.Time      `json:"inventoryCollectedAt,omitempty"`
	Host                 hostStats       `json:"host"`
	Version              string          `json:"version,omitempty"`
	SandboxError         string          `json:"sandboxError,omitempty"`
	Sandboxes            []systemSandbox `json:"sandboxes"`
	GrafanaURL           string          `json:"grafanaUrl,omitempty"`
	versionCheckedAt     time.Time
}

// The sbx version only changes on upgrade, and each query costs an sbx process.
const systemVersionRefreshInterval = 10 * time.Minute

func safeGrafanaURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.String()
}

func collectHostStats(ctx context.Context) hostStats {
	h := hostStats{OS: runtime.GOOS, CPUs: runtime.NumCPU(), Errors: []string{}}
	if values, err := cpu.PercentWithContext(ctx, 200*time.Millisecond, false); err == nil && len(values) > 0 {
		h.CPUPercent = &values[0]
	} else {
		h.Errors = append(h.Errors, "CPU usage unavailable")
	}
	if v, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		h.MemoryTotal, h.MemoryAvailable = v.Total, v.Available
	} else {
		h.Errors = append(h.Errors, "Memory usage unavailable")
	}
	if v, err := mem.SwapMemoryWithContext(ctx); err == nil {
		h.SwapTotal, h.SwapUsed = v.Total, v.Used
	} else {
		h.Errors = append(h.Errors, "Swap usage unavailable")
	}
	h.DiskPath = strings.TrimSpace(os.Getenv("ANVIL_WORKSPACE_ROOT"))
	if h.DiskPath == "" {
		h.DiskPath = os.TempDir()
	}
	if path, err := filepath.Abs(h.DiskPath); err == nil {
		h.DiskPath = path
	}
	if v, err := disk.UsageWithContext(ctx, h.DiskPath); err == nil {
		h.DiskTotal, h.DiskAvailable = v.Total, v.Free
	} else {
		h.Errors = append(h.Errors, "Workspace filesystem usage unavailable; check ANVIL_WORKSPACE_ROOT")
	}
	return h
}

func (s *Server) monitorRunner() sandbox.CommandRunner {
	if s.systemCommand != nil {
		return s.systemCommand
	}
	return sandbox.RunMonitorCommand
}

func (s *Server) getSystem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.systemMu.Lock()
	defer s.systemMu.Unlock()
	if s.systemCache == nil || time.Since(s.systemCache.CollectedAt) >= systemRefreshInterval {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		collector := s.systemHost
		if collector == nil {
			collector = collectHostStats
		}
		next := &systemSnapshot{Host: collector(ctx), Sandboxes: []systemSandbox{}, GrafanaURL: safeGrafanaURL(os.Getenv("ANVIL_GRAFANA_URL"))}
		if s.systemCache != nil && s.systemCache.Version != "" && time.Since(s.systemCache.versionCheckedAt) < systemVersionRefreshInterval {
			next.Version, next.versionCheckedAt = s.systemCache.Version, s.systemCache.versionCheckedAt
		} else {
			next.Version, next.versionCheckedAt = sandbox.MonitorVersion(ctx, s.monitorRunner()), time.Now()
		}
		rows, err := sandbox.ReadInventory(ctx, s.monitorRunner())
		if err != nil {
			next.SandboxError = err.Error()
			if s.systemCache != nil {
				next.Sandboxes = s.systemCache.Sandboxes
				next.InventoryCollectedAt = s.systemCache.InventoryCollectedAt
				if next.Version == "" {
					next.Version = s.systemCache.Version
				}
			}
		} else {
			now := time.Now().UTC()
			next.InventoryCollectedAt = &now
			for _, row := range rows {
				next.Sandboxes = append(next.Sandboxes, systemSandbox{InventoryEntry: row})
			}
			s.refreshStorage(rows)
		}
		next.CollectedAt = time.Now().UTC()
		s.systemCache = next
	}
	// Ownership can change independently of the cached CLI snapshot.
	result := *s.systemCache
	all := append([]systemSandbox{}, result.Sandboxes...)
	result.Sandboxes = make([]systemSandbox, 0, len(all))
	owners := s.userNames(r)
	isAdmin := !s.authEnabled() || UserFrom(r.Context()).IsAdmin()
	storage := s.storageSnapshot()
	s.mu.RLock()
	for _, row := range all {
		row.SessionID, row.SessionTitle, row.SessionRepo, row.TaskID, row.OwnerName, row.Mine = "", "", "", "", "", false
		row.Storage = nil
		if item, ok := storage[row.Name]; ok {
			row.Storage = &item
		}
		owner, known := "", false
		for _, session := range s.sessions {
			if session.Sandbox != nil && session.Sandbox.Name == row.Name {
				owner, known = session.OwnerID, true
				row.SessionID, row.SessionTitle, row.SessionRepo = session.ID, session.Title, session.RepositoryURL
				break
			}
		}
		for _, task := range s.tasks {
			if task.Sandbox != nil && task.Sandbox.Name == row.Name {
				if !known {
					owner, known = task.OwnerID, true
				}
				row.TaskID = task.ID
				break
			}
		}
		row.Mine = s.canSee(r, owner) && (owner != "" || !s.authEnabled())
		if !row.Mine {
			// Other people's sandboxes: admins see who and how much, never what.
			if !isAdmin {
				continue
			}
			row.SessionID, row.SessionTitle, row.SessionRepo, row.TaskID = "", "", "", ""
			row.OwnerName = owners[owner]
			if row.OwnerName == "" {
				row.OwnerName = "Unknown"
			}
		}
		result.Sandboxes = append(result.Sandboxes, row)
	}
	s.mu.RUnlock()
	sort.Slice(result.Sandboxes, func(i, j int) bool { return result.Sandboxes[i].Name < result.Sandboxes[j].Name })
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) diagnoseSystem(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !s.diagnoseMu.TryLock() {
		writeError(w, http.StatusTooManyRequests, "diagnostics already running")
		return
	}
	defer s.diagnoseMu.Unlock()
	if time.Since(s.lastDiagnose) < systemRefreshInterval {
		w.Header().Set("Retry-After", "15")
		writeError(w, http.StatusTooManyRequests, "wait 15 seconds between diagnostic checks")
		return
	}
	s.lastDiagnose = time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	data, err := s.monitorRunner()(ctx, "diagnose", "--output", "json")
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	summary, err := sandbox.SummarizeDiagnostics(data)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}
