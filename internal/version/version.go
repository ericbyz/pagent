// Package version holds build-time version information.
package version

import "fmt"

// Version is the pagent release version. It is overridden at build time:
//
//	-ldflags "-X github.com/ericbyz/pagent/internal/version.Version=1.2.3"
var Version = "dev"

// Pi is the pi release the package ships with (the pin in UPSTREAM). It is
// overridden at build time the same way as Version.
var Pi = "dev"

// String returns "pagent/<version> (pi/<version>)".
func String() string {
	return fmt.Sprintf("pagent/%s (pi/%s)", Version, Pi)
}
