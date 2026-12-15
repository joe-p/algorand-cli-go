# algorand CLI

A Go implementation of the `algorand` CLI, limited to the `localnet` and `goal` commands. It aims for parity with
the Python implementation (v2.10.x): the same commands, options, generated LocalNet configuration, on-disk
locations, console output, help text and usage errors (exit code 2). It ships as a single static binary with no
runtime dependencies.

## Usage

```sh
go install github.com/joe-p/algorand-cli-go/cmd/algorand@latest
# or
go build -o algorand ./cmd/algorand
```

```
algorand [-v] [--color/--no-color] <command>

  goal [--console] [--interactive] [GOAL_ARGS...]
  localnet config [docker|podman] [-f]
  localnet start [-n NAME] [-P CONFIG_DIR] [-d/--no-dev] [--force] [--check]
  localnet stop
  localnet reset [--update/--no-update] [-P CONFIG_DIR] [--check]
  localnet status [--check]
  localnet console
  localnet logs [-f/--follow] [--tail N]
```

To embed a version, build with `-ldflags "-X github.com/joe-p/algorand-cli-go/internal/commands.Version=1.2.3"`
(`go install ...@vX.Y.Z` picks up the module version automatically).

It uses `algorand` config/state directories, logger names, and LocalNet container/project names:

- config: `$XDG_CONFIG_HOME/algorand` (default `~/.config/algorand`, `%APPDATA%\algorand` on Windows). This holds
  the `sandbox*/` compose directories and `active-container-engine`.
- state: `$XDG_STATE_HOME/algorand` (`~/Library/Application Support/algorand` on macOS, `%LOCALAPPDATA%\algorand` on
  Windows). This holds `cli.log` (rotating debug log) and `last-localnet-version-check`.
- `ALGORAND_LOCALNET_CONFIG_DIR` is honoured as the default for `--config-dir`. The legacy
  `ALGOKIT_LOCALNET_CONFIG_DIR` is also supported as a fallback; setting both is an error.
- If `~/.config/algorand` doesn't exist yet and the legacy `~/.config/algokit` directory does, its contents are
  copied once on first use. The legacy directory is left untouched.
- Running legacy `algokit_sandbox*` containers aren't managed: the CLI reports an error and asks you to stop and
  remove them before using the new `algorand_sandbox*` LocalNet.

The LocalNet templates in `internal/sandbox/templates` are generated from the reference CLI and must match it byte
for byte.

## Releases

Releases are managed by [semfrag](https://github.com/joe-p/semfrag). Each pull request that changes Go code adds a
fragment to `changelog.d/` (enforced in CI), for example `changelog.d/fix-logs-tail.md`:

```md
## Fixes

- Fix `localnet logs --tail` being ignored
```

The sections and the version bump each implies are configured in `semfrag.json` (`Breaking Changes` and `Features`
bump the minor version while pre-1.0, `Fixes` the patch). On every push to `main`, `.github/workflows/release.yml`
merges the fragments into `CHANGELOG.md`, commits and tags the release, and creates a GitHub release with standalone
binaries for Linux, macOS and Windows (x64 and arm64) built by `scripts/build-binaries.sh`.

## Layout

| Path | Python equivalent |
| --- | --- |
| `internal/commands/root.go` | Python CLI root group (`-v`, `--color`, error handling) |
| `internal/commands/localnet.go` | Python CLI `localnet` command |
| `internal/commands/goal.go` | Python CLI `goal` command |
| `internal/sandbox` | Python CLI LocalNet sandbox support |
| `internal/goal` | Python CLI `goal` argument mapping |
| `internal/proc` | Python CLI process runner |
| `internal/log` | Python CLI logging handlers |
| `internal/cli` | click (option parsing, help formatting and usage errors) |

## Tests

```sh
go test ./...
```

The suite mocks process execution and HTTP (`internal/testsupport`), so it needs neither Docker nor network access.
`internal/commands/parity_test.go` checks the generated compose/config templates and the output of key scenarios
against the reference test-suite's approval files (copied into `internal/testsupport/testdata/python`).

## Differences from the Python CLI

- Only `localnet` and `goal` exist. The top-level `config` command isn't ported, but `localnet config` is.
  `--skip-version-check` is accepted (and ignored) for compatibility, since there's no version check.
- There is no `explore` (top-level or `localnet explore`), no `localnet codespace`, and no Gitpod/Codespaces
  endpoint handling. The post-start hint points to `algorand goal` / `algorand localnet console` rather than the
  reference CLI's `explore` command.
- `localnet status` points to `algorand localnet config` instead of the reference CLI's `config container-engine`
  command to change the engine, since the latter doesn't exist here.
- `localnet logs`: in Python, `-f` is declared as the *off* switch of `--follow/-f`. Here `-f` means `--follow`.
- `localnet config` without an engine shows a simple numbered prompt rather than an arrow-key picker.
- `localnet <subcommand> --help` and usage errors are handled without a container engine. Click runs the engine
  checks first.
- `goal`'s stdout and stderr are passed through unchanged as they're produced (so prompts without a trailing newline
  are shown). Python trims each line, adds a leading space and merges stderr into stdout.
- `HTTP Request: …` lines (health checks, Docker Hub version checks, status) are only shown with `-v`.
- The `goal_mount` directory is created before LocalNet starts. Otherwise Docker on Linux creates it owned by root,
  and `algorand goal` can't copy input files into it.
- An empty `XDG_CONFIG_HOME`/`XDG_STATE_HOME` is treated as unset (per the XDG spec), rather than as the current
  directory.
- Unhandled errors are reported with Go error names (e.g. `Unhandled PathError: …` rather than
  `Unhandled PermissionError: …`).
