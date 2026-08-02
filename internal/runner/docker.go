package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"anvil/internal/task"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

const (
	containerRepoPath = "/workspace/repo"
	promptPath        = "/tmp/anvil-prompt.md"
	cpus              = int64(2)
	memoryBytes       = int64(4 * 1024 * 1024 * 1024)
)

type DockerRunner struct {
	client *client.Client
	stdout io.Writer
	stderr io.Writer
	logger *slog.Logger
}

func NewDockerRunner(stdout, stderr io.Writer, logger *slog.Logger) (*DockerRunner, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("create docker client: %w", err)
	}
	return &DockerRunner{client: cli, stdout: stdout, stderr: stderr, logger: logger}, nil
}

func (r *DockerRunner) Run(ctx context.Context, t task.Task) error {
	if t.Timeout <= 0 {
		return fmt.Errorf("task timeout must be greater than zero")
	}
	runCtx, cancel := context.WithTimeout(ctx, t.Timeout)
	defer cancel()

	name := "anvil-" + t.ID
	cmd := []string{"opencode", "run", "--prompt-file", promptPath}
	resp, err := r.client.ContainerCreate(runCtx, &container.Config{
		Image:        t.ContainerImage,
		Cmd:          cmd,
		WorkingDir:   containerRepoPath,
		User:         "anvil",
		AttachStdout: true,
		AttachStderr: true,
		OpenStdin:    false,
		Tty:          false,
	}, &container.HostConfig{
		AutoRemove: false,
		Privileged: false,
		Mounts: []mount.Mount{{
			Type:     mount.TypeBind,
			Source:   t.WorkspacePath,
			Target:   containerRepoPath,
			ReadOnly: false,
		}},
		Resources: container.Resources{
			NanoCPUs: cpus * 1_000_000_000,
			Memory:   memoryBytes,
		},
	}, nil, nil, name)
	if err != nil {
		return fmt.Errorf("create container: %w", err)
	}
	containerID := resp.ID
	defer r.removeContainer(context.Background(), containerID)

	if err := r.copyPrompt(runCtx, containerID, BuildPrompt(t, containerRepoPath)); err != nil {
		return err
	}

	logs, err := r.client.ContainerLogs(runCtx, containerID, container.LogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if err != nil {
		return fmt.Errorf("attach container logs: %w", err)
	}
	defer logs.Close()

	if err := r.client.ContainerStart(runCtx, containerID, container.StartOptions{}); err != nil {
		return fmt.Errorf("start container: %w", err)
	}

	logErr := make(chan error, 1)
	go func() {
		_, err := stdcopy.StdCopy(r.stdout, r.stderr, logs)
		logErr <- err
	}()

	statusCh, errCh := r.client.ContainerWait(runCtx, containerID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		if err != nil {
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				r.stopContainer(containerID)
				return fmt.Errorf("execution timed out after %s", t.Timeout)
			}
			return fmt.Errorf("wait for container: %w", err)
		}
	case status := <-statusCh:
		select {
		case err := <-logErr:
			if err != nil && !strings.Contains(err.Error(), "use of closed network connection") {
				return fmt.Errorf("stream container logs: %w", err)
			}
		case <-time.After(2 * time.Second):
		}
		if status.StatusCode != 0 {
			return fmt.Errorf("opencode exited with status %d", status.StatusCode)
		}
	case <-runCtx.Done():
		r.stopContainer(containerID)
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("execution timed out after %s", t.Timeout)
		}
		return fmt.Errorf("execution cancelled: %w", runCtx.Err())
	}

	return nil
}

func (r *DockerRunner) copyPrompt(ctx context.Context, containerID, prompt string) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	content := []byte(prompt)
	if err := tw.WriteHeader(&tar.Header{Name: "anvil-prompt.md", Mode: 0o644, Size: int64(len(content))}); err != nil {
		return fmt.Errorf("write prompt tar header: %w", err)
	}
	if _, err := tw.Write(content); err != nil {
		return fmt.Errorf("write prompt tar content: %w", err)
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close prompt tar: %w", err)
	}
	if err := r.client.CopyToContainer(ctx, containerID, "/tmp", &buf, container.CopyToContainerOptions{}); err != nil {
		return fmt.Errorf("copy prompt to container: %w", err)
	}
	return nil
}

func (r *DockerRunner) stopContainer(containerID string) {
	timeout := 10
	if err := r.client.ContainerStop(context.Background(), containerID, container.StopOptions{Timeout: &timeout}); err != nil && r.logger != nil {
		r.logger.Warn("stop container", "container_id", containerID, "error", err)
	}
}

func (r *DockerRunner) removeContainer(ctx context.Context, containerID string) {
	if err := r.client.ContainerRemove(ctx, containerID, container.RemoveOptions{Force: true}); err != nil && r.logger != nil {
		r.logger.Warn("remove container", "container_id", containerID, "error", err)
	}
}
