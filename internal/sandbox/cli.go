package sandbox

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// maxConcurrentCLI bounds short-lived sbx management commands (create, rm,
// ports, ls, ...). Each sbx process is large and waits on a cross-process
// Docker Hub refresh lock, so unbounded fan-out (for example deleting many
// sessions at once) exhausts memory on small hosts without finishing sooner.
const maxConcurrentCLI = 2

var cliSlots = make(chan struct{}, maxConcurrentCLI)

func acquireCLI(ctx context.Context) (func(), error) {
	select {
	case cliSlots <- struct{}{}:
		return func() { <-cliSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// RunCLI runs a short-lived sbx management command and returns its combined output.
// Long-running commands such as `sbx exec` must not use it, because they would hold a slot.
func RunCLI(ctx context.Context, args ...string) ([]byte, error) {
	return runCLI(ctx, nil, args...)
}

func runCLI(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	release, err := acquireCLI(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	cmd := exec.CommandContext(ctx, "sbx", args...)
	cmd.Env = os.Environ()
	cmd.Stdin = stdin
	cmd.WaitDelay = time.Second
	return cmd.CombinedOutput()
}

var hostPortArrowPattern = regexp.MustCompile(`(?:127\.0\.0\.1|localhost):([0-9]+)\s*->\s*([0-9]+)/tcp[46]?\b`)

// ParseHostPorts maps sandbox ports to loopback host ports. It understands the
// "Published 127.0.0.1:32780 -> 4096/tcp4" lines printed by create and publish,
// the legacy "127.0.0.1:32768->4096/tcp" form, and the `sbx ports` table.
func ParseHostPorts(output string) map[string]string {
	ports := map[string]string{}
	add := func(sandboxPort, hostPort string) {
		if _, ok := ports[sandboxPort]; !ok && validPort(sandboxPort) && validPort(hostPort) {
			ports[sandboxPort] = hostPort
		}
	}
	for _, match := range hostPortArrowPattern.FindAllStringSubmatch(output, -1) {
		add(match[2], match[1])
	}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && (fields[0] == "127.0.0.1" || fields[0] == "localhost") && isTCPProtocol(fields[len(fields)-1]) {
			add(fields[2], fields[1])
		}
	}
	return ports
}

func isTCPProtocol(value string) bool {
	return value == "tcp" || value == "tcp4" || value == "tcp6"
}

func validPort(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port > 0 && port <= 65535
}

// ListSandboxNames lists sandbox names. Any sbx command starts the daemon, so
// this also warms it up.
func ListSandboxNames(ctx context.Context) ([]string, error) {
	output, err := RunCLI(ctx, "ls", "--quiet")
	if err != nil {
		return nil, fmt.Errorf("list sandboxes: %w: %s", err, strings.TrimSpace(string(output)))
	}
	var names []string
	for _, line := range strings.Split(string(output), "\n") {
		if name := strings.TrimSpace(line); name != "" && !strings.ContainsAny(name, " \t") {
			names = append(names, name)
		}
	}
	return names, nil
}
