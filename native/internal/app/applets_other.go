//go:build !darwin

package app

// platformAppletDirs has no extra locations outside macOS; Windows applet
// packages are found through the users/<hash>/applet scan in Applets.
func platformAppletDirs() []Applet { return nil }
