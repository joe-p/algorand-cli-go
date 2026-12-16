package commands_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/sandbox"
)

func TestLocalnetStartMissingTemplateWithoutSettingsSuggestsReset(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.WriteLatestCompose("sandbox")
	if err := os.Remove(filepath.Join(env.SandboxDir("sandbox"), "algod_network_template.json")); err != nil {
		t.Fatal(err)
	}
	result := env.Invoke("", "localnet", "start")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "has no algod_network_template.json")
	assertContains(t, result.Output, "algorand localnet reset")
	assertRan(t, env, "docker compose up", false)
}

func TestLocalnetStartMalformedTemplateWithoutSettingsSuggestsReset(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.WriteLatestCompose("sandbox")
	env.WriteFile(filepath.Join(env.SandboxDir("sandbox"), "algod_network_template.json"), `{"Genesis": {"DevMode": true}} trailing`)
	result := env.Invoke("", "localnet", "start")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "algod_network_template.json")
	assertContains(t, result.Output, "algorand localnet reset")
	assertRan(t, env, "docker compose up", false)
}

func TestLocalnetResetMigrationDoesNotIgnoreDownFailure(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	customDir := t.TempDir()
	dir := filepath.Join(customDir, "sandbox")
	legacyCompose := sandbox.DockerComposeYAML("algorand_sandbox")
	env.WriteFile(filepath.Join(dir, "docker-compose.yml"), legacyCompose)
	env.WriteFile(filepath.Join(dir, "algod_config.json"), sandbox.ConfigJSON())
	env.WriteFile(filepath.Join(dir, "algod_network_template.json"), sandbox.AlgodNetworkTemplate())
	env.Proc.BadExit("docker compose down")

	result := env.Invoke("", "localnet", "reset", "--config-dir", customDir)
	assertExitCode(t, result, 1)
	if got := env.ReadFile(filepath.Join(dir, "docker-compose.yml")); got != legacyCompose {
		t.Error("failed down still rewrote the compose file")
	}
	assertRan(t, env, "docker compose up", false)
}

func TestLocalnetNamedResetUpdateDownFailureDoesNotRewriteCompose(t *testing.T) {
	env := setupLocalnet(t)
	env.MockRunningLocalnet("sandbox_test")
	env.MockHealthSuccess()
	composePath := filepath.Join(env.SandboxDir("sandbox_test"), "docker-compose.yml")
	env.WriteFile(composePath, "custom")
	env.Proc.BadExit("docker compose down")

	result := env.Invoke("", "localnet", "reset", "--update")
	assertExitCode(t, result, 1)
	if got := env.ReadFile(composePath); got != "custom" {
		t.Errorf("failed down still rewrote the compose file: %q", got)
	}
	assertRan(t, env, "docker compose up", false)
}

func TestLocalnetResetUpdateMissingConfigRebuildsSourcesAndPulls(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	if builds := sourceBuilds(env); len(builds) != 1 {
		t.Fatalf("initial builds = %v", builds)
	}

	dir := env.SandboxDir("sandbox_foo")
	for _, file := range []string{"docker-compose.yml", "algod_config.json", "algod_network_template.json", "conduit.yml"} {
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
	}
	env.MockRunningLocalnet("sandbox_foo")
	env.Proc.Calls = nil

	assertExitCode(t, env.Invoke("", "localnet", "reset", "--update"), 0)
	if builds := sourceBuilds(env); len(builds) != 1 {
		t.Errorf("reset --update did not rebuild saved source: %v", builds)
	}
	assertRan(t, env, "docker compose pull --ignore-pull-failures --quiet conduit indexer-db indexer", true)
}

func TestLocalnetFailedUpAfterRecreateStopsPartialContainers(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo"), 0)
	env.Proc.Calls = nil
	env.Proc.BadExit("docker compose up")
	path := localnetConfigFile(env, `{"devMode":false}`)

	result := env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force")
	assertExitCode(t, result, 1)
	assertRan(t, env, "docker compose down", true)
	for _, call := range env.Proc.Calls {
		if call.String() == "docker compose stop" && filepath.Base(call.Dir) == "sandbox_foo" {
			return
		}
	}
	t.Errorf("partially started LocalNet was not stopped: %v", env.Proc.Commands())
}
