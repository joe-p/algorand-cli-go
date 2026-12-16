## Breaking Changes

- LocalNets outside the default config directory (`--config-dir` / `ALGORAND_LOCALNET_CONFIG_DIR`) now add a short hash of their directory to the Compose project and container names (for example `algorand_sandbox_1a2b3c4d_algod`), so LocalNets with the same name in different directories no longer share containers. LocalNets in the default config directory keep their existing names. Existing LocalNets in other directories switch to the new names after `algorand localnet reset`.
