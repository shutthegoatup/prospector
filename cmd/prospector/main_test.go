package main

import (
	"strings"
	"testing"
)

// TestACommandThatNeedsNoDatabaseOpensNone: help, version and a mistyped command answer
// without DATABASE_URL, and each command is in one table only.
func TestACommandThatNeedsNoDatabaseOpensNone(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	for _, args := range [][]string{{"help"}, {"version"}, {"secret-key", "2"}} {
		if err := run(t.Context(), args); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := run(t.Context(), []string{"frobnicate"}); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("a mistyped command: %v", err)
	}
	if err := run(t.Context(), []string{"secret-key", "two"}); err == nil {
		t.Error("secret-key took a version that isn't a number")
	}
	for name := range storeCommands {
		if _, ok := orgCommands[name]; ok {
			t.Errorf("%s is in two tables", name)
		}
		if _, ok := plainCommands[name]; ok {
			t.Errorf("%s is in two tables", name)
		}
	}
	for name := range orgCommands {
		if _, ok := plainCommands[name]; ok {
			t.Errorf("%s is in two tables", name)
		}
	}
}
