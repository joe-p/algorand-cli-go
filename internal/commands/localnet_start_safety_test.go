package commands_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/testsupport"
)

func restoredPreviousImage(env *testsupport.Env) bool {
	return slices.ContainsFunc(env.Proc.Commands(), func(c string) bool { return strings.HasPrefix(c, "docker tag sha256:old ") })
}

func TestLocalnetFailedStartRestoresRebuiltImage(t *testing.T) {
	t.Run("declined stop of another LocalNet", func(t *testing.T) {
		env, path := prepareRebuiltSource(t, commitB)
		env.MockRunningLocalnet("sandbox_bar")
		// Declining to stop the other LocalNet is asked before building, so
		// nothing is built and no image needs restoring.
		env.ConfirmFunc = func(string) bool { return false }
		if result := env.Invoke("", "localnet", "start", "--name", "foo", "--config", path); result.ExitCode == 0 {
			t.Fatal("expected start to fail")
		}
		if builds := sourceBuilds(env); len(builds) != 0 {
			t.Errorf("built before asking to stop the other LocalNet: %v", builds)
		}
		if restoredPreviousImage(env) {
			t.Errorf("restored an image although nothing was built: %v", env.Proc.Commands())
		}
	})
	t.Run("failed stop of another LocalNet", func(t *testing.T) {
		env, path := prepareRebuiltSource(t, commitB)
		env.MockRunningLocalnet("sandbox_bar")
		env.Proc.BadExit("docker compose stop")
		if result := env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force"); result.ExitCode == 0 {
			t.Fatal("expected start to fail")
		}
		if !restoredPreviousImage(env) {
			t.Errorf("previous image was not restored: %v", env.Proc.Commands())
		}
		assertRan(t, env, "docker compose down", false)
	})
	t.Run("successful start keeps the new image", func(t *testing.T) {
		env, path := prepareRebuiltSource(t, commitB)
		assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force"), 0)
		if restoredPreviousImage(env) {
			t.Errorf("new image was replaced after a successful start: %v", env.Proc.Commands())
		}
	})
}

func TestLocalnetUpdateIgnoresComposeStderr(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.Proc.SetStderr("docker compose config --services", []string{">>>> Executing external compose provider \"/usr/bin/docker-compose\" <<<<"})
	path := localnetConfigFile(env, `{"algodSource":{"ref":"feature/test"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "test", "--config", path), 0)
	env.MockRunningLocalnet("sandbox_test")
	assertExitCode(t, env.Invoke("", "localnet", "reset", "--update"), 0)
	assertRan(t, env, "docker compose pull --ignore-pull-failures --quiet conduit indexer-db indexer", true)
}

func TestLocalnetSourceImageLabelIgnoresStderr(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	first := sourceBuilds(env)[0]
	tag := buildArg(t, first, "--tag")
	dockerfile := strings.TrimPrefix(buildArg(t, first, "--label"), "org.algorand.localnet.dockerfile=")
	labelInspect := "docker image inspect " + tag + " --format {{index .Config.Labels \"org.algorand.localnet.dockerfile\"}}"
	env.Proc.Set(labelInspect, []string{dockerfile}, 0)
	env.Proc.SetStderr(labelInspect, []string{"WARN[0000] engine notice"})
	result := env.Invoke("", "localnet", "start", "--name", "foo")
	assertExitCode(t, result, 0)
	assertNotContains(t, result.Output, "built by a different version")
}

func TestLocalnetExplicitDefaultImageIsNoChange(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo"), 0)
	env.Proc.Calls = nil
	path := localnetConfigFile(env, `{"algodSource":{"image":"algorand/algod:latest"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	if len(env.ConfirmCalls) != 0 {
		t.Errorf("selecting the default image prompted: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", false)
	sourceFile := filepath.Join(env.SandboxDir("sandbox_foo"), "algod-source.json")
	if _, err := os.Stat(sourceFile); !os.IsNotExist(err) {
		t.Errorf("default image saved a source selection: %v", err)
	}
}

func TestLocalnetDefaultImageClearsCustomSelection(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	custom := localnetConfigFile(env, `{"algodSource":{"image":"custom/algod:dev"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", custom), 0)
	sourceFile := filepath.Join(env.SandboxDir("sandbox_foo"), "algod-source.json")
	if _, err := os.Stat(sourceFile); err != nil {
		t.Fatalf("custom image was not saved: %v", err)
	}
	path := localnetConfigFile(env, `{"algodSource":{"image":"algorand/algod:latest"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force"), 0)
	if _, err := os.Stat(sourceFile); !os.IsNotExist(err) {
		t.Errorf("default image left the custom selection saved: %v", err)
	}
	compose := env.ReadFile(filepath.Join(env.SandboxDir("sandbox_foo"), "docker-compose.yml"))
	if !strings.Contains(compose, "\n    image: algorand/algod:latest\n") || strings.Contains(compose, "custom/algod") {
		t.Errorf("compose file does not use the default algod image:\n%s", compose)
	}
}

func TestLocalnetVFutureFalseKeepsHandPinnedProtocol(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo"), 0)
	template := filepath.Join(env.SandboxDir("sandbox_foo"), "algod_network_template.json")
	content := env.ReadFile(template)
	env.WriteFile(template, strings.Replace(content, `"Genesis": {`, `"Genesis": {
      "ConsensusProtocol": "future",`, 1))
	path := localnetConfigFile(env, `{"vFuture":false}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	assertNetworkSettings(t, env, "sandbox_foo", true, true)
	if len(env.ConfirmCalls) != 0 {
		t.Errorf("hand-pinned protocol prompted a reset: %v", env.ConfirmCalls)
	}
}

func TestLocalnetVFutureFalseUndoesVFuture(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", localnetConfigFile(env, `{"vFuture":true}`)), 0)
	assertNetworkSettings(t, env, "sandbox_foo", true, true)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", localnetConfigFile(env, `{"vFuture":false}`), "--force"), 0)
	assertNetworkSettings(t, env, "sandbox_foo", true, false)
}

func buildNonceArg(t *testing.T, call testsupport.Call) string {
	t.Helper()
	for _, arg := range call.Command {
		if nonce, ok := strings.CutPrefix(arg, "BUILD_NONCE="); ok {
			return nonce
		}
	}
	t.Fatalf("BUILD_NONCE missing from %v", call.Command)
	return ""
}

func TestLocalnetSourceBuildNonceFollowsRemoteCommit(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	lsRemote := "git ls-remote -- " + "https://github.com/algorand/go-algorand.git master"
	env.Proc.Set(lsRemote, []string{commitA + "\trefs/heads/master"}, 0)
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	first := buildNonceArg(t, sourceBuilds(env)[0])

	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	if again := buildNonceArg(t, sourceBuilds(env)[0]); again != first {
		t.Errorf("unchanged ref changed the build nonce: %q != %q", again, first)
	}

	env.Proc.Set(lsRemote, []string{commitB + "\trefs/heads/master"}, 0)
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force"), 0)
	if moved := buildNonceArg(t, sourceBuilds(env)[0]); moved == first {
		t.Error("moved ref kept the build nonce")
	}
}

func TestLocalnetSourceBuildNonceForCommitRef(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"`+commitA+`"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	if nonce := buildNonceArg(t, sourceBuilds(env)[0]); nonce != commitA {
		t.Errorf("commit ref nonce = %q, want the commit", nonce)
	}
	assertRan(t, env, "git ls-remote -- https://github.com/algorand/go-algorand.git "+commitA, false)
}

func TestLocalnetPartialSourceConfigStillChecksDefaultImages(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start"), 0)
	env.MockLocalnetOutOfDate()
	path := localnetConfigFile(env, `{"conduitSource":{"ref":"main"}}`)
	result := env.Invoke("", "localnet", "start", "--config", path, "--check", "--force")
	assertExitCode(t, result, 0)
	assertContains(t, result.Output, "indexer has a new version available")
	assertContains(t, result.Output, "algod has a new version available")
}
