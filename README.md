# AKES — Personal AI Harness

AKES is a self-hosted web app for working with AI models, files, and Git repositories. The Go server embeds the web UI and uses SQLite for application state. Attachments, repositories, workspaces, and generated artifacts live on disk.

## What you can do

- **Chat and collaborate across devices.** Stream responses, steer an active turn, and sync conversations across browser tabs and devices. Upload files and images, and configure speech transcription when needed.
- **Keep context across conversations.** Search conversation history and long-term memory, maintain core memory blocks, and save reusable, versioned procedural skills.
- **Connect models and tools.** Configure OpenAI-compatible providers, connect MCP servers over HTTP or stdio, and optionally enable Telegram and scheduled jobs.
- **Work with repositories.** Explore Git repositories and run supported coding agents in isolated Git worktrees. CLI agent tasks use server-side approval tied to the task specification.
- **Run local code.** Use Python, Go, or Bash in an isolated workspace and download generated artifacts from the conversation.

## Quick start

From the repository root, build with Go 1.27.5 or newer. Use a fresh directory for the binary and configuration so the example does not overwrite an existing installation.

```sh
install_dir="$(mktemp -d)"
CGO_ENABLED=0 go build -o "$install_dir/akes" ./cmd/akes
cp configs/akes.example.yaml "$install_dir/akes.yaml"
cd "$install_dir"
chmod 600 akes.yaml
./akes serve --config akes.yaml
```

Open [the setup page](http://127.0.0.1:8080/setup). On first start with no users, the server writes a single-use token to `./data/.akes.bootstrap.token` in this installation directory. Use it within 30 minutes to create the initial admin account. After signing in, configure a model provider in Settings and select a model to start chatting. The example configuration starts without an active provider.

GitHub release builds cover Linux and macOS (amd64 and arm64) and Windows (amd64). macOS requires version 13 Ventura or newer with Go 1.27. The shell examples on this page target macOS and Linux. [GitHub Releases](https://github.com/AVP-Dev/akes/releases)

Git is required for repository workflows. Local execution needs the runtime for the chosen language and a supported sandbox backend. The available backends are Bubblewrap on Linux, `sandbox-exec` on macOS, and Docker. CLI agent tasks also require the chosen agent executable.

## Access and isolation

- The example listens on `127.0.0.1:8080`. Keep the working directory consistent when running maintenance commands with the example's relative `./data` path.
- Review `policy` before using host tools. The example sets `policy.mode: autonomous` and includes `~` in `trusted_roots`. The policy can allow file creation and edits in trusted paths without a separate approval. Server-side checks enforce tool access and applicable approvals.
- Conversations, memory, projects, and task records are scoped to individual users. Stored provider credentials are encrypted, and CLI agents use per-user home directories.
- The example requires sandboxing and disables unisolated execution. CLI agent tasks and local code execution use separate execution paths.

## Operations

Run these commands from the same directory as the quick start. Replace `admin` with the target username when needed.

```sh
./akes doctor --config akes.yaml
./akes health --config akes.yaml
./akes cli-login --config akes.yaml --user admin codex
./akes set-password --config akes.yaml --user admin
```

Use a `.tar.gz` destination for a backup bundle with SQLite and application files, or a `.db` destination for a SQLite-only snapshot. AKES omits secret values from bundled configuration by default. Stop the server before restoring.

```sh
./akes backup --config akes.yaml ./data/backups/manual.tar.gz
./akes restore --config akes.yaml ./data/backups/manual.tar.gz
```

## Further reading

- [Deployment](docs/deployment.md) and [security](docs/security.md)
- [Provider management](docs/provider-management.md), [CLI agents](docs/agents.md), and [local execution](docs/execution-runtime.md)
- [Architecture](docs/architecture.md), [development](docs/development.md), and [verification](docs/verification.md)
