package main

import "path/filepath"

func playerDataDirectory(configured string) (string, error) {
	if configured == "" {
		return "", nil
	}

	return filepath.Abs(configured)
}
