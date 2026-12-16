package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// networkTemplateWithSettings applies settings to a network template.
func networkTemplateWithSettings(content string, settings NetworkSettings) (string, error) {
	if settings.DevMode != nil {
		match := devModePattern.FindStringSubmatch(content)
		if match == nil {
			return "", fmt.Errorf("network template is missing Genesis.DevMode")
		}
		if (match[1] == "true") != *settings.DevMode {
			content = devModePattern.ReplaceAllLiteralString(content, fmt.Sprintf(`"DevMode": %t`, *settings.DevMode))
		}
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
	protocol := genesis["ConsensusProtocol"]
	if *settings.VFuture {
		if protocol == "future" {
			return content, nil
		}
		genesis["ConsensusProtocol"] = "future"
	} else {
		if protocol != "future" {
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

// NetworkSettingsChanged reports whether applying settings changes the network template.
func (s *ComposeSandbox) NetworkSettingsChanged(settings NetworkSettings) (bool, error) {
	content, err := os.ReadFile(s.AlgodNetworkTemplateFilePath())
	if err != nil {
		return false, err
	}
	updated, err := networkTemplateWithSettings(string(content), settings)
	return updated != string(content), err
}

// SetNetworkSettings updates the network template and persists settings so
// subsequent starts and regenerated configurations retain them.
func (s *ComposeSandbox) SetNetworkSettings(settings NetworkSettings) error {
	content, err := os.ReadFile(s.AlgodNetworkTemplateFilePath())
	if err != nil {
		return err
	}
	updated, err := networkTemplateWithSettings(string(content), settings)
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.AlgodNetworkTemplateFilePath(), []byte(updated), 0o644); err != nil {
		return err
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.networkSettingsPath(), append(data, '\n'), 0o600); err != nil {
		return err
	}
	s.Settings = settings
	return nil
}
