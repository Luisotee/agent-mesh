//go:build !windows

package cli

import "fmt"

// Service is `mesh service`, the Windows install; elsewhere install.sh installs the daemon.
func Service(env Env, _ []string) int {
	fmt.Fprintln(env.Stderr, "mesh service: this is the Windows install; on Linux run ./install.sh from the repo")
	return 2
}
