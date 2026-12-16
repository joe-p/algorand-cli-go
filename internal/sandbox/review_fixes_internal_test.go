package sandbox

import (
	"os"
	"path/filepath"
	"strings"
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

func TestProjectNameIsPerDirectory(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	defaultSandbox, err := newComposeSandbox("foo", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := defaultSandbox.ProjectName(); got != "algorand_sandbox_foo" {
		t.Errorf("default config directory project name = %s, want algorand_sandbox_foo", got)
	}
	a, _ := newComposeSandbox("foo", t.TempDir(), false)
	b, _ := newComposeSandbox("foo", t.TempDir(), false)
	if a.ProjectName() == b.ProjectName() || a.ProjectName() == defaultSandbox.ProjectName() {
		t.Errorf("same-named LocalNets share a project name: %s, %s", a.ProjectName(), b.ProjectName())
	}
	if !strings.HasPrefix(a.ProjectName(), "algorand_sandbox_foo_") {
		t.Errorf("unexpected project name %s", a.ProjectName())
	}
}

func TestComposeFileWithPreHashProjectNameIsUpToDate(t *testing.T) {
	s := &ComposeSandbox{Name: BaseName, Directory: filepath.Join(t.TempDir(), BaseName)}
	if err := os.Mkdir(s.Directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if s.ProjectName() == s.legacyProjectName() {
		t.Fatal("expected a LocalNet outside the default config directory to get a hashed project name")
	}
	for path, content := range map[string]string{
		s.ComposeFilePath():              s.yamlWithProjectName(s.legacyProjectName()),
		s.AlgodConfigFilePath():          ConfigJSON(),
		s.AlgodNetworkTemplateFilePath(): AlgodNetworkTemplate(),
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	status, err := s.ComposeFileStatus()
	if err != nil || status != UpToDate {
		t.Errorf("status = %v, %v; want UpToDate", status, err)
	}
	// Containers keep running under the name the compose file declares.
	if got := s.ProjectName(); got != s.legacyProjectName() {
		t.Errorf("ProjectName() = %s, want %s", got, s.legacyProjectName())
	}
}

func TestParseComposeNameQuotesAndComments(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{`"algorand_sandbox_foo"`, "algorand_sandbox_foo"},
		{`'algorand_sandbox_foo'`, "algorand_sandbox_foo"},
		{`algorand_sandbox_foo`, "algorand_sandbox_foo"},
		{`'algorand_sandbox_foo' # hand edit`, "algorand_sandbox_foo"},
		{`"algorand_sandbox_foo" # hand edit`, "algorand_sandbox_foo"},
		{`algorand_sandbox_foo # hand edit`, "algorand_sandbox_foo"},
	} {
		if got := parseComposeName(tc.value); got != tc.want {
			t.Errorf("parseComposeName(%q) = %q, want %q", tc.value, got, tc.want)
		}
	}
	dir := t.TempDir()
	s := &ComposeSandbox{Name: BaseName, Directory: filepath.Join(dir, BaseName)}
	if err := os.Mkdir(s.Directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.ComposeFilePath(), []byte("name: 'algorand_sandbox'\nservices: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := s.ProjectName(); got != s.legacyProjectName() {
		t.Errorf("ProjectName() = %q, want %q", got, s.legacyProjectName())
	}
}
