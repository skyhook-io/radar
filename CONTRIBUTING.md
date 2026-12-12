# Contributing to Radar

Thank you for your interest in contributing to Radar! This document provides guidelines and instructions for contributing.

## Code of Conduct

By participating in this project, you agree to abide by our [Code of Conduct](CODE_OF_CONDUCT.md).

## Get Help & Join the Community

The fastest way to get help, ask questions, or share feedback is our [Slack community](https://radarhq.io/slack): ask in `#radar-help`. Maintainers and other Radar users hang out there.

For longer-form discussion, use [GitHub Discussions](https://github.com/skyhook-io/radar/discussions).

## How to Contribute

### Reporting Bugs

Before creating a bug report, please check existing issues to avoid duplicates. When creating a bug report, include:

- A clear, descriptive title
- Steps to reproduce the issue
- Expected behavior vs actual behavior
- Your environment (OS, Go version, Node version, Kubernetes version)
- Relevant logs or screenshots

### Suggesting Features

Feature requests are welcome! Please include:

- A clear description of the feature
- The problem it solves or use case it enables
- Any alternative solutions you've considered

### Claiming an Issue

**Before you write any code, check the pull requests linked to the issue.** GitHub
shows them in the issue timeline and sidebar. If someone already has an open PR,
don't open a competing one — review theirs, or ask us for another issue.

If nothing is linked, comment on the issue and we'll assign it to you. Assignments
lapse after about a week with no linked PR so the issue doesn't sit blocked; tell
us if you're still on it and we'll leave it with you.

For a small, obvious fix you don't need to claim anything first — just check the
linked PRs and open one.

### Pull Requests

1. Fork the repository
2. Create a feature branch (`git checkout -b feature/my-feature`)
3. Make your changes
4. Run tests and ensure they pass
5. Commit your changes (see commit message guidelines below)
6. Push to your fork
7. Open a Pull Request

## Development Setup

For detailed architecture, API reference, and release process, see [DEVELOPMENT.md](DEVELOPMENT.md).

### Prerequisites

- Go 1.27+
- Node.js 24+
- npm
- Access to a Kubernetes cluster (minikube, kind, or remote)

### Getting Started

```bash
# Clone your fork
git clone https://github.com/YOUR_USERNAME/radar.git
cd radar

# Install all dependencies (Go + npm)
make deps

# Run in development mode (two terminals)
# Terminal 1: Backend with hot reload (Air, port 9280)
make watch-backend

# Terminal 2: Frontend with hot reload (Vite, port 9273)
make watch-frontend
```

Open http://localhost:9273 — Vite proxies `/api` requests to the Go backend.
`make help` lists every other target.

### Running Tests

Use the fast loop while iterating; run the full suite once before opening a PR.

```bash
# Fast: only the Go packages, tsc, and frontend tests your change touches
make test-changed

# Full Go test suite (root module + pkg/ module)
make test

# go vet on both modules
make lint

# Frontend type check
make tsc

# Frontend unit tests
cd web && npm test
```

CI runs the full suite on the pushed branch, so a full local run isn't required before every push — but run it yourself for anything CI won't cover, such as a stacked PR.

### Building

```bash
# Full build (frontend + embed + binary)
make build

# Frontend only (builds to web/dist)
cd web && npm run build

# IMPORTANT: Never run `go build` directly after `npm run build` —
# it skips the embed step that copies web/dist → internal/static/dist.
# Always use `make build` for a complete build.
```

## Project Structure

At a glance:

| Directory | What's in it |
|---|---|
| `cmd/` | Entry points — `explorer` (CLI), `desktop` (Wails app), plus dev tools (`radarload`, `testserver`, …) |
| `internal/` | Server-side Go packages — HTTP/REST/SSE, the Kubernetes cache, MCP server, and one package per integration (Helm, Prometheus, OpenCost, traffic, …) |
| `pkg/` | Dependency-light Go packages with no `internal/` imports — shared with Radar Hub (topology, ownership, health, timeline, …); its own Go module |
| `packages/k8s-ui/` | Shared, presentation-only UI package (`@skyhook-io/k8s-ui`) |
| `web/` | The React frontend (`@skyhook-io/radar-app`) — API client, components, hooks |
| `deploy/` | Docker, Helm chart, Krew packaging |
| `docs/` | Feature-area reference docs |
| `scripts/` | Release scripts and demo-cluster fixtures (`make *-demo`) |

Both `internal/` and `pkg/` have grown into many small, single-purpose packages
rather than a handful of large ones — browse the directories themselves, or
see [docs/STRUCTURE.md](docs/STRUCTURE.md) for the full map and
[CLAUDE.md](CLAUDE.md) for which doc to read before changing a given area.

## Coding Standards

### Go

- Follow standard Go conventions and `gofmt`
- Use meaningful variable and function names
- Add comments for exported functions
- Handle errors explicitly (no silent failures)

### TypeScript/React

- Use TypeScript strict mode
- Prefer functional components with hooks
- Use meaningful component and prop names

### Commits

Write a clear, descriptive summary line of what changed. A `type(scope):`
prefix (conventional-commit style) is welcome when the scope is useful, but
it isn't required — most merged commits are a plain descriptive sentence
(`git log` is the best guide to the house style). If you do use a prefix, the
common types are `feat`, `fix`, `docs`, `perf`, `refactor`, `test`, `chore`.

Examples:
- `Treat a DaemonSet with no matching nodes as healthy`
- `perf(ui): code-split non-Home views, drawers, dock`
- `fix(sse): handle reconnection on network errors`

Don't reference ticket/PR/bug numbers inside code comments — see the
[code comments guidance in CLAUDE.md](CLAUDE.md#code-comments). GitHub adds
the PR number to the commit title automatically on merge, so you don't need
to add it yourself.

## Review Process

1. All PRs require at least one approval
2. CI checks must pass (tests, build)
3. Keep PRs focused - one feature or fix per PR
4. Respond to review feedback promptly

## Getting Help

- Open an issue for bugs or feature discussions
- Check existing issues and PRs for context

## License

By contributing, you agree that your contributions will be licensed under the Apache 2.0 License.
