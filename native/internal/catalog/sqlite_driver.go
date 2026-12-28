//go:build !darwin || !wmpf_mac_desktop

package catalog

// Only the dedicated macOS desktop build excludes the SQLite-backed tools.
// Keep the driver registered for ordinary builds and database tests.
import _ "modernc.org/sqlite"
