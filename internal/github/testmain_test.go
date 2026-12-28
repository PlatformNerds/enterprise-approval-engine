package github

import (
	"os"
	"strings"
	"testing"
)

// TestMain removes what the Actions runner sets for the job that runs these
// tests, such as GITHUB_ACTOR_ID, so that every test only sees its own settings.
func TestMain(m *testing.M) {
	for _, e := range os.Environ() {
		name, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "INPUT_") {
			if err := os.Unsetenv(name); err != nil {
				panic(err)
			}
		}
	}
	os.Exit(m.Run())
}
