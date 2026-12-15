# 0.2.0 - December 15th, 2026

## Breaking Changes

- Rename the CLI command, binary, Go module, config/state directories, logger names, and LocalNet container/project names to `algorand`
- Add `ALGORAND_*` environment variables with legacy `ALGOKIT_*` fallback support, erroring when both are set
- Copy legacy config directories on first use and reject running legacy LocalNet containers

# 0.1.0 - October 9th, 2026

## Features

- Initial release of the Go port of the Algorand CLI `localnet` and `goal` commands.
