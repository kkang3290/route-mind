// Command admin-contract prints the versioned management OpenAPI contract.
package main

import (
	"encoding/json"
	"github.com/kkang3290/route-mind/internal/controlplane"
	"os"
)

func main() {
	e := json.NewEncoder(os.Stdout)
	e.SetIndent("", "  ")
	if e.Encode(controlplane.AdminContract()) != nil {
		os.Exit(1)
	}
}
