package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/relay"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// browserPairingTTL is how long a browser's sign-in code works: the pairing it seals and the relay's drop of it.
const browserPairingTTL = 5 * time.Minute

// maxBrowserNameRunes bounds the name a caller gives the browser (it goes into the device list and the notices).
const maxBrowserNameRunes = 64

// PairBrowser signs a browser in through the relay with a code (docs/relay.md, "Pairing drops"). The host mints an
// ordinary one-time pairing (its link names this host's relay, its certificate's fingerprint and the new device's
// relay token), seals the link with a key derived from the code and leaves it on the relay, which can't open it. The
// browser reads the drop, opens it with the code and redeems the pairing through the relay over TLS pinned to the
// fingerprint, so the relay can neither read the link nor stand in for this host. The sealed drop is 80-bit: enough
// because the relay (which holds the drop) must find the code within the pairing's 5 minutes, after which its token
// is spent or expired (docs/relay.md, "Why 80 bits are enough").
//
// The host's own device or a paired device may call it (the registry admits ACTOR_CLASS_DEVICE only): a phone already
// holds a device token that can do everything the browser will, so it may sign one in, never above itself.
func (d *Daemon) PairBrowser(ctx context.Context, req *connect.Request[v1.PairBrowserRequest]) (*connect.Response[v1.PairBrowserResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return nil, denied("only the host's own device or a paired device may sign a browser in")
	}
	relayURL := strings.TrimSpace(d.cfg.Relay.URL)
	if relayURL == "" || d.relay == nil {
		return nil, failedPrecondition("signing a browser in needs a relay: start meshd with --relay-url (the browser reaches this host only through it)")
	}
	// The browser's relay token comes from the host's own key, so it works on a relay that has no shared secret.
	relayHostKey, err := d.relayClientKey()
	if err != nil {
		return nil, failedPrecondition("couldn't read this host's relay client key: %v", err)
	}
	if !d.relay.Online() {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("this host is not connected to its relay right now: retry once it is"))
	}
	code := pairing.NewCode()
	if req.Msg.Code != "" {
		c, codeRelay, err := pairing.ParseBrowserURI(req.Msg.Code)
		if err != nil {
			return nil, invalid("%v", err)
		}
		if codeRelay != "" && !sameRelayURL(codeRelay, relayURL) {
			msg := fmt.Sprintf("this browser waits on the relay %s, but this host uses its own relay %s: open the link or scan the QR code the Sign in a browser screen shows (they carry the relay), which works only if that relay has a public HTTPS certificate; otherwise move this host to the hosted relay with `mesh set --key relay.url --value ''`, `mesh set --key relay.tcp --value ''` and `mesh set --key relay.hosted --value true` (a --relay-url flag or $AGENT_MESH_RELAY_URL/$AGENT_MESH_RELAY_TCP in a systemd drop-in wins over settings)", codeRelay, relayURL)
			return nil, failedPrecondition("%s", msg)
		}
		code = c
	}
	class := v1.ActorClass_ACTOR_CLASS_DEVICE
	if req.Msg.ReadOnly {
		class = v1.ActorClass_ACTOR_CLASS_READ_ONLY_DEVICE
	}
	name := strings.TrimSpace(req.Msg.Name)
	if utf8.RuneCountInString(name) > maxBrowserNameRunes {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("the browser's name is over %d characters", maxBrowserNameRunes))
	}
	if name == "" {
		name = "browser"
	}
	// The device list says who let it in.
	if by := strings.TrimSpace(actor.Name); by != "" && actor.Id != localDeviceID {
		name += " (signed in by " + by + ")"
	}

	out := &v1.PairBrowserResponse{}
	var dropID, tokHash string
	var sealed []byte
	// The code opens the drop, so the stored response (a retry's replay) never holds it.
	redact := func(m proto.Message) proto.Message {
		c := proto.Clone(m).(*v1.PairBrowserResponse)
		c.Code, c.Url = "", ""
		return c
	}
	replayed, err := d.writeRedacted(ctx, req.Msg.Meta, agentmeshv1connect.MeshServicePairBrowserProcedure, out, func(tx *store.Tx) error {
		now := tx.Now()
		exp := now.Add(browserPairingTTL)
		tok := ids.Secret(pairingTokenPrefix)
		pid := ids.New("p", 10)
		devID := ids.New("dev", 10)
		uri, err := pairing.EncodeURI(pairing.Payload{
			HostID:           d.daemonID,
			HostName:         d.hostName,
			CertFingerprint:  d.certFP,
			Token:            tok,
			RelayURL:         relayURL,
			RelayTCP:         d.cfg.Relay.TCP,
			RelayClientToken: d.relayDeviceToken(relayHostKey, relayURL, devID),
			DeviceName:       name,
		})
		if err != nil {
			return err
		}
		if dropID, sealed, err = pairing.Seal(code, uri); err != nil {
			return err
		}
		tokHash = auth.Hash(tok)
		if err := tx.PutPairing(store.PairingRecord{
			Hash:      tokHash,
			ID:        pid,
			Name:      name,
			Class:     class,
			CreatedAt: now,
			ExpiresAt: exp,
			DeviceID:  devID,
			// No MutationID: the stored response (redact) holds no secret, and the redeem's scrub reads the one it
			// names as a CreatePairingResponse.
			CreatedBy: tx.Actor,
		}); err != nil {
			return err
		}
		out.Code = pairing.FormatCode(code)
		out.RelayUrl = relayURL
		out.HostId = d.daemonID
		out.HostName = d.hostName
		out.ExpiresAt = tsOf(exp)
		page := ""
		if pub, _ := d.Setting(tx.Reader, "web.public_url"); pub != nil {
			page, _ = pub.(string)
		}
		// With no page of the user's own, the hosted relay's page signs the browser in: the same no-setup default.
		if page == "" && strings.TrimRight(relayURL, "/") == relay.HostedRelayURL {
			page = relay.HostedWebURL
		}
		if page != "" {
			out.Url = pairing.WebSignInURL(page, code, relayURL)
		}
		return nil
	}, redact)
	if err != nil {
		return nil, err
	}
	if replayed {
		// The first try sent its code to the relay, or failed and cancelled its pairing: either way this request's code
		// is not to be used again (the stored response holds no code to give back).
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("this sign-in request already ran (its code went to the relay, or the relay didn't take it and it was cancelled): make a new code"))
	}
	// Drop sends the relay the client tokens first, the new device's among them, on the same connection: the relay
	// accepts the browser's token before the browser can have read the drop.
	d.relayTokensChanged()
	if err := d.relay.Drop(ctx, dropID, sealed, browserPairingTTL); err != nil {
		// No browser can read the link, so nothing may redeem it: cancel the pairing and take its device's token
		// off the relay rather than leave both live for five minutes.
		if cerr := d.store.Write(context.WithoutCancel(ctx), actor, "", func(tx *store.Tx) error { return tx.CancelPairing(tokHash) }); cerr != nil {
			d.log.Warn("cancelling a browser sign-in the relay didn't take", "err", cerr)
		}
		d.relayTokensChanged()
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	d.log.Info("browser sign-in code sent to the relay", "by", actor.Id, "expires", out.ExpiresAt.AsTime())
	return connect.NewResponse(out), nil
}
