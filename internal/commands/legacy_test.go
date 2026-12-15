package commands_test

import (
	"path/filepath"
	"testing"
)

func TestLocalnetRejectsLegacyContainers(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockLegacyRunningLocalnet("sandbox")

	result := env.Invoke("", "localnet", "start")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "Legacy algokit_sandbox* containers are running")
	assertContains(t, result.Output, "algorand localnet stop --legacy")
	assertRan(t, env, "docker compose up", false)
}

func TestLocalnetRejectsMixedLegacyAndCurrentContainers(t *testing.T) {
	env := setupLocalnet(t)
	env.MockRunningLocalnet("sandbox")
	env.MockLegacyRunningLocalnet("sandbox_test")

	result := env.Invoke("", "localnet", "status")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "Both legacy algokit_sandbox* and current algorand_sandbox* LocalNet containers are running")
	assertContains(t, result.Output, "algorand localnet stop --legacy")
}

func TestGoalRejectsLegacyContainers(t *testing.T) {
	env, cwd := setupGoal(t)
	env.MockLegacyRunningLocalnet("sandbox")

	result := env.Invoke(cwd, "goal", "node", "status")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "Legacy algokit_sandbox* containers are running")
	assertContains(t, result.Output, "algorand localnet stop --legacy")
	if calls := goalCalls(env); len(calls) != 0 {
		t.Errorf("goal shouldn't run: %v", calls)
	}
}

func TestLocalnetStopLegacy(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockLegacyRunningLocalnet("sandbox")

	result := env.Invoke("", "localnet", "stop", "--legacy")

	assertExitCode(t, result, 0)
	assertContains(t, result.Output, "Legacy Algokit LocalNet stopped.")
	legacyDir := filepath.Join(env.AppConfigDir(), "..", "algokit", "sandbox")
	stopped := false
	for _, call := range env.Proc.Calls {
		if call.String() == "docker compose stop" && call.Dir == legacyDir {
			stopped = true
		}
	}
	if !stopped {
		t.Errorf("legacy sandbox wasn't stopped: %v", env.Proc.Calls)
	}
}

func TestLocalnetStopLegacyNotRunning(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()

	result := env.Invoke("", "localnet", "stop", "--legacy")

	assertExitCode(t, result, 0)
	assertContains(t, result.Output, "Legacy Algokit LocalNet is not running")
	assertRan(t, env, "docker compose stop", false)
}
