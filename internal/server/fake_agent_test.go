package server

import (
	"bytes"
	"os"
	"sync"
	"testing"
)

// fakeAgent is a terminal agent for tests: it keeps what is typed to it and,
// like Claude Code's hooks, reports working once a pasted message ends.
type fakeAgent struct {
	mu    sync.Mutex
	typed bytes.Buffer
	done  chan struct{}
}

// newFakeAgent returns the terminal to type into, reporting to statePath.
func newFakeAgent(t *testing.T, statePath string) (*os.File, *fakeAgent) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	agent := &fakeAgent{done: make(chan struct{})}
	go func() {
		defer close(agent.done)
		defer reader.Close()
		buffer := make([]byte, 64<<10)
		for {
			n, err := reader.Read(buffer)
			if err != nil {
				return
			}
			agent.mu.Lock()
			agent.typed.Write(buffer[:n])
			submitted := bytes.Contains(agent.typed.Bytes(), []byte("\x1b[201~"))
			agent.mu.Unlock()
			if submitted {
				_ = os.WriteFile(statePath, []byte("working\n"), 0o644)
			}
		}
	}()
	t.Cleanup(func() { writer.Close(); <-agent.done })
	return writer, agent
}

// text is everything typed so far, once the terminal is closed.
func (a *fakeAgent) text(terminal *os.File) string {
	terminal.Close()
	<-a.done
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.typed.String()
}
