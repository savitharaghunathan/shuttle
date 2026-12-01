package artifact

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Entry is a stage deliverable persisted under <run-dir>/artifacts.
type Entry struct {
	Name string // "spec" or "<stage-id>/<file>"
	Path string
	Size int64
}

// List returns the artifact files under runDir, one entry per file.
// Stage deliverables live in per-stage directories; the frozen spec is a file
// at the top level. A missing artifacts directory yields an empty list.
func List(runDir string) ([]Entry, error) {
	root := filepath.Join(runDir, "artifacts")
	top, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read artifacts dir %s: %w", root, err)
	}

	var entries []Entry
	for _, item := range top {
		path := filepath.Join(root, item.Name())
		if !item.IsDir() {
			if info, err := item.Info(); err == nil {
				entries = append(entries, Entry{Name: item.Name(), Path: path, Size: info.Size()})
			}
			continue
		}
		files, err := os.ReadDir(path)
		if err != nil {
			return nil, fmt.Errorf("read artifacts dir %s: %w", path, err)
		}
		for _, file := range files {
			if file.IsDir() {
				continue
			}
			info, err := file.Info()
			if err != nil {
				continue
			}
			entries = append(entries, Entry{
				Name: item.Name() + "/" + file.Name(),
				Path: filepath.Join(path, file.Name()),
				Size: info.Size(),
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries, nil
}

// Find returns entries matching name. A stage id matches every file that stage
// produced (exact name or name as a path prefix).
func Find(entries []Entry, name string) []Entry {
	name = strings.Trim(strings.TrimSpace(name), "/")
	if name == "" {
		return nil
	}
	var matches []Entry
	for _, entry := range entries {
		if entry.Name == name || strings.HasPrefix(entry.Name, name+"/") {
			matches = append(matches, entry)
		}
	}
	return matches
}
