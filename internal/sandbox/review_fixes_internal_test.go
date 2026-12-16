package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceImageDefinitionCRLF(t *testing.T) {
	compose := "services:\r\n  algod:\r\n    image: algorand/algod:latest\r\n    ports:\r\n"
	updated, found := replaceImageDefinition(compose, "    image: algorand/algod:latest", "    image: local:tag\n    pull_policy: never")
	if !found {
		t.Fatal("CRLF image definition was not found")
	}
	want := "services:\r\n  algod:\r\n    image: local:tag\r\n    pull_policy: never\r\n    ports:\r\n"
	if updated != want {
		t.Errorf("got %q, want %q", updated, want)
	}
}

func TestResolveDirectoryStableBeforeCreation(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	dir := filepath.Join(link, "sandbox_foo")
	before := resolveDirectory(dir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if after := resolveDirectory(dir); before != after {
		t.Errorf("resolved directory changed after creation: %s -> %s", before, after)
	}
}

func TestEffectiveNetworkSettingsDoesNotInferVFuture(t *testing.T) {
	template := `{"Genesis": {"DevMode": false, "ConsensusProtocol": "future"}}`
	effective, err := effectiveNetworkSettings(template, NetworkSettings{}, NetworkSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if effective.VFuture != nil {
		t.Errorf("hand-set future protocol was saved as vFuture=%v", *effective.VFuture)
	}
	vFuture := true
	effective, err = effectiveNetworkSettings(template, NetworkSettings{}, NetworkSettings{VFuture: &vFuture})
	if err != nil {
		t.Fatal(err)
	}
	if effective.VFuture == nil || !*effective.VFuture {
		t.Error("saved vFuture was not kept")
	}
}
