package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryUsesBBoltImport(t *testing.T) {
	oldImport := "github.com/" + "boltdb/bolt"
	newImport := "go.etcd.io/" + "bbolt"
	foundNewImport := false

	err := filepath.WalkDir(".", func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".worktrees", "worktrees":
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" && path != "go.mod" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		content := string(data)
		if strings.Contains(content, oldImport) {
			t.Errorf("%s still references %s", path, oldImport)
		}
		if strings.Contains(content, newImport) {
			foundNewImport = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !foundNewImport {
		t.Fatalf("repository does not reference %s", newImport)
	}
}
