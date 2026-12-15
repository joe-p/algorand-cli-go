package conf

import (
	"fmt"
	"os"
	"strings"
)

const (
	envPrefix       = "ALGORAND_"
	legacyEnvPrefix = "ALGOKIT_"
)

// Getenv returns the value of an ALGORAND_* environment variable, falling back to the equivalent legacy ALGOKIT_*
// name. An empty value is treated as unset.
func Getenv(name string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	if !strings.HasPrefix(name, envPrefix) {
		return ""
	}
	return os.Getenv(legacyEnvPrefix + strings.TrimPrefix(name, envPrefix))
}

// ValidateEnv returns an error if an ALGORAND_* environment variable and its legacy ALGOKIT_* equivalent are both
// set to non-empty values.
func ValidateEnv() error {
	for _, entry := range os.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || value == "" || !strings.HasPrefix(name, legacyEnvPrefix) {
			continue
		}
		newName := envPrefix + strings.TrimPrefix(name, legacyEnvPrefix)
		if os.Getenv(newName) != "" {
			return fmt.Errorf("environment variables %s and %s cannot both be set", newName, name)
		}
	}
	return nil
}
