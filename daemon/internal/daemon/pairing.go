package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	relayv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/relay/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/relay"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	pairingTokenPrefix = "amp_"
	defaultPairingTTL  = 10 * time.Minute
	maxPairingTTL      = 24 * time.Hour
)

func (d *Daemon) trackStream(actorID string, cancel context.CancelFunc) func() {
	d.streamsMu.Lock()
	d.nextStream++
	id := d.nextStream
	m := d.streams[actorID]
	if m == nil {
		m = map[uint64]context.CancelFunc{}
		d.streams[actorID] = m
	}
	m[id] = cancel
	d.streamsMu.Unlock()
	return func() {
		d.streamsMu.Lock()
		gone := false
		if m := d.streams[actorID]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(d.streams, actorID)
				gone = true
			}
		}
		d.streamsMu.Unlock()
		if gone && d.push != nil {
			d.push.disconnected(actorID)
		}
	}
}

func (d *Daemon) disconnectActor(actorID string) {
	if d.rt != nil {
		d.rt.mu.Lock()
		for tk, t := range d.rt.tickets {
			if t.actorID == actorID {
				delete(d.rt.tickets, tk)
			}
		}
		d.rt.mu.Unlock()
	}
	d.streamsMu.Lock()
	m := d.streams[actorID]
	delete(d.streams, actorID)
	d.streamsMu.Unlock()
	for _, cancel := range m {
		cancel()
	}
}

// requireHostDevice allows only the host's own device; `what` completes the refusal ("only the host's own device may <what>").
func requireHostDevice(ctx context.Context, what string) error {
	actor := auth.ActorFrom(ctx)
	if actor == nil || actor.Id != localDeviceID {
		return denied("only the host's own device may %s", what)
	}
	return nil
}

// hostDeviceOrTrusted allows the host's own device, and a lead while the user trusts their agents, which it returns.
func (d *Daemon) hostDeviceOrTrusted(ctx context.Context, what string) (*v1.Agent, error) {
	if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) {
		return d.mayTrust(ctx, byTrust)
	}
	return nil, requireHostDevice(ctx, what)
}

// CreatePairing mints a one-time pairing token and QR/link payload. The host's own device may, and a paired
// device of the user for another phone or browser of theirs: it already holds a token that does everything the new one
// will, and it may sign a browser in (PairBrowser). Never an agent, whatever the user trusts it with: a code is a lasting
// way in from outside, so a lead brings up the app's pairing screen and the user presses. A link for another host, which
// may be marked owned, stays the host's own device's.
func (d *Daemon) CreatePairing(ctx context.Context, req *connect.Request[v1.CreatePairingRequest]) (*connect.Response[v1.CreatePairingResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return nil, denied("only the user makes a pairing code, from an app: bring up its pairing screen (`mesh open-view --view pair`)")
	}
	if req.Msg.ForHost || req.Msg.Owned {
		if err := requireHostDevice(ctx, "make a link for another host"); err != nil {
			return nil, err
		}
	}
	const maxPairingTTLSeconds = int64(maxPairingTTL / time.Second)
	ttl := defaultPairingTTL
	if req.Msg.TtlSeconds < 0 || req.Msg.TtlSeconds > maxPairingTTLSeconds {
		return nil, invalid("ttl_seconds must be between 0 and %d", maxPairingTTLSeconds)
	}
	if req.Msg.TtlSeconds > 0 {
		ttl = time.Duration(req.Msg.TtlSeconds) * time.Second
	}
	class := v1.ActorClass_ACTOR_CLASS_DEVICE
	if req.Msg.ReadOnly {
		class = v1.ActorClass_ACTOR_CLASS_READ_ONLY_DEVICE
	}
	if req.Msg.ForHost {
		if req.Msg.ReadOnly {
			return nil, invalid("a host link cannot be read-only")
		}
		class = v1.ActorClass_ACTOR_CLASS_HOST
	}
	if req.Msg.Owned {
		// Owning a host is the user's word about their own machine, never an agent's: only the host's own device.
		if !req.Msg.ForHost {
			return nil, invalid("--owned goes with --for-host: only a host link can be owned")
		}
		if err := requireHostDevice(ctx, "mark a host as owned"); err != nil {
			return nil, err
		}
	}
	relayURL := strings.TrimSpace(req.Msg.RelayUrl)
	cfgRelayURL := strings.TrimSpace(d.cfg.Relay.URL)
	var relayTCP string
	// ourRelay: the link names the relay this daemon is registered with, so it carries the device's token there.
	ourRelay := false
	if relayURL == "" {
		relayURL = cfgRelayURL
		relayTCP = d.cfg.Relay.TCP
		ourRelay = cfgRelayURL != ""
	} else if cfgRelayURL != "" && sameRelayURL(relayURL, cfgRelayURL) {
		relayTCP = d.cfg.Relay.TCP
		ourRelay = true
	}
	// A host-specific key makes its devices' relay tokens unguessable, which an open relay (no shared secret)
	// needs. Read before the write so a missing key fails the call without a stored pairing.
	var relayHostKey []byte
	if ourRelay {
		var kerr error
		if relayHostKey, kerr = d.relayClientKey(); kerr != nil {
			return nil, failedPrecondition("couldn't read this host's relay client key: %v", kerr)
		}
	}
	directURL := strings.TrimSpace(req.Msg.DirectUrl)
	if directURL != "" {
		if err := pairing.CheckDirectURL(directURL); err != nil {
			return nil, invalid("%v", err)
		}
	}
	if directURL == "" {
		directURL = d.tailnetDirectURL(ctx)
	}
	if directURL == "" && d.info.Listen != "" {
		if host, _, err := net.SplitHostPort(d.info.Listen); err == nil && host != "" && host != "0.0.0.0" && host != "::" && !isLoopbackIP(host) {
			directURL = "https://" + d.info.Listen
		}
	}
	if directURL != "" {
		// Only the caller's own value is its mistake (above); an address this host derived is a host problem.
		if err := pairing.CheckDirectURL(directURL); err != nil {
			return nil, failedPrecondition("this host's own address is unusable for a link: %v", err)
		}
	}
	if req.Msg.Web {
		// The browser reaches this daemon on the address it opened the page from: the link names no relay or address.
		if req.Msg.ForHost {
			return nil, invalid("a web link cannot be a host link")
		}
		if d.webURL() == "" {
			if d.webSkipped != "" {
				return nil, failedPrecondition("%s", d.webSkipped)
			}
			return nil, failedPrecondition("this host serves no web client: start meshd with --web (a loopback address) and a --web-dir that holds the web build")
		}
		relayURL, relayTCP, directURL, ourRelay = "", "", "", false
	} else if relayURL == "" && directURL == "" {
		// A link with no address in it can't be redeemed from anywhere: say why, so the user can give the host one.
		return nil, failedPrecondition("%s", d.noRouteCause())
	} else if ourRelay && directURL == "" {
		// The relay is the link's only way here: one made while this host is off it fails on the device, as "offline" or as
		// a bad code, where nobody can tell why.
		if err := d.waitRelay(ctx); err != nil {
			return nil, err
		}
	}

	out := &v1.CreatePairingResponse{}
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceCreatePairingProcedure, out, func(tx *store.Tx) error {
		now := tx.Now()
		exp := now.Add(ttl)
		tok := ids.Secret(pairingTokenPrefix)
		pid := ids.New("p", 10)
		// The device's id is minted now, so the link can carry the device's own relay token: the relay accepts
		// it while the pairing is open and, once redeemed, until the device is revoked.
		devID := ids.New("dev", 10)
		var relayClientTok string
		if ourRelay {
			relayClientTok = d.relayDeviceToken(relayHostKey, relayURL, devID)
		}
		name := strings.TrimSpace(req.Msg.Name)
		var uri, webLink string
		if req.Msg.Web {
			// The token rides in the fragment, which a browser never sends to a server.
			webLink = d.webURL() + "#pair=" + tok
		} else {
			var err error
			uri, err = pairing.EncodeURI(pairing.Payload{
				HostID:           d.daemonID,
				HostName:         d.hostName,
				CertFingerprint:  d.certFP,
				Token:            tok,
				RelayURL:         relayURL,
				RelayTCP:         relayTCP,
				RelayClientToken: relayClientTok,
				DirectURL:        directURL,
				DeviceName:       name,
				ForHost:          req.Msg.ForHost,
			})
			if err != nil {
				return err
			}
		}
		if err := tx.PutPairing(store.PairingRecord{
			Hash:       auth.Hash(tok),
			ID:         pid,
			Name:       name,
			Class:      class,
			CreatedAt:  now,
			ExpiresAt:  exp,
			DeviceID:   devID,
			MutationID: req.Msg.Meta.GetMutationId(),
			CreatedBy:  tx.Actor,
			Owned:      req.Msg.Owned,
		}); err != nil {
			return err
		}
		out.PairingId = pid
		out.Token = tok
		out.HostId = d.daemonID
		out.HostName = d.hostName
		out.CertFingerprint = d.certFP
		out.RelayUrl = relayURL
		out.RelayTcp = relayTCP
		out.RelayClientToken = relayClientTok
		out.DirectUrl = directURL
		out.Uri = uri
		out.WebUrl = webLink
		out.ExpiresAt = tsOf(exp)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !replayed {
		d.relayTokensChanged()
	}
	if replayed && out.Token == "" {
		// The stored response was scrubbed when the pairing was redeemed or expired: there is no token or URI
		// left to hand back.
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("pairing already redeemed"))
	}
	return connect.NewResponse(out), nil
}

// relayWait is how long a pairing waits for the relay connection: a daemon that just started is a moment from it.
const relayWait = 5 * time.Second

// waitRelay waits for this host to be on its relay, and says why it isn't.
func (d *Daemon) waitRelay(ctx context.Context) error {
	for deadline := time.Now().Add(relayWait); !d.RelayOnline(); {
		if time.Now().After(deadline) {
			why := ""
			if _, e := d.relayState(); e != "" {
				why = " " + e
			}
			return connect.NewError(connect.CodeUnavailable, fmt.Errorf(
				"this computer isn't connected to the relay (%s), so a phone or browser can't reach it and a code would not work yet.%s", d.cfg.Relay.URL, why))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}

func isLoopbackIP(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// noRouteCause says why this host has no address a device could pair over, and the ways to give it one.
func (d *Daemon) noRouteCause() string {
	why := "this host has no address a device could pair over: it serves no TLS address (meshd --listen <address>), has no relay (--relay-url), and"
	switch {
	case d.cfg.Tailnet != nil:
		why += " its Tailscale node isn't connected yet (see the tailnet's state: it may need a login)"
	default:
		why += " Tailscale is off (turn it on from the app's Pair screen, or start meshd with --tailscale)"
	}
	if d.info.Listen != "" {
		why += "; --listen " + d.info.Listen + " names no single address a device could reach, so give one with `direct_url`"
	}
	return why + ". Give the host one of them, or pass a `direct_url`."
}

// normalizeRelayURL canonicalises a relay URL: scheme and host compare case-insensitively, the scheme's default
// port equals no port, and a trailing slash is ignored.
func normalizeRelayURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "https" || scheme == "wss") && port == "443" || (scheme == "http" || scheme == "ws") && port == "80" {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/"), true
}

// sameRelayURL reports whether two relay URLs name the same endpoint.
func sameRelayURL(a, b string) bool {
	na, oka := normalizeRelayURL(a)
	nb, okb := normalizeRelayURL(b)
	return oka && okb && na == nb
}

// RedeemPairing exchanges a one-time pairing token for a per-device bearer token.
func (d *Daemon) RedeemPairing(ctx context.Context, req *connect.Request[v1.RedeemPairingRequest]) (*connect.Response[v1.RedeemPairingResponse], error) {
	tok := strings.TrimSpace(req.Msg.Token)
	if tok == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("missing pairing token"))
	}
	var out *v1.RedeemPairingResponse
	// What the log says of this redeem, success or refusal (never the token): a link that was "already used" can
	// then be traced to when, and to which device, it was spent.
	var pairingID, logDevice string
	var logClass v1.ActorClass
	var again bool // a retry of a redeem whose reply was lost
	redeemID := strings.TrimSpace(req.Msg.RedeemId)
	if len(redeemID) > maxRedeemID {
		return nil, invalid("the redeem id is longer than %d bytes", maxRedeemID)
	}
	// A host link carries the other host's own identity (its daemon id and name) so a message it later vouches for
	// can be checked against it. An older peer sends neither: the pairing still works, and cross-host messages ask
	// for a re-pair.
	peerID, peerName := strings.TrimSpace(req.Msg.DaemonId), strings.TrimSpace(req.Msg.HostName)
	if peerID != "" && !validCrossID(peerID) {
		return nil, invalid("the other host's daemon id is not a valid id")
	}
	if len([]rune(peerName)) > maxHostLabel || strings.ContainsAny(peerName, "\x00\r\n\t") {
		return nil, invalid("the other host's name is at most %d characters", maxHostLabel)
	}
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		rec, err := tx.Pairing(auth.Hash(tok))
		if errors.Is(err, store.ErrNotFound) {
			return connect.NewError(connect.CodeUnauthenticated, errors.New("unknown pairing token"))
		}
		if err != nil {
			return err
		}
		pairingID, logDevice, logClass = rec.ID, rec.DeviceID, rec.Class
		now := tx.Now()
		if !rec.UsedAt.IsZero() {
			if out, err = d.redeemAgain(tx, rec, redeemID, now); err == nil {
				again = true
				return nil
			}
			return err
		}
		if now.After(rec.ExpiresAt) {
			return connect.NewError(connect.CodeUnauthenticated, errors.New("pairing token expired"))
		}
		byOther := rec.CreatedBy.GetId() != localDeviceID
		if byOther { // a code made while its maker was being revoked; the others ended with it (revokeDevice)
			live, err := tx.HasActiveToken(rec.CreatedBy.GetId())
			if err != nil {
				return err
			}
			if !live {
				return connect.NewError(connect.CodeUnauthenticated, errors.New("the device that made this pairing code was removed"))
			}
		}
		name := strings.TrimSpace(req.Msg.DeviceName)
		if name == "" {
			name = rec.Name
		}
		if name == "" {
			name = "device"
		}
		// The device list says who let it in, whatever name it gave itself.
		if byOther {
			name += " (paired by " + rec.CreatedBy.GetName() + ")"
		}
		devID := rec.DeviceID
		if devID == "" { // made before device ids were minted with the pairing
			devID = ids.New("dev", 10)
		}
		devTok := auth.NewToken()
		// Only a host link's token remembers the peer: a device's token has no host behind it.
		if rec.Class != v1.ActorClass_ACTOR_CLASS_HOST {
			peerID, peerName = "", ""
		}
		if err := tx.MarkPairingUsed(rec.Hash, devID, redeemHash(redeemID), peerID, peerName); err != nil {
			return err
		}
		if err := tx.PutToken(auth.Hash(devTok), store.TokenRecord{
			Class:        rec.Class,
			SubjectID:    devID,
			Name:         name,
			Owned:        rec.Owned,
			PeerDaemonID: peerID,
			PeerName:     peerName,
		}); err != nil {
			return err
		}
		// Scrub secrets from the CreatePairing mutation record while keeping the idempotency tombstone so a retry
		// with the same mutation_id does not mint a fresh pairing token.
		if rec.MutationID != "" && rec.CreatedBy != nil {
			if err := tx.ScrubPairingMutation(rec.CreatedBy.Id, rec.MutationID); err != nil {
				return err
			}
		}
		dev := &v1.Device{
			Id:        devID,
			Name:      name,
			Class:     rec.Class,
			CreatedAt: tsOf(now),
			Owned:     rec.Owned,
		}
		tx.Actor = &v1.Actor{Class: rec.Class, Id: devID, Name: name}
		if _, err := tx.AppendEvent(&v1.Event{
			Payload: &v1.Event_DevicePaired{DevicePaired: &v1.DevicePaired{Device: dev, PairingId: rec.ID}},
		}); err != nil {
			return err
		}
		logDevice = devID + " (" + name + ")"
		out = &v1.RedeemPairingResponse{
			DeviceId:        devID,
			DeviceName:      name,
			Class:           rec.Class,
			DeviceToken:     devTok,
			HostId:          d.daemonID,
			HostName:        d.hostName,
			CertFingerprint: d.certFP,
		}
		return nil
	})
	if err != nil {
		var ce *connect.Error
		// A token no pairing has is not logged: anyone who reaches the listener can send one.
		if errors.As(err, &ce) && ce.Code() == connect.CodeUnauthenticated && pairingID != "" {
			d.log.Warn("pairing refused", "pairing", pairingID, "device", logDevice, "class", logClass, "why", ce.Message())
		}
		return nil, err
	}
	if again {
		// The relay's tokens hang on the device id, which a retry keeps: nothing to tell it.
		d.log.Info("pairing redeemed again (a retry of a lost reply)", "pairing", pairingID, "device", logDevice, "class", logClass)
		return connect.NewResponse(out), nil
	}
	d.log.Info("pairing redeemed", "pairing", pairingID, "device", logDevice, "class", logClass)
	d.relayTokensChanged()
	return connect.NewResponse(out), nil
}

const (
	// maxRedeemID bounds a redeem id (the clients send 64 hex characters).
	maxRedeemID = 256
	// maxRedeemRetries is how many retries of one used link may be given a fresh device token.
	maxRedeemRetries = 5
)

// redeemHash is what a pairing keeps of a redeem id: its SHA-256, or nothing for none.
func redeemHash(id string) string {
	if id == "" {
		return ""
	}
	return auth.Hash(id)
}

// redeemAgain answers a redeem of a used pairing. It is the retry of the redeem that spent it, whose reply was lost,
// only when it carries the same redeem id (a secret of that client's for this link), within the link's TTL, while the
// device it made keeps its token and up to maxRedeemRetries times: the device gets a fresh token in place of the one
// it never received. Anything else is the refusal it always was.
func (d *Daemon) redeemAgain(tx *store.Tx, rec store.PairingRecord, redeemID string, now time.Time) (*v1.RedeemPairingResponse, error) {
	// When is no secret to the one holding the token, and tells a lost answer from a stolen link.
	used := connect.NewError(connect.CodeUnauthenticated, fmt.Errorf("pairing token already used (redeemed at %s)",
		rec.UsedAt.UTC().Format(time.RFC3339)))
	if redeemID == "" || rec.RedeemHash == "" || rec.DeviceID == "" ||
		subtle.ConstantTimeCompare([]byte(redeemHash(redeemID)), []byte(rec.RedeemHash)) != 1 {
		return nil, used
	}
	if now.After(rec.ExpiresAt) {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("pairing token already used, and too late to retry: it expired"))
	}
	if rec.Redeems >= maxRedeemRetries {
		return nil, connect.NewError(connect.CodeUnauthenticated, fmt.Errorf("pairing token already used, and retried %d times: make a new link", rec.Redeems))
	}
	devTok := auth.NewToken()
	if err := tx.ReissueDeviceToken(rec.DeviceID, auth.Hash(devTok)); errors.Is(err, store.ErrNotFound) {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("pairing token already used, and the device it paired was revoked since"))
	} else if err != nil {
		return nil, err
	}
	if err := tx.CountPairingRedeem(rec.Hash); err != nil {
		return nil, err
	}
	tok, err := tx.Token(auth.Hash(devTok))
	if err != nil {
		return nil, err
	}
	return &v1.RedeemPairingResponse{
		DeviceId:        rec.DeviceID,
		DeviceName:      tok.Name,
		Class:           tok.Class,
		DeviceToken:     devTok,
		HostId:          d.daemonID,
		HostName:        d.hostName,
		CertFingerprint: d.certFP,
	}, nil
}

// ListDevices lists paired devices. Only the host's own device, or a lead the user trusts, may call it.
func (d *Daemon) ListDevices(ctx context.Context, req *connect.Request[v1.ListDevicesRequest]) (*connect.Response[v1.ListDevicesResponse], error) {
	if _, err := d.hostDeviceOrTrusted(ctx, "list the paired devices"); err != nil {
		return nil, err
	}
	devs, err := d.store.Read(ctx).ListDevices(req.Msg.IncludeRevoked, localDeviceID)
	if err != nil {
		return nil, err
	}
	regs, err := d.store.Read(ctx).ListPush()
	if err != nil {
		return nil, err
	}
	for _, dev := range devs {
		for _, r := range regs {
			if r.DeviceID == dev.Id {
				dev.Push = r.Proto()
			}
		}
	}
	return connect.NewResponse(&v1.ListDevicesResponse{Devices: devs}), nil
}

// RevokeDevice revokes a paired device's token and immediately closes its active streams.
func (d *Daemon) RevokeDevice(ctx context.Context, req *connect.Request[v1.RevokeDeviceRequest]) (*connect.Response[v1.RevokeDeviceResponse], error) {
	if err := requireHostDevice(ctx, "manage paired devices"); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(req.Msg.DeviceId)
	if id == "" {
		return nil, invalid("no device_id given")
	}
	out := &v1.RevokeDeviceResponse{}
	if err := d.revokeDevice(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRevokeDeviceProcedure, id, out, func(dev *v1.Device) { out.Device = dev }); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// RevokeSelf revokes the calling device's own token and closes its streams: how a phone unpairs itself, since it may
// not call RevokeDevice. The host's own device can't be revoked.
func (d *Daemon) RevokeSelf(ctx context.Context, req *connect.Request[v1.RevokeSelfRequest]) (*connect.Response[v1.RevokeSelfResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	out := &v1.RevokeSelfResponse{}
	if err := d.revokeDevice(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRevokeSelfProcedure, actor.Id, out, func(dev *v1.Device) { out.Device = dev }); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// revokeDevice revokes device id's tokens, records DeviceRevoked, tells the relay and closes the device's streams.
// A paired host also lands its guests: the bridge ROOT tokens it minted are revoked with it, or the host would keep
// root rights on this machine after the user revoked it.
// out is the response the write records for a retry; set puts the revoked device into it, inside the write.
func (d *Daemon) revokeDevice(ctx context.Context, meta *v1.RequestMeta, procedure, id string, out proto.Message, set func(*v1.Device)) error {
	if id == localDeviceID {
		return invalid("cannot revoke the host's local device")
	}
	var guests []string
	_, err := d.write(ctx, meta, procedure, out, func(tx *store.Tx) error {
		dev, err := tx.GetDevice(id)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("no device %s", id)
		}
		if err != nil {
			return err
		}
		if dev.RevokedAt == nil {
			if err := tx.RevokeTokens(id); err != nil {
				return err
			}
			if err := tx.CancelPairingsBy(id); err != nil { // a code of its would let it back in
				return err
			}
			if dev.Class == v1.ActorClass_ACTOR_CLASS_HOST {
				// A guest run's CreatedBy is the host actor, and its bridge ROOT token's subject is the bridge
				// agent: revoking the host alone would leave those tokens live.
				runs, err := tx.Reader.ListRuns(true)
				if err != nil {
					return err
				}
				for _, run := range runs {
					if run.CreatedBy.GetId() != id {
						continue
					}
					agents, err := tx.Reader.ListAgents(run.Id)
					if err != nil {
						return err
					}
					for _, a := range agents {
						if !a.Bridge {
							continue
						}
						if err := tx.RevokeTokens(a.Id); err != nil {
							return err
						}
						guests = append(guests, a.Id)
					}
				}
			}
			if _, err := tx.DeletePush(id, ""); err != nil {
				return err
			}
			// What the device queued for later (held tasks) goes with its token: it would be sent in its name.
			// A guest run's bridge root queued them in the host's name too, so its held tasks go as well.
			revoked := map[string]bool{id: true}
			for _, g := range guests {
				revoked[g] = true
			}
			held, err := tx.Reader.HeldTasks("")
			if err != nil {
				return err
			}
			for _, h := range held {
				if revoked[h.From.GetId()] {
					if err := tx.DeleteHeldTask(h.Id); err != nil {
						return err
					}
				}
			}
			dev.RevokedAt = tsOf(tx.Now())
			if _, err := tx.AppendEvent(&v1.Event{
				Payload: &v1.Event_DeviceRevoked{DeviceRevoked: &v1.DeviceRevoked{DeviceId: dev.Id, Name: dev.Name}},
			}); err != nil {
				return err
			}
		}
		set(dev)
		return nil
	})
	if err != nil {
		return err
	}
	d.relayTokensChanged()
	d.disconnectActor(id)
	for _, g := range guests {
		d.disconnectActor(g)
	}
	d.push.stop(id, "")
	d.breakGlassReconcileSoon() // a revoked host's break-glass lines come off the knowledge hosts
	return nil
}

// relayTokensChanged tells the relay connector the devices' relay tokens changed (a pairing made, redeemed or
// pruned, a device revoked), so the relay hears the new set at once.
func (d *Daemon) relayTokensChanged() {
	if d.relay != nil {
		d.relay.TokensChanged()
	}
	if d.relayOld != nil {
		d.relayOld.TokensChanged()
	}
}

// relayClientTokens is the set of client tokens the relay may accept for this host: every open pairing until it
// expires (first, so a host at the relay's cap can still pair), then every paired device not revoked. Tokens are
// derived from this host's per-host key (relayClientKey). On a relay with a shared secret, the tokens an older
// daemon gave that relay are kept too, so devices paired before the move keep working until they are revoked.
func (d *Daemon) relayClientTokens(relayURL string) ([]*relayv1.ClientToken, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r := d.store.Read(ctx)
	now := d.now()
	open, err := r.OpenPairings(now)
	if err != nil {
		return nil, err
	}
	devs, err := r.ListDevices(false, localDeviceID)
	if err != nil {
		return nil, err
	}
	key, err := d.relayClientKey()
	if err != nil {
		return nil, err
	}
	legacy := strings.TrimSpace(d.cfg.Relay.Token)
	entry := func(devID string, ttl int64, withLegacy bool) []*relayv1.ClientToken {
		h := relay.TokenHash(d.relayDeviceToken(key, relayURL, devID))
		out := []*relayv1.ClientToken{{Sha256: h[:], TtlSeconds: ttl}}
		if withLegacy && legacy != "" {
			lh := relay.TokenHash(relay.DeviceToken(legacy, d.daemonID, devID))
			out = append(out, &relayv1.ClientToken{Sha256: lh[:], TtlSeconds: ttl})
		}
		return out
	}
	out := make([]*relayv1.ClientToken, 0, 2*(len(devs)+len(open)))
	for _, p := range open {
		// Rounded up, and at least 1: 0 would mean no expiry.
		ttl := max(1, int64((p.ExpiresAt.Sub(now)+time.Second-1)/time.Second))
		out = append(out, entry(p.DeviceID, ttl, true)...)
	}
	for _, dev := range devs {
		out = append(out, entry(dev.Id, 0, true)...)
	}
	// A live knowledge lease's own token, until its cap: a revoke or an expiry changes the set (leases.go).
	for _, l := range d.leaseRelayTokens(r, now) {
		out = append(out, entry(l.Id, max(1, int64((l.CapAt.AsTime().Sub(now)+time.Second-1)/time.Second)), false)...)
	}
	return out, nil
}

// relayClientKey is this host's key for the relay device tokens, made once: 32 random bytes in the state dir, never
// logged or sent. It needs no relay secret, so an open relay's tokens are still unguessable and host-specific.
func (d *Daemon) relayClientKey() ([]byte, error) {
	d.relayKeyMu.Lock()
	defer d.relayKeyMu.Unlock()
	path := d.paths.RelayClientKey()
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) != 32 {
			return nil, fmt.Errorf("%s is %d bytes, not 32", path, len(key))
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := fsutil.WriteAtomic(path, key, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

// relayDeviceToken is the client token device devID presents to relayURL for this host. The relay address is mixed
// into the derivation, so one relay's operator cannot use what it holds to pass the token gate of another relay.
// A host moved to a different open relay therefore needs its devices paired again (docs/self-hosting.md).
func (d *Daemon) relayDeviceToken(key []byte, relayURL, devID string) string {
	scope, ok := normalizeRelayURL(relayURL)
	if !ok {
		scope = strings.ToLower(strings.TrimRight(strings.TrimSpace(relayURL), "/"))
	}
	return relay.DeviceToken(hex.EncodeToString(key)+"@"+scope, d.daemonID, devID)
}

// redeemKey is this host's key for the redeem ids it sends (remote.RedeemID), made once: 32 random bytes in the
// state dir, never logged or sent. A key that can't be read or made leaves the redeem without an id, as before.
func (d *Daemon) redeemKey() ([]byte, error) {
	d.redeemKeyMu.Lock()
	defer d.redeemKeyMu.Unlock()
	path := d.paths.RedeemKey()
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) != 32 {
			return nil, fmt.Errorf("%s is %d bytes, not 32", path, len(key))
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := fsutil.WriteAtomic(path, key, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}
