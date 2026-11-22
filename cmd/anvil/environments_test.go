package main

import (
	"errors"
	"strings"
	"testing"
)

func TestExplainEnvFailure(t *testing.T) {
	tests := []struct {
		step, output, want string
	}{
		{"docker build", "permission denied while trying to connect to the docker API at unix:///var/run/docker.sock", "usermod -aG docker anvil"},
		{"docker build", "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", "systemctl start docker"},
		{"docker build", "ERROR: pull access denied for docker/sandbox-templates, repository does not exist or may require 'docker login'", "wasn't allowed to pull"},
		{"docker push", "unauthorized: authentication required", "refused the push"},
		{"docker build", "toomanyrequests: You have reached your pull rate limit", "pull limit"},
		{"sbx template load", "You are not authenticated to Docker", "sbx login"},
	}
	for _, test := range tests {
		err := explainEnvFailure(test.step, &commandError{err: errors.New("exit status 1"), output: test.output})
		if !strings.Contains(err.Error(), test.want) || !strings.HasPrefix(err.Error(), test.step+" failed") {
			t.Errorf("%s with %q: got %q, want it to mention %q", test.step, test.output, err, test.want)
		}
	}
	if err := explainEnvFailure("docker build", &commandError{err: errors.New("exit status 1"), output: "RUN apt-get install nope: exit code 100"}); err.Error() != "docker build failed: exit status 1" {
		t.Errorf("unrecognised failure: got %q", err)
	}
}
