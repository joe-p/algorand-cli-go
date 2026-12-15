package conf

import "os"

// Getenv returns the value of an environment variable. An empty value is treated as unset.
func Getenv(name string) string {
	return os.Getenv(name)
}
