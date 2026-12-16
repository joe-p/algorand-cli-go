package commands_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/sandbox"
)

func TestLocalnetResetIgnoresDownFailureWithoutRebuild(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start"), 0)
	env.MockRunningLocalnet("sandbox")
	env.Proc.BadExit("docker compose down")
	assertExitCode(t, env.Invoke("", "localnet", "reset"), 0)
	assertRan(t, env, "docker compose up --detach --quiet-pull --wait", true)
}

func TestLocalnetSameNameInAnotherDirectoryUsesSeparateProject(t *testing.T) {
	env := setupLocalnet(t)
	env.MockHealthSuccess()
	env.MockRunningLocalnet("sandbox")
	customDir := t.TempDir()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--config-dir", customDir, "--force"), 0)
	// The default LocalNet uses the same ports, so it is stopped first.
	assertRan(t, env, "docker compose stop", true)
	compose := env.ReadFile(filepath.Join(customDir, "sandbox", "docker-compose.yml"))
	if strings.Contains(compose, `name: "algorand_sandbox"`+"\n") {
		t.Errorf("LocalNet in another directory reuses the default project name:\n%s", compose)
	}
	assertContains(t, compose, `name: "algorand_sandbox_`)
}

func TestLocalnetSourceTagStableAcrossSymlinkedConfigDir(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config-dir", link, "--config", path), 0)
	builds := sourceBuilds(env)
	if len(builds) != 1 {
		t.Fatalf("expected one source build, got %d", len(builds))
	}
	tag := buildArg(t, builds[0], "--tag")
	compose := env.ReadFile(filepath.Join(real, "sandbox_foo", "docker-compose.yml"))
	assertContains(t, compose, "image: "+tag+"\n")
}

func TestLocalnetForceDoesNotRecreateForImpliedDevMode(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start"), 0)
	// A network switched to --no-dev by an older version has no saved settings.
	templatePath := filepath.Join(env.SandboxDir("sandbox"), "algod_network_template.json")
	env.WriteFile(templatePath, strings.Replace(env.ReadFile(templatePath), `"DevMode": true`, `"DevMode": false`, 1))
	env.MockRunningLocalnet("sandbox")
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--force"), 0)
	assertRan(t, env, "docker compose down", false)
	assertRan(t, env, "docker compose up --detach --quiet-pull --wait", true)
}

func TestLocalnetForceWithExplicitDevFlagRecreates(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start"), 0)
	env.MockRunningLocalnet("sandbox")
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--no-dev", "--force"), 0)
	assertRan(t, env, "docker compose down", true)
}

func TestLocalnetMalformedTemplateSuggestsReset(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--no-dev"), 0)
	env.WriteFile(filepath.Join(env.SandboxDir("sandbox"), "algod_network_template.json"), "{not json")
	result := env.Invoke("", "localnet", "start")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "algod_network_template.json")
	assertContains(t, result.Output, "algorand localnet reset")
}

func TestLocalnetLegacyContainersRejectedBeforeSourceBuild(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockLegacyRunningLocalnet("sandbox")
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	result := env.Invoke("", "localnet", "start", "--name", "foo", "--config", path)
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "Legacy algokit_sandbox* containers are running")
	if builds := sourceBuilds(env); len(builds) != 0 {
		t.Errorf("built before rejecting legacy containers: %v", builds)
	}
}

func TestLocalnetRunningInNonSandboxDirectoryUsesThatDirectory(t *testing.T) {
	env := setupLocalnet(t)
	dir := filepath.Join(t.TempDir(), "custom")
	env.WriteFile(filepath.Join(dir, "docker-compose.yml"), sandbox.DockerComposeYAML("algorand_sandbox_x"))
	composeFile, _ := json.Marshal(filepath.Join(dir, "docker-compose.yml"))
	env.Proc.Set("docker compose ls --format json --filter name=algorand_sandbox*", []string{
		fmt.Sprintf(`[{"Name": "algorand_sandbox_x", "Status": "running", "ConfigFiles": %s}]`, composeFile),
	}, 0)
	env.Proc.Set("docker compose ls --format json --filter name=algokit_sandbox*", []string{"[]"}, 0)
	assertExitCode(t, env.Invoke("", "localnet", "stop"), 0)
	for _, call := range env.Proc.Calls {
		if call.String() == "docker compose stop" {
			if call.Dir != dir {
				t.Errorf("stop ran in %s, want %s", call.Dir, dir)
			}
			return
		}
	}
	t.Errorf("LocalNet was not stopped: %v", env.Proc.Commands())
}

func TestLocalnetResetMigratesPreHashProjectName(t *testing.T) {
	env := setupLocalnet(t)
	env.MockHealthSuccess()
	customDir := t.TempDir()
	dir := filepath.Join(customDir, "sandbox")
	env.WriteFile(filepath.Join(dir, "docker-compose.yml"), sandbox.DockerComposeYAML("algorand_sandbox"))
	env.WriteFile(filepath.Join(dir, "algod_config.json"), sandbox.ConfigJSON())
	env.WriteFile(filepath.Join(dir, "algod_network_template.json"), sandbox.AlgodNetworkTemplate())
	composeFile, _ := json.Marshal(filepath.Join(dir, "docker-compose.yml"))
	env.Proc.Set("docker compose ls --format json --filter name=algorand_sandbox*", []string{
		fmt.Sprintf(`[{"Name": "algorand_sandbox", "Status": "running", "ConfigFiles": %s}]`, composeFile),
	}, 0)
	env.Proc.Set("docker compose ls --format json --filter name=algokit_sandbox*", []string{"[]"}, 0)

	// Starting keeps the existing project rather than asking for a reset.
	result := env.Invoke("", "localnet", "start", "--config-dir", customDir)
	assertExitCode(t, result, 0)
	assertNotContains(t, result.Output, "out of date")

	assertExitCode(t, env.Invoke("", "localnet", "reset"), 0)
	compose := env.ReadFile(filepath.Join(dir, "docker-compose.yml"))
	assertContains(t, compose, `name: "algorand_sandbox_`)
}

func TestLocalnetConfigEngineSwitchDownFailureLeavesEngineUnchanged(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start"), 0)
	env.MockRunningLocalnet("sandbox")
	env.Proc.BadExit("docker compose down")
	assertExitCode(t, env.Invoke("", "localnet", "config", "podman", "--force"), 1)
	assertRan(t, env, "podman compose up --detach --quiet-pull", false)
	if _, err := os.Stat(filepath.Join(env.AppConfigDir(), "active-container-engine")); !os.IsNotExist(err) {
		t.Errorf("failed engine switch saved the new engine: %v", err)
	}
}
