package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"anvil/internal/sandbox"
	"anvil/internal/server"
)

// enableEnvironments lets Anvil build environment images with the host's
// Docker CLI. When ANVIL_ENV_REGISTRY is set (for example
// registry.example.com/anvil), images are pushed there, for hosts where Docker
// Sandboxes only starts images from a registry.
func enableEnvironments(srv *server.Server) {
	if _, err := exec.LookPath("docker"); err != nil {
		srv.SetSandboxInspector(inspectSandbox)
		return
	}
	registry := strings.TrimRight(strings.TrimSpace(os.Getenv("ANVIL_ENV_REGISTRY")), "/")
	srv.SetEnvironmentBuilder(func(ctx context.Context, tag string, dockerfile string, log io.Writer) (string, error) {
		image := tag
		if registry != "" {
			image = registry + "/" + tag
		}
		build := exec.CommandContext(ctx, "docker", "build", "--pull", "-t", image, "-")
		build.Stdin = strings.NewReader(dockerfile)
		build.Stdout, build.Stderr = log, log
		if err := build.Run(); err != nil {
			return "", fmt.Errorf("docker build failed: %w", err)
		}
		if registry != "" {
			fmt.Fprintf(log, "\nPushing %s\n", image)
			push := exec.CommandContext(ctx, "docker", "push", image)
			push.Stdout, push.Stderr = log, log
			if err := push.Run(); err != nil {
				return "", fmt.Errorf("docker push failed: %w", err)
			}
		}
		fmt.Fprintf(log, "\nBuilt %s\n", image)
		return image, nil
	}, func(ctx context.Context, image string, script string) (string, error) {
		var out bytes.Buffer
		cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--entrypoint", "sh", image, "-lc", script)
		cmd.Stdout, cmd.Stderr = &out, io.Discard
		err := cmd.Run()
		return out.String(), err
	})
	srv.SetSandboxInspector(inspectSandbox)
}

func inspectSandbox(ctx context.Context, name string) (server.Captured, error) {
	output, err := sandbox.InspectPackages(ctx, name)
	if err != nil {
		return server.Captured{}, err
	}
	return server.Captured{Apt: output.Apt, Npm: output.Npm, Pip: output.Pip}, nil
}
