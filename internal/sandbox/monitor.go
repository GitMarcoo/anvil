package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// InventoryEntry contains only public inventory fields, never sandbox secrets.
type InventoryEntry struct {
	Name       string   `json:"name"`
	Agent      string   `json:"agent"`
	Status     string   `json:"status"`
	Workspaces []string `json:"workspaces"`
	Ports      []string `json:"ports"`
}

type CommandRunner func(context.Context, ...string) ([]byte, error)

// boundedOutput keeps a misbehaving CLI from exhausting server memory.
type boundedOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *boundedOutput) Len() int       { return b.buffer.Len() }
func (b *boundedOutput) String() string { return b.buffer.String() }
func (b *boundedOutput) Bytes() []byte  { return b.buffer.Bytes() }

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (1 << 20) - b.Len()
	if len(p) > remaining {
		p = p[:remaining]
		b.overflow = true
	}
	_, _ = b.buffer.Write(p)
	return n, nil
}

func RunMonitorCommand(ctx context.Context, args ...string) ([]byte, error) {
	release, err := acquireCLI(ctx)
	if err != nil {
		return nil, fmt.Errorf("sandbox command timed out or was cancelled")
	}
	defer release()
	cmd := exec.CommandContext(ctx, "sbx", args...)
	var out, stderr boundedOutput
	cmd.Stdout, cmd.Stderr = &out, &stderr
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("sandbox command timed out or was cancelled")
	}
	if errors.Is(err, exec.ErrNotFound) {
		return nil, fmt.Errorf("sbx is not installed or not on the service PATH")
	}
	if out.overflow || stderr.overflow {
		return nil, fmt.Errorf("sandbox command output exceeded 1 MiB")
	}
	if err != nil {
		// Do not expose arbitrary CLI output, which may contain credentials or logs.
		if strings.Contains(strings.ToLower(out.String()+stderr.String()), "not authenticated") {
			return nil, fmt.Errorf("sbx is not authenticated; run sbx login as the Anvil service account")
		}
		return nil, fmt.Errorf("sbx command failed; check the sandbox daemon and service account")
	}
	return out.Bytes(), nil
}

func ReadInventory(ctx context.Context, run CommandRunner) ([]InventoryEntry, error) {
	data, err := run(ctx, "ls", "--json")
	if err != nil {
		return nil, err
	}
	return ParseInventory(data)
}

func ParseInventory(data []byte) ([]InventoryEntry, error) {
	type entry struct {
		Name           string          `json:"name"`
		Agent          string          `json:"agent"`
		Status         string          `json:"status"`
		Workspaces     []string        `json:"workspaces"`
		Workspace      string          `json:"workspace"`
		Ports          json.RawMessage `json:"ports"`
		PublishedPorts json.RawMessage `json:"publishedPorts"`
	}
	var rows []entry
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rows); err != nil {
			return nil, fmt.Errorf("unsupported sbx inventory JSON")
		}
	} else {
		var envelope struct {
			Sandboxes json.RawMessage `json:"sandboxes"`
		}
		if json.Unmarshal(trimmed, &envelope) != nil || len(envelope.Sandboxes) == 0 {
			return nil, fmt.Errorf("unsupported sbx inventory JSON")
		}
		if json.Unmarshal(envelope.Sandboxes, &rows) != nil {
			return nil, fmt.Errorf("unsupported sbx inventory JSON")
		}
	}
	result := make([]InventoryEntry, 0, len(rows))
	for _, row := range rows {
		if row.Name == "" {
			return nil, fmt.Errorf("sandbox inventory entry has no name")
		}
		if len(row.Workspaces) == 0 && row.Workspace != "" {
			row.Workspaces = []string{row.Workspace}
		}
		ports := inventoryPorts(row.Ports)
		if len(ports) == 0 {
			ports = inventoryPorts(row.PublishedPorts)
		}
		result = append(result, InventoryEntry{row.Name, row.Agent, row.Status, row.Workspaces, ports})
	}
	return result, nil
}

func inventoryPorts(raw json.RawMessage) []string {
	var ports []string
	if json.Unmarshal(raw, &ports) == nil {
		return ports
	}
	// Object-shaped port mappings vary between CLI versions. Only copy known fields.
	var mappings []struct {
		HostPort      int `json:"hostPort"`
		SandboxPort   int `json:"sandboxPort"`
		ContainerPort int `json:"containerPort"`
	}
	if json.Unmarshal(raw, &mappings) == nil {
		for _, p := range mappings {
			guest := p.SandboxPort
			if guest == 0 {
				guest = p.ContainerPort
			}
			if p.HostPort > 0 && guest > 0 {
				ports = append(ports, fmt.Sprintf("%d → %d", p.HostPort, guest))
			}
		}
	}
	return ports
}

var versionPattern = regexp.MustCompile(`\bv?\d+\.\d+\.\d+(?:[-+][a-zA-Z0-9.-]+)?\b`)

func MonitorVersion(ctx context.Context, run CommandRunner) string {
	data, err := run(ctx, "version")
	if err != nil {
		return ""
	}
	return versionPattern.FindString(string(data))
}

type DiagnosticSummary struct {
	Completed bool           `json:"completed"`
	Statuses  map[string]int `json:"statuses"`
	Message   string         `json:"message"`
}

// SummarizeDiagnostics intentionally omits logs, paths, environment and free text.
// Unknown schemas still report command completion without claiming checks passed.
func SummarizeDiagnostics(data []byte) (DiagnosticSummary, error) {
	var value any
	if json.Unmarshal(data, &value) != nil {
		return DiagnosticSummary{}, fmt.Errorf("unsupported sbx diagnostic JSON")
	}
	summary := DiagnosticSummary{Completed: true, Statuses: map[string]int{}, Message: "Diagnostic command completed. Full details remain available through sbx diagnose on the host; logs and environment are not exposed here."}
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for key, child := range x {
				if key == "status" || key == "result" {
					if text, ok := child.(string); ok {
						switch strings.ToLower(text) {
						case "ok", "pass", "passed", "fail", "failed", "warning", "warn", "error", "skipped":
							summary.Statuses[strings.ToLower(text)]++
						}
					}
				}
				visit(child)
			}
		case []any:
			for _, child := range x {
				visit(child)
			}
		}
	}
	visit(value)
	return summary, nil
}
