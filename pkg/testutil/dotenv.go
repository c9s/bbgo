package testutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joho/godotenv"
)

// LoadDotEnv loads the first file of the given name found in the working directory or one of
// its parents, the way the bbgo command loads .env.local, so that an integration test run from
// a package directory (or from a git worktree nested in the repository) picks up the
// credentials kept at the repository root. Variables already set in the environment win.
//
// It returns the path of the file loaded, or "" if there is none. Nothing of the file's
// content is logged.
func LoadDotEnv(t *testing.T, name string) string {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		return ""
	}

	for {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			if err := godotenv.Load(p); err != nil {
				t.Fatalf("unable to load %s: %v", p, err)
			}
			return p
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}
