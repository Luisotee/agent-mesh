package relay

// The hosted public endpoints: a relay anyone may use (no invite, no secret) and the web client served beside it.
// They are the default for a host that configures no relay of its own (settings relay.hosted, relay.url and
// relay.tcp; docs/relay.md, "The hosted relay"). A host that runs its own relay, or uses another, sets the settings
// and this pair is not used.
const (
	// HostedWebURL is where the hosted web client is served.
	HostedWebURL = "https://agent-mesh.luisotee.com/app"
	// HostedRelayURL is the hosted relay's HTTP/WebSocket address (daemons) and HostedRelayTCP its raw TCP address
	// (native apps). The relay is reached directly, not through the web client's proxy, so the two differ.
	HostedRelayURL = "https://relay.agent-mesh.luisotee.com"
	HostedRelayTCP = "relay.agent-mesh.luisotee.com:8443"
)
