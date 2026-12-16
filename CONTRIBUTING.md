# Contributing

Thanks for your interest in Anvil. Issues, bug reports and pull requests are welcome.

Pull requests are applied to `main` by hand, with your authorship kept, so a pull request is closed rather than merged through GitHub once its change is on `main`.

## Development

You need Go (the version in `go.mod`), Node.js 22 and pnpm 10.

```bash
make build    # go build ./cmd/anvil
make test     # go test ./...
make lint     # go vet ./...
cd web && pnpm install && pnpm run typecheck && pnpm run build
```

The README covers running Anvil locally. Running agents needs Docker Sandboxes (`sbx`) on a machine with KVM.

## Pull requests

- Keep a pull request to one change, with tests for new behavior.
- `make test`, `make lint` and the web typecheck must pass. CI runs them too.
- For a change users will notice, add a line under `## Unreleased` in [CHANGELOG.md](CHANGELOG.md) (create that heading if it isn't there).
- Don't include real tokens, hostnames or keys in code, tests or docs. Use `example.com` and made-up values.

By contributing you agree that your contribution is licensed under the [Apache License 2.0](LICENSE).
