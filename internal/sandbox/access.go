package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Access describes what Anvil configures inside a session's sandbox so its
// agent can use the owner's connections through Anvil's broker.
type Access struct {
	SandboxName  string
	BrokerURL    string
	Token        string
	GitRewrites  []AccessRewrite
	MCPServers   []AccessMCPServer
	Env          map[string]string
	ModelSecrets map[string]string
}

type AccessRewrite struct {
	To   string
	From []string
}

type AccessMCPServer struct {
	Name string
	URL  string
}

// ConfigureAccess writes git, MCP and tool-token settings into the sandbox
// user's home and stores model keys as per-sandbox sbx secrets. Secrets go
// through stdin, never through command arguments on the host.
func ConfigureAccess(ctx context.Context, access Access) error {
	script := AccessScript(access)
	output, err := runCLI(ctx, strings.NewReader(script), "exec", "-i", access.SandboxName, "--", "sh", "-s")
	if err != nil {
		return fmt.Errorf("configure sandbox access: %w: %s", err, cliMessage(output))
	}
	services := make([]string, 0, len(access.ModelSecrets))
	for service := range access.ModelSecrets {
		services = append(services, service)
	}
	sort.Strings(services)
	for _, service := range services {
		if err := SetSandboxSecret(ctx, access.SandboxName, service, access.ModelSecrets[service]); err != nil {
			return err
		}
	}
	return nil
}

// SetSandboxSecret stores a model key for one sandbox only.
func SetSandboxSecret(ctx context.Context, sandboxName string, service string, value string) error {
	if !validSecretService(service) {
		return fmt.Errorf("unsupported secret service %q", service)
	}
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("secret must be a single non-empty line")
	}
	output, err := runCLI(ctx, strings.NewReader(value+"\n"), "secret", "set", service, "--sandbox", sandboxName)
	if err != nil && strings.Contains(strings.ToLower(string(output)), "exist") {
		_, _ = RunCLI(ctx, "secret", "rm", service, "--sandbox", sandboxName, "--force")
		output, err = runCLI(ctx, strings.NewReader(value+"\n"), "secret", "set", service, "--sandbox", sandboxName)
	}
	if err != nil {
		return fmt.Errorf("store %s key for sandbox: %w: %s", service, err, cliMessage(output))
	}
	return nil
}

func sh(value string) string { return shellQuote(value) }

// AccessScript is the POSIX shell script run inside the sandbox.
func AccessScript(access Access) string {
	var b strings.Builder
	b.WriteString("set -e\numask 077\nmkdir -p \"$HOME/.anvil\" \"$HOME/.config/opencode\"\n")
	// Git: send fetches and pushes for connected hosts through Anvil, which
	// adds the owner's credentials and checks the pushed branches.
	b.WriteString("git config --global --get-regexp '^url\\..*/broker/git/.*\\.insteadof$' 2>/dev/null | while read -r key _; do git config --global --unset-all \"$key\" || true; done\n")
	b.WriteString("git config --global --get-regexp '^http\\..*/broker/\\.extraheader$' 2>/dev/null | while read -r key _; do git config --global --unset-all \"$key\" || true; done\n")
	for _, rewrite := range access.GitRewrites {
		for _, from := range rewrite.From {
			fmt.Fprintf(&b, "git config --global --add %s %s\n", sh("url."+rewrite.To+".insteadOf"), sh(from))
		}
	}
	fmt.Fprintf(&b, "git config --global %s %s\n", sh("http."+access.BrokerURL+"/broker/.extraHeader"), sh("Authorization: Bearer "+access.Token))
	// Tool tokens, loaded by login and interactive shells.
	b.WriteString("cat > \"$HOME/.anvil/env\" <<'ANVIL_ENV_EOF'\n")
	names := make([]string, 0, len(access.Env))
	for name := range access.Env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&b, "export %s=%s\n", name, sh(access.Env[name]))
	}
	b.WriteString("ANVIL_ENV_EOF\n")
	b.WriteString("for rc in \"$HOME/.bashrc\" \"$HOME/.profile\"; do touch \"$rc\"; grep -q '.anvil/env' \"$rc\" || printf '%s\\n' '[ -f \"$HOME/.anvil/env\" ] && . \"$HOME/.anvil/env\"' >> \"$rc\"; done\n")
	// MCP: Claude Code and OpenCode reach Anvil's tools and the owner's MCP
	// servers through the broker, authenticated with the session token.
	mcpServers := map[string]any{}
	for _, server := range access.MCPServers {
		mcpServers[server.Name] = map[string]any{"type": "remote", "url": server.URL, "headers": map[string]string{"Authorization": "Bearer " + access.Token}, "enabled": true}
	}
	opencode, _ := json.MarshalIndent(map[string]any{"$schema": "https://opencode.ai/config.json", "mcp": mcpServers}, "", "  ")
	b.WriteString("cat > \"$HOME/.config/opencode/opencode.json\" <<'ANVIL_OPENCODE_EOF'\n")
	b.Write(opencode)
	b.WriteString("\nANVIL_OPENCODE_EOF\n")
	b.WriteString("if command -v claude >/dev/null 2>&1; then\n")
	for _, server := range access.MCPServers {
		fmt.Fprintf(&b, "  claude mcp remove --scope user %s >/dev/null 2>&1 || true\n", sh(server.Name))
		fmt.Fprintf(&b, "  claude mcp add --scope user --transport http %s %s --header %s >/dev/null 2>&1 || true\n", sh(server.Name), sh(server.URL), sh("Authorization: Bearer "+access.Token))
	}
	b.WriteString("fi\n")
	return b.String()
}

// Packages lists what is installed in a running sandbox.
type Packages struct {
	Apt []string
	Npm []string
	Pip []string
}

// InspectPackages lists manually installed apt packages, global npm packages
// and pip packages in a sandbox, for saving it as an environment.
func InspectPackages(ctx context.Context, sandboxName string) (Packages, error) {
	script := `apt-mark showmanual 2>/dev/null; echo ANVIL_SPLIT; npm ls -g --depth=0 --parseable 2>/dev/null; echo ANVIL_SPLIT; (pip list --format=freeze --not-required 2>/dev/null || pip3 list --format=freeze --not-required 2>/dev/null)`
	output, err := RunCLI(ctx, "exec", sandboxName, "--", "sh", "-c", script)
	if err != nil {
		return Packages{}, fmt.Errorf("read installed packages: %w: %s", err, cliMessage(output))
	}
	return parsePackages(string(output)), nil
}

func parsePackages(output string) Packages {
	parts := strings.SplitN(output, "ANVIL_SPLIT", 3)
	for len(parts) < 3 {
		parts = append(parts, "")
	}
	var result Packages
	for _, line := range strings.Split(parts[0], "\n") {
		if name := strings.TrimSpace(line); name != "" && !strings.ContainsAny(name, " \t") {
			result.Apt = append(result.Apt, name)
		}
	}
	for _, line := range strings.Split(parts[1], "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "/node_modules/"); i >= 0 {
			if name := line[i+len("/node_modules/"):]; name != "" && name != "npm" && name != "corepack" {
				result.Npm = append(result.Npm, name)
			}
		}
	}
	for _, line := range strings.Split(parts[2], "\n") {
		if name, _, ok := strings.Cut(strings.TrimSpace(line), "=="); ok && name != "" && name != "pip" && name != "setuptools" && name != "wheel" {
			result.Pip = append(result.Pip, name)
		}
	}
	return result
}
