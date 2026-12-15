package commands_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLocalnetMissingImageFailsBeforeRecreatingNetwork(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo"), 0)
	composePath := filepath.Join(env.SandboxDir("sandbox_foo"), "docker-compose.yml")
	compose := env.ReadFile(composePath)

	env.Proc.BadExit("docker image inspect myorg/algod:typo")
	env.Proc.BadExit("docker pull myorg/algod:typo")
	env.Proc.Calls = nil
	path := localnetConfigFile(env, `{"algodSource":{"image":"myorg/algod:typo"}}`)
	result := env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "Failed to pull the algod image myorg/algod:typo")
	assertRan(t, env, "docker compose down", false)
	assertRan(t, env, "docker compose up --detach --quiet-pull --wait", false)
	if got := env.ReadFile(composePath); got != compose {
		t.Error("failed image selection changed the compose file")
	}
	if _, err := os.Stat(filepath.Join(env.SandboxDir("sandbox_foo"), "algod-source.json")); !os.IsNotExist(err) {
		t.Error("failed image selection was saved")
	}
}

func TestLocalnetMissingImageIsPulledBeforeStart(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.Proc.BadExit("docker image inspect myorg/algod:ok")
	path := localnetConfigFile(env, `{"algodSource":{"image":"myorg/algod:ok"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	assertRan(t, env, "docker pull myorg/algod:ok", true)
}

func TestLocalnetConfigNameOverriddenByFlagIsNotValidated(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"name":"Team.Net","devMode":true}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "dev", "--config", path), 0)
	if _, err := os.Stat(filepath.Join(env.AppConfigDir(), "sandbox_dev")); err != nil {
		t.Errorf("name flag directory wasn't created: %v", err)
	}
}

func TestLocalnetNoDevFlagSurvivesRegeneration(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--no-dev"), 0)
	env.MockRunningLocalnet("sandbox_foo")
	assertExitCode(t, env.Invoke("", "localnet", "reset", "--update"), 0)
	assertNetworkSettings(t, env, "sandbox_foo", false, false)
}

func TestLocalnetCorruptSavedMetadataNamesFile(t *testing.T) {
	for _, file := range []string{"localnet-settings.json", "algod-source.json"} {
		t.Run(file, func(t *testing.T) {
			env := setupLocalnet(t)
			env.MockNoRunningLocalnet()
			env.MockHealthSuccess()
			assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo"), 0)
			env.WriteFile(filepath.Join(env.SandboxDir("sandbox_foo"), file), "{")
			result := env.Invoke("", "localnet", "start", "--name", "foo")
			assertExitCode(t, result, 1)
			assertContains(t, result.Output, file)
			assertContains(t, result.Output, "fix or delete the file")
		})
	}
}
