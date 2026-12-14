//go:build !windows

package geoip

import "os"

func replaceGeoIPFile(sourcePath, destinationPath string) error {
	return os.Rename(sourcePath, destinationPath)
}
