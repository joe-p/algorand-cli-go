package commands_test

import (
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/testsupport"
)

func TestRootUsesAlgorandCommandName(t *testing.T) {
	env := testsupport.Setup(t)

	version := env.InvokeRaw("", "--version")
	assertExitCode(t, version, 0)
	assertContains(t, version.Output, "algorand, version ")

	help := env.InvokeRaw("", "--help")
	assertExitCode(t, help, 0)
	assertContains(t, help.Output, "Usage: algorand [OPTIONS] COMMAND [ARGS]...")

	unknown := env.InvokeRaw("", "unknown")
	assertExitCode(t, unknown, 2)
	assertContains(t, unknown.Output, "Usage: algorand [OPTIONS] COMMAND [ARGS]...")
	assertContains(t, unknown.Output, "Try 'algorand -h' for help.")
}
