package mockairfs

import (
	"regexp"
	"strings"
)

const (
	// DefaultAddr is the host-side listen address for the folder server.
	DefaultAddr = "127.0.0.1:17832"
	// DefaultPort is the TCP port used by DefaultAddr.
	DefaultPort = 17832
	// DefaultHostDir is the shared folder on the build machine.
	DefaultHostDir = "/workspace/wifichat-mock-air"
	// DefaultGuestDir is where emulators mount the shared folder after adb root.
	DefaultGuestDir = "/data/local/tmp/wifichat-air"
	// MaxName is the longest accepted peer filename.
	MaxName = 128
	// MaxFileSize is generously above the 255-byte radio frame so a
	// truncated write / tmp file cannot blow the server.
	MaxFileSize = 4096
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidName reports whether name is a single path element safe to use as a
// peer filename in the shared folder.
func ValidName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > MaxName {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	return nameRe.MatchString(name)
}
