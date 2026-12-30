package v3

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNoV2APIEndpoints guards against the MAX v2 REST API coming back: no
// source file of the MAX adapter, no recorded request it replays, and no MAX
// shell script may reference a v2 API path. The v2 API is deprecated by MAX;
// every REST call of the adapter goes through the v3 requests in this package.
func TestNoV2APIEndpoints(t *testing.T) {
	// built from parts so that this file does not match itself
	v2Path := "/api/" + "v2"

	// the MAX adapter: pkg/exchange/max
	root, err := os.OpenRoot(filepath.Join("..", ".."))
	require.NoError(t, err)
	defer root.Close()

	fsys := root.FS()

	var scanned int
	err = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			return nil
		}

		switch filepath.Ext(path) {
		case ".go", ".json":
		default:
			return nil
		}

		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}

		scanned++
		for i, line := range strings.Split(string(data), "\n") {
			assert.NotContains(t, line, v2Path, "%s:%d references the MAX v2 API", path, i+1)
		}
		return nil
	})
	require.NoError(t, err)
	require.NotZero(t, scanned)

	// the shell helpers that call the MAX REST API: scripts/max*.sh
	scripts, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "..", "scripts", "max*.sh"))
	require.NoError(t, err)
	require.NotEmpty(t, scripts)
	for _, path := range scripts {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), v2Path, "%s references the MAX v2 API", path)
	}
}
