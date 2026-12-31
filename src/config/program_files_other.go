//go:build !windows

package config

func programFilesDirectory() string {
	return ""
}
