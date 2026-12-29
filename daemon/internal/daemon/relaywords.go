package daemon

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	goruntime "runtime"

	"github.com/Luisotee/agent-mesh/daemon/internal/relay"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
)

// relayTrouble says in plain words why this host is not on its relay and what to check: the apps show it where a phone or
// a browser is added, and `mesh pair` prints it. The error itself is in the daemon's log.
func relayTrouble(err error) string {
	var (
		unknownCA x509.UnknownAuthorityError
		noRoots   x509.SystemRootsError
		invalid   x509.CertificateInvalidError
		dns       *net.DNSError
		netErr    net.Error
		op        *net.OpError
	)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, relay.ErrRefused):
		return say.Say("The relay refused this computer: check the relay's secret in its settings, then restart agent-mesh.")
	case (errors.As(err, &unknownCA) || errors.As(err, &noRoots)) && !hasRoots():
		return say.Say("This system has no trusted certificates, so it can't check who the relay is. Install the package ca-certificates, then restart agent-mesh.")
	case errors.As(err, &unknownCA):
		return say.Say("The relay's certificate isn't one this computer trusts: a proxy or an antivirus may be reading its connections. It keeps trying.")
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return say.Say("The relay's certificate isn't valid at this computer's time: check its clock. It keeps trying.")
	case errors.As(err, &dns):
		return say.Say("The relay's address wasn't found: check this computer's internet connection. It keeps trying.")
	case errors.As(err, &op), errors.As(err, &netErr), errors.Is(err, context.DeadlineExceeded):
		return say.Say("The relay didn't answer: check this computer's internet connection, and whether a firewall or VPN blocks it. It keeps trying.")
	}
	return say.Say("The connection to the relay failed ({error}). It keeps trying.", err)
}

// hasRoots is whether the system has certificates to check others by: a bare Linux has none until its package is there.
func hasRoots() bool {
	if goruntime.GOOS != "linux" {
		return true
	}
	pool, err := x509.SystemCertPool()
	return err == nil && !pool.Equal(x509.NewCertPool())
}
