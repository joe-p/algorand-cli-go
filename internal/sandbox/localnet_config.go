package sandbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// LocalnetConfig contains user-supplied LocalNet settings. Settings are saved
// with the instance, so the input file is not needed on later starts.
type LocalnetConfig struct {
	Name          *string        `json:"name,omitempty"`
	AlgodSource   *AlgodSource   `json:"algodSource,omitempty"`
	IndexerSource *ServiceSource `json:"indexerSource,omitempty"`
	ConduitSource *ServiceSource `json:"conduitSource,omitempty"`
	DevMode       *bool          `json:"devMode,omitempty"`
	VFuture       *bool          `json:"vFuture,omitempty"`
}

func decodeStrictObject(raw json.RawMessage, allowed []string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, fmt.Errorf("expected a JSON object")
	}
	for key, val := range fields {
		if !slices.Contains(allowed, key) {
			return nil, fmt.Errorf("unknown field %q", key)
		}
		if bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
			return nil, fmt.Errorf("%s must not be null", key)
		}
	}
	return fields, nil
}

// ReadLocalnetConfig validates the file before any LocalNet is changed. The
// name's value is validated separately, by ValidateLocalnetConfigName.
// Relative paths are resolved against the CLI's working directory.
func ReadLocalnetConfig(path string) (*LocalnetConfig, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read LocalNet config %q: %w", path, err)
	}
	defer file.Close()

	invalid := func(err error) (*LocalnetConfig, error) {
		return nil, fmt.Errorf("invalid LocalNet config %q: %w", path, err)
	}
	var raw json.RawMessage
	decoder := json.NewDecoder(file)
	if err := decoder.Decode(&raw); err != nil {
		return invalid(err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return invalid(fmt.Errorf("expected a single JSON object"))
	}
	fields, err := decodeStrictObject(raw, []string{"name", "algodSource", "indexerSource", "conduitSource", "devMode", "vFuture"})
	if err != nil {
		return invalid(err)
	}
	if len(fields) == 0 {
		return invalid(fmt.Errorf("config must contain name, algodSource, indexerSource, conduitSource, devMode, or vFuture"))
	}
	var config LocalnetConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return invalid(err)
	}
	for _, service := range []struct {
		name   string
		source *ServiceSource
	}{
		{"algodSource", config.AlgodSource},
		{"indexerSource", config.IndexerSource},
		{"conduitSource", config.ConduitSource},
	} {
		if service.source == nil {
			continue
		}
		srcFields, err := decodeStrictObject(fields[service.name], []string{"repo", "ref", "image"})
		if err != nil {
			return invalid(fmt.Errorf("%s: %w", service.name, err))
		}
		_, hasImage := srcFields["image"]
		_, hasRepo := srcFields["repo"]
		_, hasRef := srcFields["ref"]
		if hasImage {
			if hasRepo || hasRef {
				return invalid(fmt.Errorf("%s.image cannot be combined with repo or ref", service.name))
			}
			if err := validateServiceImage(service.source.Image); err != nil {
				return invalid(fmt.Errorf("%s: %w", service.name, err))
			}
			continue
		}
		if !hasRepo && !hasRef {
			return invalid(fmt.Errorf("%s must contain repo or ref, or image", service.name))
		}
		if hasRepo {
			if err := validateSourceText(service.name+".repo", service.source.Repo); err != nil {
				return invalid(err)
			}
		}
		if hasRef {
			if err := validateSourceText(service.name+".ref", service.source.Ref); err != nil {
				return invalid(err)
			}
		}
	}
	return &config, nil
}

// ValidateLocalnetConfigName checks the name from the LocalNet config at path
// before it is used to select a LocalNet.
func ValidateLocalnetConfigName(path, name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("invalid LocalNet config %q: name must not be blank", path)
	}
	if err := ValidateLocalnetName(name); err != nil {
		return fmt.Errorf("invalid LocalNet config %q: %w", path, err)
	}
	return nil
}
