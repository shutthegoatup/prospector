package main

import (
	"io"
	"strings"
	"testing"
)

func run(t *testing.T, args ...string) error {
	t.Helper()
	cmd := root()
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	return cmd.ExecuteContext(t.Context())
}

// TestACommandThatNeedsNoDatabaseOpensNone: help, version and a mistyped command answer
// without DATABASE_URL.
func TestACommandThatNeedsNoDatabaseOpensNone(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("PROSPECTOR_ORG", "")
	for _, args := range [][]string{{}, {"help"}, {"--help"}, {"version"}, {"--version"}, {"secret-key", "2"}, {"user", "--help"}} {
		if err := run(t, args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, refused := range []struct {
		args []string
		says string
	}{
		{[]string{"frobnicate"}, "unknown command"},
		{[]string{"secret-key", "two"}, "whole number"},
		{[]string{"secret-key", "1", "2"}, "accepts at most 1 arg"},
		{[]string{"user", "add", "you@example.com"}, "requires at least 2 arg"},
		{[]string{"list"}, "needs an organisation"},
		{[]string{"user"}, "needs a subcommand"},
		{[]string{"user", "pasword", "you@example.com"}, `unknown command "pasword"`},
		{[]string{"key", "ad", "acme", "bot", "read"}, `unknown command "ad"`},
		{[]string{"list", "-org=acme"}, "unknown shorthand flag"},
		{[]string{"import", "--org=acme", "--dri=."}, "unknown flag"},
	} {
		if err := run(t, refused.args...); err == nil || !strings.Contains(err.Error(), refused.says) {
			t.Errorf("%v: %v, wanted %q", refused.args, err, refused.says)
		}
	}
}
