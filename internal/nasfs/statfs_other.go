//go:build !linux

package nasfs

// statfs has no portable stdlib form; non-linux builds report unknown usage
// (development hosts) while real deployments run on linux.
func statfs(path string) (Usage, error) {
	return Usage{}, nil
}
