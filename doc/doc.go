// Package doc holds the language reference written for AI agents, mshell.md,
// which is built into the msh binary.
package doc

import _ "embed"

// AgentHelp is the text of mshell.md.
//
//go:embed mshell.md
var AgentHelp string
