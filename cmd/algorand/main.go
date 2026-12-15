// Command algorand is a Go port of the Algorand CLI's localnet and goal commands.
package main

import (
	"os"

	"github.com/joe-p/algorand-cli-go/internal/commands"
)

func main() {
	os.Exit(commands.Main(os.Args[1:]))
}
