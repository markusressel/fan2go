package cmd

import (
	"os"
	"testing"
)

// TestMain makes sure that no test hands back the fans of the machine (with the database at the default dbPath):
// tests that check the hand back replace handBackFans (see runRootCommandWithConfigPath).
func TestMain(m *testing.M) {
	handBackFans = func(dbPath string, configured map[string]bool) {}
	os.Exit(m.Run())
}
