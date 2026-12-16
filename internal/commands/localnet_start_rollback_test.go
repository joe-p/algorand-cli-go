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

func TestLocalnetSourceImageTagsArePerConfigDirectory(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	defaultTag := buildArg(t, sourceBuilds(env)[0], "--tag")
	customDir := filepath.Join(env.Root, "custom")
	if err := os.Mkdir(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config-dir", customDir, "--config", path), 0)
	if customTag := buildArg(t, sourceBuilds(env)[0], "--tag"); customTag == defaultTag {
		t.Errorf("same-named LocalNets in different directories share the image tag %s", customTag)
	}
}

func TestLocalnetStartSettingsWithoutNetworkTemplateAsksForReset(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.WriteLatestCompose("sandbox")
	if err := os.Remove(filepath.Join(env.SandboxDir("sandbox"), "algod_network_template.json")); err != nil {
		t.Fatal(err)
	}
	path := localnetConfigFile(env, `{"vFuture":true}`)
	result := env.Invoke("", "localnet", "start", "--config", path)
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "has no algod_network_template.json")
	assertContains(t, result.Output, "algorand localnet reset")
}

func TestLocalnetImageStartingWithDashIsRejected(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	path := localnetConfigFile(env, `{"algodSource":{"image":"--all-tags"}}`)
	result := env.Invoke("", "localnet", "start", "--config", path)
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "must not start with '-'")
	assertRan(t, env, "docker pull", false)
}
