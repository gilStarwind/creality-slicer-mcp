//go:build !windows && !darwin

package slicer

// osPlatform reports an unsupported platform: Creality Print is only driven on
// Windows and macOS; Linux and others are not supported.
func osPlatform() Platform {
	return Platform{Supported: false, FS: osFS{}}
}
