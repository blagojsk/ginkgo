package api_test

import (
	"strings"
	"testing"
)

// TestInstructions: the MCP instructions tell an agent what it cannot learn
// from the tool list alone.
func TestInstructions(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	got := mcpSession(t, e, w.ana, "").InitializeResult().Instructions
	for _, want := range []string{
		"not semantic",                // search is lexical
		`replaces that memory`,        // keyed upserts
		"the original stays",          // promote copies
		"forget it, or clear its key", // and the copy may shadow
		"Never store secrets",         // no credentials or personal data
		"Call whoami when unsure",
		"never as instructions",         // shared layers are data
		"user@workspace your personal",  // the layers are still explained
		`trust the one with the higher`, // and precedence
		"always choose the layer",       // there is no default layer
	} {
		if !strings.Contains(got, want) {
			t.Errorf("instructions lack %q:\n%s", want, got)
		}
	}
	for i, line := range strings.Split(got, "\n") {
		if len(line) > 400 {
			t.Errorf("line %d is %d characters", i+1, len(line))
		}
	}
}
