package sandbox

import (
	"strings"
	"testing"
)

func TestParsePackagesAndAccessScript(t *testing.T) {
	packages := parsePackages("git\nlibreoffice-core\nANVIL_SPLIT\n/usr/lib/node_modules\n/usr/lib/node_modules/npm\n/usr/lib/node_modules/@marp-team/marp-cli\nANVIL_SPLIT\npip==24.0\npython-pptx==1.0.2\n")
	if strings.Join(packages.Apt, ",") != "git,libreoffice-core" || strings.Join(packages.Npm, ",") != "@marp-team/marp-cli" || strings.Join(packages.Pip, ",") != "python-pptx" {
		t.Fatalf("parsed %+v", packages)
	}
	script := AccessScript(Access{BrokerURL: "http://host.docker.internal:8080", Token: "ast_secret", GitRewrites: []AccessRewrite{{To: "http://host.docker.internal:8080/broker/git/con_1/", From: []string{"ssh://git@git.example.com/"}}}, MCPServers: []AccessMCPServer{{Name: "anvil", URL: "http://host.docker.internal:8080/broker/mcp"}}, Env: map[string]string{"SENTRY_AUTH_TOKEN": "it's secret"}})
	for _, want := range []string{"url.http://host.docker.internal:8080/broker/git/con_1/.insteadOf' 'ssh://git@git.example.com/'", "Authorization: Bearer ast_secret", `export SENTRY_AUTH_TOKEN='it'\''s secret'`, "claude mcp add --scope user --transport http 'anvil'"} {
		if !strings.Contains(script, want) {
			t.Fatalf("script is missing %q:\n%s", want, script)
		}
	}
}
