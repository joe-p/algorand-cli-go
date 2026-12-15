package commands_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalnetSourceImageTagsArePerLocalnet(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	fooTag := buildArg(t, sourceBuilds(env)[0], "--tag")
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "bar", "--config", path), 0)
	barTag := buildArg(t, sourceBuilds(env)[0], "--tag")
	if fooTag == barTag {
		t.Errorf("LocalNets building the same source share the image tag %s", fooTag)
	}
	compose := env.ReadFile(filepath.Join(env.SandboxDir("sandbox_bar"), "docker-compose.yml"))
	assertContains(t, compose, "image: "+barTag+"\n")
}

func TestLocalnetFailedStartRestoresConfiguration(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo"), 0)
	dir := env.SandboxDir("sandbox_foo")
	compose := env.ReadFile(filepath.Join(dir, "docker-compose.yml"))
	template := env.ReadFile(filepath.Join(dir, "algod_network_template.json"))

	// Stopping the other LocalNet happens after the configuration is applied,
	// so its failure must roll the configuration back.
	env.MockRunningLocalnet("sandbox_bar")
	env.Proc.BadExit("docker compose stop")
	path := localnetConfigFile(env, `{"algodSource":{"ref":"feature/test"},"vFuture":true}`)
	if result := env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force"); result.ExitCode == 0 {
		t.Fatal("expected start to fail")
	}
	if got := env.ReadFile(filepath.Join(dir, "docker-compose.yml")); got != compose {
		t.Errorf("failed start left the compose file changed:\n%s", got)
	}
	if got := env.ReadFile(filepath.Join(dir, "algod_network_template.json")); got != template {
		t.Errorf("failed start left the network template changed:\n%s", got)
	}
	for _, file := range []string{"algod-source.json", "localnet-settings.json"} {
		if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
			t.Errorf("failed start left %s saved: %v", file, err)
		}
	}
	assertRan(t, env, "docker compose down", false)
}

func TestLocalnetFailedNewLocalnetStartRemovesConfiguration(t *testing.T) {
	env := setupLocalnet(t)
	env.MockRunningLocalnet("sandbox_bar")
	env.Proc.BadExit("docker compose stop")
	path := localnetConfigFile(env, `{"algodSource":{"ref":"feature/test"}}`)
	if result := env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force"); result.ExitCode == 0 {
		t.Fatal("expected start to fail")
	}
	dir := env.SandboxDir("sandbox_foo")
	for _, file := range []string{"docker-compose.yml", "algod-source.json", "algod_network_template.json"} {
		if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
			t.Errorf("failed start left %s behind: %v", file, err)
		}
	}
}

func TestLocalnetDeclinedDevOverrideWithSavedSettingsStillStarts(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"devMode":false}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	env.Proc.Calls = nil
	env.ConfirmAnswer = false

	result := env.Invoke("", "localnet", "start", "--name", "foo", "--dev")

	assertExitCode(t, result, 0)
	if len(env.ConfirmCalls) != 1 || !strings.Contains(env.ConfirmCalls[0].Message, "restart 'LocalNet' to apply 'DevMode'") {
		t.Errorf("expected one DevMode restart prompt: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", false)
	assertRan(t, env, "docker compose up --detach --quiet-pull --wait", true)
	assertNetworkSettings(t, env, "sandbox_foo", true, false)
}

func TestLocalnetUpdateWithoutDefaultImagesKeepsVersionCache(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"image":"custom/algod:dev"},"indexerSource":{"image":"custom/indexer:dev"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	cachePath := filepath.Join(env.AppStateDir(), "last-localnet-version-check")
	const cache = `{"indexer_outdated": false, "algod_outdated": false, "indexer_checked_at": 1000, "algod_checked_at": 2000}`
	env.WriteFile(cachePath, cache)
	env.MockRunningLocalnet("sandbox_foo")
	assertExitCode(t, env.Invoke("", "localnet", "reset", "--update"), 0)
	if got := env.ReadFile(cachePath); got != cache {
		t.Errorf("update without default images rewrote the version cache: %s", got)
	}
}

func TestLocalnetConfigKeepsNamedLocalnetCompose(t *testing.T) {
	env := setupLocalnet(t)
	env.MockRunningLocalnet("sandbox_foo")
	env.MockHealthSuccess()
	env.WriteLatestCompose("sandbox_foo")
	composePath := filepath.Join(env.SandboxDir("sandbox_foo"), "docker-compose.yml")
	edited := env.ReadFile(composePath) + "# hand edit\n"
	env.WriteFile(composePath, edited)

	assertExitCode(t, env.Invoke("", "localnet", "config", "podman", "--force"), 0)

	if got := env.ReadFile(composePath); got != edited {
		t.Error("switching engines overwrote the named LocalNet's compose file")
	}
	assertRan(t, env, "podman compose up --detach --quiet-pull", true)
}
