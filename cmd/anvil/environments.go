package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"anvil/internal/sandbox"
	"anvil/internal/server"
)

// enableEnvironments lets Anvil build environment images with the host's
// Docker CLI. Docker Sandboxes keeps its own image store, so a built image is
// loaded into it with sbx template load. When ANVIL_ENV_REGISTRY is set (for
// example registry.example.com/anvil), images are pushed there instead.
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
		if err := runLogged(ctx, log, strings.NewReader(dockerfile), "docker", "build", "--pull", "-t", image, "-"); err != nil {
			return "", explainEnvFailure("docker build", err)
		}
		if registry != "" {
			fmt.Fprintf(log, "\nPushing %s\n", image)
			if err := runLogged(ctx, log, nil, "docker", "push", image); err != nil {
				return "", explainEnvFailure("docker push", err)
			}
		} else if err := loadIntoSandboxes(ctx, image, log); err != nil {
			return "", err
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

// loadIntoSandboxes copies an image from the host's Docker into Docker
// Sandboxes, which doesn't see the host's images and would otherwise try to
// pull it from a registry.
func loadIntoSandboxes(ctx context.Context, image string, log io.Writer) error {
	dir, err := os.MkdirTemp("", "anvil-env-")
	if err != nil {
		return fmt.Errorf("create a temporary directory for the image: %w", err)
	}
	defer os.RemoveAll(dir)
	archive := filepath.Join(dir, "image.tar")
	fmt.Fprintf(log, "\nLoading %s into Docker Sandboxes\n", image)
	if err := runLogged(ctx, log, nil, "docker", "image", "save", "-o", archive, image); err != nil {
		return explainEnvFailure("docker image save", err)
	}
	output, err := sandbox.RunCLI(ctx, "template", "load", archive)
	log.Write(output)
	if err != nil {
		return explainEnvFailure("sbx template load", &commandError{err: err, output: string(output)})
	}
	return nil
}

// commandError keeps a command's output so a failure can be explained.
type commandError struct {
	err    error
	output string
}

func (e *commandError) Error() string { return e.err.Error() }

// runLogged runs a command, streaming its output to the build log.
func runLogged(ctx context.Context, log io.Writer, stdin io.Reader, name string, args ...string) error {
	var output bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = stdin
	cmd.Stdout, cmd.Stderr = io.MultiWriter(log, &output), io.MultiWriter(log, &output)
	if err := cmd.Run(); err != nil {
		return &commandError{err: err, output: output.String()}
	}
	return nil
}

// explainEnvFailure turns the common Docker and sbx failures into a message
// that says what to run on the Anvil host.
func explainEnvFailure(step string, err error) error {
	output := ""
	if failure, ok := err.(*commandError); ok {
		output = strings.ToLower(failure.output)
	}
	switch {
	case strings.Contains(output, "permission denied") && (strings.Contains(output, "docker.sock") || strings.Contains(output, "docker daemon") || strings.Contains(output, "docker api")):
		return fmt.Errorf("%s failed: Anvil's service account may not use Docker. On the Anvil host run: sudo usermod -aG docker anvil && sudo systemctl restart anvil", step)
	case strings.Contains(output, "cannot connect to the docker daemon") || strings.Contains(output, "failed to connect to the docker api"):
		return fmt.Errorf("%s failed: Docker isn't running on the Anvil host. Start it with: sudo systemctl start docker", step)
	case strings.Contains(output, "not authenticated"):
		return fmt.Errorf("%s failed: sbx isn't signed in to Docker. On the Anvil host run: sudo -u anvil -H sbx login", step)
	case strings.Contains(output, "toomanyrequests"):
		return fmt.Errorf("%s failed: Docker Hub's pull limit was reached. Sign the anvil account in to raise it: sudo -u anvil -H docker login", step)
	case strings.Contains(output, "unauthorized") || strings.Contains(output, "pull access denied") || strings.Contains(output, "authentication required") || strings.Contains(output, "denied: requested access"):
		if step == "docker push" {
			return fmt.Errorf("%s failed: the registry refused the push. Sign the anvil account in to it: sudo -u anvil -H docker login <registry>", step)
		}
		return fmt.Errorf("%s failed: Docker wasn't allowed to pull an image. Check the image name, or for a private image run: sudo -u anvil -H docker login", step)
	}
	return fmt.Errorf("%s failed: %w", step, err)
}

func inspectSandbox(ctx context.Context, name string) (server.Captured, error) {
	output, err := sandbox.InspectPackages(ctx, name)
	if err != nil {
		return server.Captured{}, err
	}
	return server.Captured{Apt: output.Apt, Npm: output.Npm, Pip: output.Pip}, nil
}
