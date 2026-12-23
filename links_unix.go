//go:build !windows

package main

import "path/filepath"

func evalLinks(path string) (string, error) { return filepath.EvalSymlinks(path) }
