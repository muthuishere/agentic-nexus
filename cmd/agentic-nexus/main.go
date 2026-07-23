// Command agentic-nexus is the entry point for the agentic-nexus platform.
//
// STATUS: early / foundation. This is the scaffold — the platform layer
// (workflows, storage-backed memory, knowledge-graph grounding, evals,
// playground, deployers) is on the roadmap. See README.md and docs/VISION.md.
//
// The agent runtime it builds on is the shipped toolnexus Go port
// (github.com/muthuishere/toolnexus/golang); grounding builds on ctx-optimize.
package main

import (
	"fmt"
	"os"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "0.0.0-dev"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println("agentic-nexus", version)
		return
	}
	fmt.Println("agentic-nexus", version, "— early foundation")
	fmt.Println("A Go-first, knowledge-graph-grounded agent platform.")
	fmt.Println("Built on toolnexus (portable 6-language agent core) + ctx-optimize (knowledge graph).")
	fmt.Println()
	fmt.Println("Status & roadmap: see README.md and docs/VISION.md")
}
