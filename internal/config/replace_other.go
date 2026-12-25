//go:build !windows

package config

import "os"

func replaceConfig(src, dst string) error { return os.Rename(src, dst) }
