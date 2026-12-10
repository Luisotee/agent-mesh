package opencode

import "errors"

// errPortForeign is the loopback port's listener being a process other than the probe's: it would be handed the
// password with the first request, so another port is tried.
var errPortForeign = errors.New("the loopback port was taken by another process")
