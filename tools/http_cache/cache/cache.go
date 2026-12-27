package cache

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	logger "github.com/thought-machine/please/src/cli/logging"
	"github.com/thought-machine/please/src/fs"
)

var log = logger.Log

// Cache implements a http handler for caching files. Effectively a read/write http.FileSystem
type Cache struct {
	Dir string
}

// New create a new http cache
func New(dir string) *Cache {
	return &Cache{
		Dir: dir,
	}
}

// ServeHTTP implements the http.Handler interface for the cache
func (c *Cache) ServeHTTP(resp http.ResponseWriter, req *http.Request) {
	path, err := c.path(req)
	if err != nil {
		http.Error(resp, err.Error(), http.StatusBadRequest)
		return
	}
	switch req.Method {
	case http.MethodPut:
		err := c.store(path, req.Body)
		if err != nil {
			log.Errorf("Failed to store in cache: %v", err)
			resp.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(resp, "failed to store in cache: %v", err)
		}
	case http.MethodGet:
		http.ServeFile(resp, req, path)
	}
}

// path returns the file for a request, which is always strictly inside the cache directory.
func (c *Cache) path(req *http.Request) (string, error) {
	name := strings.Trim(req.URL.Path, "/")
	if !filepath.IsLocal(name) || filepath.Clean(name) == "." {
		return "", fmt.Errorf("invalid cache key")
	}
	return filepath.Join(c.Dir, name), nil
}

func (c *Cache) store(path string, data io.Reader) error {
	if err := fs.RemoveAll(path); err != nil {
		return err
	}

	if err := fs.EnsureDir(path); err != nil {
		return err
	}

	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()

	_, err = io.Copy(file, data)
	return err
}
