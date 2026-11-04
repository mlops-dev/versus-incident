// Package secret resolves externally managed credentials from a mounted
// directory. Credentials are synced into the directory by an external secrets
// controller and rotated by an upstream process; this package only reads them,
// re-reading on every call so a rotated value is picked up without a restart.
//
// Values read here are credentials. They are never logged, wrapped into an
// error message, or returned in any model-facing payload.
package secret

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// FileResolver reads named secret files from a single mounted directory. A
// value that never changes (such as a tenant/cloud identifier) may be cached
// via Once; a rotating value (such as an access token) is read on every call.
type FileResolver struct {
	dir string

	onceMu sync.Mutex
	once   map[string]string
}

// NewFileResolver returns a resolver rooted at dir (e.g. a mounted secret
// volume). The directory is not required to exist at construction time; a
// missing file surfaces only when a caller reads it.
func NewFileResolver(dir string) *FileResolver {
	return &FileResolver{dir: dir, once: make(map[string]string)}
}

// Read returns the trimmed contents of dir/name, read fresh on every call so an
// upstream rotation is absorbed. The returned error never contains the secret
// value; only the key name is referenced.
func (r *FileResolver) Read(name string) (string, error) {
	if r == nil {
		return "", fmt.Errorf("secret: resolver not configured")
	}
	// Guard against path escape: a secret key is a bare file name, not a path.
	if name == "" || strings.ContainsRune(name, filepath.Separator) {
		return "", fmt.Errorf("secret: invalid key %q", name)
	}
	data, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		// Report by key name only; the OS error may include the path but never
		// the contents, and callers must not echo even the path to a model.
		return "", fmt.Errorf("secret: read key %q: %w", name, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// ReadOnce reads a key the first time and caches it for the resolver's
// lifetime. For values that do not rotate (e.g. a cloud/tenant id), this avoids
// a file read per call while rotating values keep using Read.
func (r *FileResolver) ReadOnce(name string) (string, error) {
	if r == nil {
		return "", fmt.Errorf("secret: resolver not configured")
	}
	r.onceMu.Lock()
	defer r.onceMu.Unlock()
	if v, ok := r.once[name]; ok {
		return v, nil
	}
	v, err := r.Read(name)
	if err != nil {
		return "", err
	}
	r.once[name] = v
	return v, nil
}
