package commands_test

import "testing"

func TestLocalnetRejectsLegacyContainers(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockLegacyRunningLocalnet("sandbox")

	result := env.Invoke("", "localnet", "start")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "Legacy algokit_sandbox* containers are running")
	assertRan(t, env, "docker compose up", false)
}

func TestLocalnetRejectsMixedLegacyAndCurrentContainers(t *testing.T) {
	env := setupLocalnet(t)
	env.MockRunningLocalnet("sandbox")
	env.MockLegacyRunningLocalnet("sandbox_test")

	result := env.Invoke("", "localnet", "status")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "Both legacy algokit_sandbox* and current algorand_sandbox* LocalNet containers are running")
}

func TestGoalRejectsLegacyContainers(t *testing.T) {
	env, cwd := setupGoal(t)
	env.MockLegacyRunningLocalnet("sandbox")

	result := env.Invoke(cwd, "goal", "node", "status")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "Legacy algokit_sandbox* containers are running")
	if calls := goalCalls(env); len(calls) != 0 {
		t.Errorf("goal shouldn't run: %v", calls)
	}
}
