package builder

import "os"

// Edit pins the preimage of a workspace-relative file. Nil means absent.
type Edit struct {
	Path          string
	Before, After []byte
}

// ReadFile uses the same bounded, no-symlink reads as blueprint planning.
func ReadFile(root *os.Root, name string, limit int64) ([]byte, error) {
	return read(root, name, limit)
}

// ApplyEdits rechecks all preimages while holding the workspace lock, then
// applies the changes in order, restoring earlier writes if a later one fails.
func ApplyEdits(root *os.Root, edits []Edit) error {
	changes := make([]change, len(edits))
	for i, e := range edits {
		changes[i] = change{e.Path, e.Before, e.After}
	}
	return commit(root, changes)
}
