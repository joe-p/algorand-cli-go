package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// NetworkSettings are persisted independently of the algod image selection.
// Nil fields leave the existing network template setting unchanged.
type NetworkSettings struct {
	DevMode *bool `json:"devMode,omitempty"`
	VFuture *bool `json:"vFuture,omitempty"`
}

func (s *ComposeSandbox) networkSettingsPath() string {
	return filepath.Join(s.Directory, "localnet-settings.json")
}

func (s *ComposeSandbox) loadNetworkSettings() error {
	data, err := os.ReadFile(s.networkSettingsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &s.Settings); err != nil {
		return fmt.Errorf("invalid saved LocalNet settings in %s: %w; fix or delete the file "+
			"(deleting it reverts devMode and vFuture to their defaults the next time the configuration is regenerated)",
			s.networkSettingsPath(), err)
	}
	return nil
}

// networkTemplateWithSettings applies settings to a network template. saved are
// the settings previously applied by this CLI, used to tell a future protocol
// enabled through vFuture apart from one pinned by hand.
func networkTemplateWithSettings(content string, settings, saved NetworkSettings) (string, error) {
	if settings.DevMode != nil {
		if !devModePattern.MatchString(content) {
			return "", fmt.Errorf("network template is missing Genesis.DevMode")
		}
		content = devModePattern.ReplaceAllLiteralString(content, fmt.Sprintf(`"DevMode": %t`, *settings.DevMode))
	}
	if settings.VFuture == nil {
		return content, nil
	}
	// The upstream template contains an unquoted NUM_ROUNDS placeholder.
	const roundsPlaceholder = "__ALGORAND_NUM_ROUNDS__"
	var template map[string]any
	decoder := json.NewDecoder(strings.NewReader(strings.ReplaceAll(content, "NUM_ROUNDS", `"`+roundsPlaceholder+`"`)))
	decoder.UseNumber()
	if err := decoder.Decode(&template); err != nil {
		return "", err
	}
	genesis, ok := template["Genesis"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("network template is missing Genesis")
	}
	protocol, exists := genesis["ConsensusProtocol"]
	if *settings.VFuture {
		if protocol == "future" {
			return content, nil
		}
		genesis["ConsensusProtocol"] = "future"
	} else {
		// Only undo vFuture; a protocol pinned by hand is not ours to remove.
		if !exists || protocol != "future" || saved.VFuture == nil || !*saved.VFuture {
			return content, nil
		}
		delete(genesis, "ConsensusProtocol")
	}
	data, err := json.MarshalIndent(template, "", "  ")
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(data), `"`+roundsPlaceholder+`"`, "NUM_ROUNDS") + "\n", nil
}

// NetworkSettingsChanged checks whether applying settings changes genesis.
// Templates are compared by value, so formatting differences don't count.
func (s *ComposeSandbox) NetworkSettingsChanged(settings NetworkSettings) (bool, error) {
	content, err := os.ReadFile(s.AlgodNetworkTemplateFilePath())
	if err != nil {
		return false, err
	}
	updated, err := networkTemplateWithSettings(string(content), settings, s.Settings)
	if err != nil || updated == string(content) {
		return false, err
	}
	before, err := decodeNetworkTemplate(string(content))
	if err != nil {
		return false, err
	}
	after, err := decodeNetworkTemplate(updated)
	if err != nil {
		return false, err
	}
	return !reflect.DeepEqual(before, after), nil
}

// decodeNetworkTemplate parses a network template, keeping numbers as written.
func decodeNetworkTemplate(content string) (any, error) {
	var parsed any
	decoder := json.NewDecoder(strings.NewReader(strings.ReplaceAll(content, "NUM_ROUNDS", `"NUM_ROUNDS"`)))
	decoder.UseNumber()
	if err := decoder.Decode(&parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}

// effectiveNetworkSettings returns the toggles to save after applying settings,
// so regenerated templates keep them. DevMode is always explicit in the template.
// An unset vFuture is only saved when the template already uses the future
// protocol: saving false would undo a protocol later pinned by hand.
func effectiveNetworkSettings(content string, settings NetworkSettings) (NetworkSettings, error) {
	match := devModePattern.FindStringSubmatch(content)
	if match == nil {
		return NetworkSettings{}, fmt.Errorf("network template is missing Genesis.DevMode")
	}
	devMode := match[1] == "true"
	effective := NetworkSettings{DevMode: &devMode, VFuture: settings.VFuture}
	if effective.VFuture != nil {
		return effective, nil
	}
	template, err := decodeNetworkTemplate(content)
	if err != nil {
		return NetworkSettings{}, err
	}
	root, _ := template.(map[string]any)
	genesis, ok := root["Genesis"].(map[string]any)
	if !ok {
		return NetworkSettings{}, fmt.Errorf("network template is missing Genesis")
	}
	if genesis["ConsensusProtocol"] == "future" {
		vFuture := true
		effective.VFuture = &vFuture
	}
	return effective, nil
}

// SetNetworkSettings updates the network template and saves the effective
// toggles (see effectiveNetworkSettings) so starts and regenerated
// configurations retain omitted settings too.
func (s *ComposeSandbox) SetNetworkSettings(settings NetworkSettings) error {
	content, err := os.ReadFile(s.AlgodNetworkTemplateFilePath())
	if err != nil {
		return err
	}
	updated, err := networkTemplateWithSettings(string(content), settings, s.Settings)
	if err != nil {
		return err
	}
	effective, err := effectiveNetworkSettings(updated, settings)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(effective, "", "  ")
	if err != nil {
		return err
	}
	// Write both files atomically and restore the template if saving the
	// settings fails, so the template and saved settings never disagree.
	if err := writeFileAtomic(s.AlgodNetworkTemplateFilePath(), []byte(updated), 0o644); err != nil {
		return err
	}
	if err := writeFileAtomic(s.networkSettingsPath(), append(data, '\n'), 0o600); err != nil {
		_ = writeFileAtomic(s.AlgodNetworkTemplateFilePath(), content, 0o644)
		return err
	}
	s.Settings = effective
	return nil
}
