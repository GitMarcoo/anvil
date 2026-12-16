package integrations_test

import (
	"os/exec"
	"strings"
	"testing"
)

// The server and store must only know this package, never a provider, so an
// integration can be added or removed without touching them.
func TestServerDoesNotImportProviders(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not found")
	}
	out, err := exec.Command(goTool, "list", "-deps", "anvil/internal/server", "anvil/internal/store").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasPrefix(pkg, "anvil/internal/integrations/") {
			t.Errorf("%s is imported by the server or store; reach it through integrations.Host instead", pkg)
		}
	}
}
