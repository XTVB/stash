package manager

import (
	"path/filepath"
	"testing"

	"github.com/stashapp/stash/pkg/fsutil"
)

// TestExcludePathMatching verifies the path matching used to skip excluded
// directories during a scan.
func TestExcludePathMatching(t *testing.T) {
	root := string(filepath.Separator) + filepath.Join("stash", "library")
	excluded := filepath.Join(root, "private")
	otherExcluded := filepath.Join(root, "temp")

	excludePaths := []string{excluded, otherExcluded}

	tests := []struct {
		name string
		path string
		want bool
	}{
		{"excluded directory itself", excluded, true},
		{"file directly in excluded directory", filepath.Join(excluded, "a.mp4"), true},
		{"file in excluded sub-directory", filepath.Join(excluded, "sub", "deep", "a.mp4"), true},
		{"second excluded directory", filepath.Join(otherExcluded, "b.mp4"), true},
		{"library root is not excluded", root, false},
		{"sibling directory is not excluded", filepath.Join(root, "public"), false},
		{"file in sibling directory", filepath.Join(root, "public", "a.mp4"), false},
		{"prefix-only match is not excluded", filepath.Join(root, "private-stuff", "a.mp4"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := fsutil.IsPathInDirs(excludePaths, tt.path)
			if got != tt.want {
				t.Errorf("IsPathInDirs(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}
