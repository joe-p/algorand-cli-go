package commands_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/testsupport"
)

const (
	commitA = "1111111111111111111111111111111111111111"
	commitB = "2222222222222222222222222222222222222222"
)

func buildArg(t *testing.T, call testsupport.Call, flag string) string {
	t.Helper()
	i := slices.Index(call.Command, flag)
	if i < 0 || i+1 >= len(call.Command) {
		t.Fatalf("%s missing from %v", flag, call.Command)
	}
	return call.Command[i+1]
}

// startRebuiltSource creates a LocalNet with an algod source build, then reruns
// the same config with the rebuilt image coming from newCommit.
func startRebuiltSource(t *testing.T, newCommit string, confirm bool, args ...string) *testsupport.Env {
	t.Helper()
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	first := sourceBuilds(env)[0]
	tag := buildArg(t, first, "--tag")
	dockerfile := strings.TrimPrefix(buildArg(t, first, "--label"), "org.algorand.localnet.dockerfile=")

	idInspect := "docker image inspect " + tag + " --format {{.Id}}"
	env.Proc.Set(idInspect, []string{"sha256:old"}, 0)
	env.Proc.Set("docker image inspect sha256:old", []string{dockerfile}, 0)
	env.Proc.Set("docker run --rm --entrypoint cat sha256:old", []string{commitA}, 0)
	env.Proc.Set("docker run --rm --entrypoint cat sha256:new", []string{newCommit}, 0)
	env.Proc.Set("docker build", nil, 0, func() { env.Proc.Set(idInspect, []string{"sha256:new"}, 0) })
	env.Proc.Calls = nil
	env.ConfirmCalls = nil
	env.ConfirmAnswer = confirm
	assertExitCode(t, env.Invoke("", append([]string{"localnet", "start", "--name", "foo", "--config", path}, args...)...), 0)
	if len(sourceBuilds(env)) != 1 {
		t.Fatalf("rerun did not rebuild: %v", env.Proc.Commands())
	}
	return env
}

func TestLocalnetSourceRebuildSameCommitKeepsChain(t *testing.T) {
	env := startRebuiltSource(t, commitA, true)
	if len(env.ConfirmCalls) != 0 {
		t.Errorf("unchanged source prompted: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", false)
	if !slices.ContainsFunc(env.Proc.Commands(), func(c string) bool { return strings.HasPrefix(c, "docker tag sha256:old ") }) {
		t.Errorf("previous image was not restored: %v", env.Proc.Commands())
	}
	assertRan(t, env, "docker image rm sha256:new", true)
}

func TestLocalnetSourceRebuildNewCommitPromptsBeforeReset(t *testing.T) {
	env := startRebuiltSource(t, commitB, true)
	if len(env.ConfirmCalls) != 1 || !strings.Contains(env.ConfirmCalls[0].Message, "source changes") {
		t.Fatalf("expected a reset prompt for the new commit: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", true)
	assertRan(t, env, "docker image rm sha256:new", false)
}

func TestLocalnetSourceRebuildNewCommitForceResetsWithoutPrompt(t *testing.T) {
	env := startRebuiltSource(t, commitB, true, "--force")
	if len(env.ConfirmCalls) != 0 {
		t.Errorf("--force prompted: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", true)
}

func TestLocalnetSourceRebuildNewCommitDeclinedKeepsPreviousImage(t *testing.T) {
	env := startRebuiltSource(t, commitB, false)
	if len(env.ConfirmCalls) != 1 {
		t.Fatalf("expected one reset prompt: %v", env.ConfirmCalls)
	}
	if !slices.ContainsFunc(env.Proc.Commands(), func(c string) bool { return strings.HasPrefix(c, "docker tag sha256:old ") }) {
		t.Errorf("previous image was not restored: %v", env.Proc.Commands())
	}
	assertRan(t, env, "docker image rm sha256:new", true)
	assertRan(t, env, "docker compose down", false)
	assertRan(t, env, "docker compose up --detach --quiet-pull --wait", true)
}

func TestLocalnetPartialImageCheckDoesNotRefreshSharedCache(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.MockLocalnetUpToDate()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--check"), 0)
	cachePath := filepath.Join(env.AppStateDir(), "last-localnet-version-check")
	if _, err := os.Stat(cachePath); err == nil {
		t.Errorf("a check that skipped algod wrote the shared cache: %s", env.ReadFile(cachePath))
	}
}

func TestLocalnetFormattingOnlyTemplateDifferenceDoesNotPromptReset(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"devMode":true}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	templatePath := filepath.Join(env.SandboxDir("sandbox_foo"), "algod_network_template.json")
	env.WriteFile(templatePath, strings.Replace(env.ReadFile(templatePath), `"DevMode": true`, `"DevMode":true`, 1))
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	if len(env.ConfirmCalls) != 0 {
		t.Errorf("formatting-only difference prompted a reset: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", false)
}
