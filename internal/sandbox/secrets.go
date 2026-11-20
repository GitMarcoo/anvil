package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// SecretServices are the services whose credentials the sbx proxy can inject
// into sandbox requests, so agents never see the raw key.
var SecretServices = []string{"anthropic", "openai", "github", "google", "openrouter", "groq", "mistral", "xai", "copilot", "cursor", "devin", "droid", "nebius"}

func validSecretService(service string) bool {
	return slices.Contains(SecretServices, service)
}

// ListSecretServices returns the services that have a global sbx secret.
func ListSecretServices(ctx context.Context) (map[string]bool, error) {
	output, err := RunCLI(ctx, "secret", "ls", "--global", "--json")
	if err != nil {
		return nil, fmt.Errorf("list sandbox secrets: %w: %s", err, cliMessage(output))
	}
	return parseSecretServices(output)
}

func parseSecretServices(output []byte) (map[string]bool, error) {
	start := bytes.IndexAny(output, "[{")
	if start < 0 {
		// No JSON at all means nothing is stored (some versions print nothing).
		return map[string]bool{}, nil
	}
	var value any
	if err := json.NewDecoder(bytes.NewReader(output[start:])).Decode(&value); err != nil {
		return nil, fmt.Errorf("unsupported sbx secret list output")
	}
	found := map[string]bool{}
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case string:
			if name := strings.ToLower(strings.TrimSpace(x)); validSecretService(name) {
				found[name] = true
			}
		case []any:
			for _, item := range x {
				visit(item)
			}
		case map[string]any:
			for key, child := range x {
				switch strings.ToLower(key) {
				case "service", "name", "services", "secrets", "items", "global":
					visit(child)
				}
			}
		}
	}
	visit(value)
	return found, nil
}

// SetSecret stores a global sbx secret for service. The value goes through
// stdin so it never appears in a process list.
func SetSecret(ctx context.Context, service string, value string) error {
	if !validSecretService(service) {
		return fmt.Errorf("unsupported secret service %q", service)
	}
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "\r\n") || len(value) > 8192 {
		return fmt.Errorf("secret must be a single non-empty line")
	}
	output, err := runCLI(ctx, strings.NewReader(value+"\n"), "secret", "set", service)
	if err != nil && strings.Contains(strings.ToLower(string(output)), "exist") {
		// Replace an existing secret: remove it, then store the new value.
		if removeErr := RemoveSecret(ctx, service); removeErr != nil {
			return removeErr
		}
		output, err = runCLI(ctx, strings.NewReader(value+"\n"), "secret", "set", service)
	}
	if err != nil {
		return fmt.Errorf("store %s secret: %w: %s", service, err, cliMessage(output))
	}
	return nil
}

func RemoveSecret(ctx context.Context, service string) error {
	if !validSecretService(service) {
		return fmt.Errorf("unsupported secret service %q", service)
	}
	output, err := RunCLI(ctx, "secret", "rm", service, "--force")
	if err != nil {
		return fmt.Errorf("remove %s secret: %w: %s", service, err, cliMessage(output))
	}
	return nil
}

// GetSetting reads one sbx setting value.
func GetSetting(ctx context.Context, key string) (string, error) {
	output, err := RunCLI(ctx, "settings", "get", key)
	if err != nil {
		return "", fmt.Errorf("read sandbox setting %s: %w: %s", key, err, cliMessage(output))
	}
	value := ""
	for _, line := range strings.Split(string(output), "\n") {
		if line = strings.TrimSpace(line); line != "" && !isCLINoise(line) {
			value = line
		}
	}
	return value, nil
}

func SetSetting(ctx context.Context, key string, value string) error {
	output, err := RunCLI(ctx, "settings", "set", key, value)
	if err != nil {
		return fmt.Errorf("change sandbox setting %s: %w: %s", key, err, cliMessage(output))
	}
	return nil
}

func isCLINoise(line string) bool {
	return strings.HasPrefix(line, "WARN:") || strings.HasPrefix(line, "Warning:")
}

// cliMessage keeps the meaningful lines of sbx output for error messages.
func cliMessage(output []byte) string {
	var lines []string
	for _, line := range strings.Split(string(output), "\n") {
		if line = strings.TrimSpace(line); line != "" && !isCLINoise(line) {
			lines = append(lines, line)
		}
	}
	message := strings.Join(lines, " ")
	if len(message) > 300 {
		message = message[:300] + "…"
	}
	return message
}
