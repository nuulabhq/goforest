//go:build !unix

package connect

// lockFile is a no-op on platforms without flock; writes are still atomic
// (temp file + rename) and each change reloads the file first.
func lockFile(path string, exclusive bool) (func(), error) {
	return func() {}, nil
}
