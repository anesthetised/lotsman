package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

func writeStatus(stateDir string, s statusFile) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	path := statusPath(stateDir)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".status-*.tmp") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// Older daemons used a fixed temporary file with wider permissions.
	if err := os.Remove(path + ".tmp"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
