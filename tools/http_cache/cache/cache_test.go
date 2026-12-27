package cache

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// WARNING: PUT requests delete everything in the targeted path. If the server does not guard against path traversal and
// accepts absolute paths, the server could delete an entire root filesystem. For safety, these tests only name either a
// file in a temporary directory or a path that doesn't exist, so that running them against a regressed implementation
// cannot destroy anything. In particular, never add a PUT of "/".

func TestStoreAndRetrieve(t *testing.T) {
	c := New(t.TempDir())

	resp := httptest.NewRecorder()
	c.ServeHTTP(resp, httptest.NewRequest(http.MethodPut, "/please_http_cache_test/artifact", strings.NewReader("contents")))
	require.Equal(t, http.StatusOK, resp.Code)

	resp = httptest.NewRecorder()
	c.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/please_http_cache_test/artifact", nil))
	assert.Equal(t, http.StatusOK, resp.Code)
	assert.Equal(t, "contents", resp.Body.String())
}

// TestStoreDoesNotRemoveAbsolutePath checks that a PUT whose URI is the absolute path of a file outside the
// cache leaves that file alone. Storing used to remove whatever existed at the URI on the host filesystem
// before writing the new artifact, allowing any client to delete arbitrary files.
func TestStoreDoesNotRemoveAbsolutePath(t *testing.T) {
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("secret"), 0o644))
	dir := t.TempDir()

	resp := httptest.NewRecorder()
	New(dir).ServeHTTP(resp, httptest.NewRequest(http.MethodPut, (&url.URL{Path: victim}).EscapedPath(), strings.NewReader("overwritten")))
	assert.Equal(t, http.StatusOK, resp.Code)

	contents, err := os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "secret", string(contents))

	// The artifact should have been stored beneath the cache directory instead.
	contents, err = os.ReadFile(filepath.Join(dir, victim))
	require.NoError(t, err)
	assert.Equal(t, "overwritten", string(contents))
}

// TestRejectsInvalidKeys checks that requests can neither escape the cache directory nor address the cache
// directory itself. A file is placed next to the cache directory to detect reads and writes outside of it.
func TestRejectsInvalidKeys(t *testing.T) {
	for _, tc := range []struct {
		description string
		method      string
		target      string
	}{
		{
			description: "write outside the cache",
			method:      http.MethodPut,
			target:      "/../please_http_cache_victim",
		},
		{
			description: "write outside the cache from a subdirectory",
			method:      http.MethodPut,
			target:      "/please_http_cache_test/../../please_http_cache_victim",
		},
		{
			description: "write with percent-encoded traversal",
			method:      http.MethodPut,
			target:      "/%2e%2e/please_http_cache_victim",
		},
		{
			description: "read outside the cache",
			method:      http.MethodGet,
			target:      "/../please_http_cache_victim",
		},
		{
			description: "read with percent-encoded traversal",
			method:      http.MethodGet,
			target:      "/%2e%2e/please_http_cache_victim",
		},
		{
			description: "list the cache root",
			method:      http.MethodGet,
			target:      "/",
		},
		{
			description: "list the cache root via a dot",
			method:      http.MethodGet,
			target:      "/.",
		},
	} {
		t.Run(tc.description, func(t *testing.T) {
			root := t.TempDir()
			victim := filepath.Join(root, "please_http_cache_victim")
			require.NoError(t, os.WriteFile(victim, []byte("secret"), 0o644))
			require.NoError(t, os.Mkdir(filepath.Join(root, "cache"), 0o755))

			resp := httptest.NewRecorder()
			New(filepath.Join(root, "cache")).ServeHTTP(resp, httptest.NewRequest(tc.method, tc.target, strings.NewReader("overwritten")))
			assert.Equal(t, http.StatusBadRequest, resp.Code)
			assert.NotEqual(t, "secret", resp.Body.String())

			contents, err := os.ReadFile(victim)
			require.NoError(t, err)
			assert.Equal(t, "secret", string(contents))
		})
	}
}
