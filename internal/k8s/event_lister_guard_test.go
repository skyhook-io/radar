package k8s

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoUnallowlistedEventListerListCalls guards against accidentally adding
// full-list Event scans in internal/ code. Events are stored compactly in the
// informer cache; calling Events().List(...) materializes every cached Event
// (hundreds of MiB on large clusters). New readers should use ForEachEvent or
// FilterEvents instead.
func TestNoUnallowlistedEventListerListCalls(t *testing.T) {
	allowlist := map[string]bool{
		"internal/k8s/fetch.go":     true, // shared Events list (guarded by pre-list count limit)
		"internal/server/server.go": true, // /api/events and /api/resources/events
	}

	patterns := []*regexp.Regexp{
		regexp.MustCompile(`\.Events\(\)\.(?:Events\([^)]*\)\.)?List\(`),
		regexp.MustCompile(`ListNamespaced\([^)]*\.Events\(\)`),
		regexp.MustCompile(`eventsLister\.(?:Events\([^)]*\)\.)?List\(`),
	}

	root := filepath.Join("..", "..")
	internalDir := filepath.Join(root, "internal")
	err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if allowlist[rel] {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			for _, re := range patterns {
				if re.MatchString(line) {
					t.Errorf("%s:%d materializes all cached Events via full List (%s); use ResourceCache.ForEachEvent or FilterEvents instead", rel, i+1, trimmed)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
}
