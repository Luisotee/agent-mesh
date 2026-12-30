// Package remote is the client one daemon uses to talk to a paired host: the route a host link carried, and the
// token this daemon holds for the other side. A route is tried over the direct address first and then through the
// relay, so a host that is reachable on the tailnet costs no relay hop.
package remote

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/relay"
)

// Route is how to reach a paired host and which certificate to pin.
type Route struct {
	HostID           string
	DirectURL        string
	RelayURL         string
	RelayTCP         string
	RelayClientToken string
	CertFingerprint  string
	// OnHello, when set, is called with the host's answer to each successful `Hello` a Dial made, over any route.
	// The daemon uses it to follow a host's moved relay (hosts.go, learnHostRelay); it must not block.
	OnHello func(*v1.HelloResponse)
	// ahead is how far the host's clock is ahead of ours, by the Hello of the Dial that made this route.
	ahead time.Duration
}

// FromPayload is the route a redeemed host link describes.
func FromPayload(p pairing.Payload) Route {
	return Route{
		HostID:           p.HostID,
		DirectURL:        p.DirectURL,
		RelayURL:         p.RelayURL,
		RelayTCP:         p.RelayTCP,
		RelayClientToken: p.RelayClientToken,
		CertFingerprint:  p.CertFingerprint,
	}
}

// Client talks to one paired host with one token.
type Client struct {
	Route
	Token   string
	Direct  bool
	HTTP    *http.Client
	Mesh    agentmeshv1connect.MeshServiceClient
	Pairing agentmeshv1connect.PairingServiceClient
	Hello   *v1.HelloResponse
}

// New builds a client over one route: direct when `direct` is set and the route has a direct address, else the
// relay's TCP endpoint.
func New(r Route, token string, direct bool) (*Client, error) {
	var hc *http.Client
	var base string
	if direct {
		if r.DirectURL == "" {
			return nil, errors.New("host link has no direct address")
		}
		if u, err := url.Parse(r.DirectURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return nil, errors.New("host link's direct address must be an https:// URL")
		}
		var err error
		hc, err = relay.NewDirectHTTPClient(r.CertFingerprint, true)
		if err != nil {
			return nil, err
		}
		base = strings.TrimSuffix(r.DirectURL, "/")
	} else {
		if r.RelayTCP == "" || r.RelayClientToken == "" {
			return nil, errors.New("host link has no relay route")
		}
		var err error
		hc, err = relay.NewTCPHTTPClient(r.RelayTCP, r.HostID, r.RelayClientToken, r.CertFingerprint, true)
		if err != nil {
			return nil, err
		}
		base = relay.BaseURL
	}
	c := &Client{Route: r, Token: token, Direct: direct, HTTP: hc}
	c.Mesh = agentmeshv1connect.NewMeshServiceClient(hc, base, connect.WithInterceptors(bearer(token), connect.UnaryInterceptorFunc(c.hostTime)))
	c.Pairing = agentmeshv1connect.NewPairingServiceClient(hc, base, connect.WithInterceptors(bearer(token)))
	return c, nil
}

// hostTime puts a forwarded write's expiry, which is in our time, in the host's: the host checks it by its own clock.
func (c *Client) hostTime(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		m, ok := req.Any().(interface{ GetMeta() *v1.RequestMeta })
		if !ok || c.ahead == 0 || m.GetMeta().GetExpiresAt() == nil {
			return next(ctx, req)
		}
		ours := m.GetMeta()
		theirs := proto.CloneOf(ours)
		theirs.ExpiresAt = timestamppb.New(ours.ExpiresAt.AsTime().Add(c.ahead))
		msg := req.Any().(proto.Message).ProtoReflect()
		field := msg.Descriptor().Fields().ByName("meta")
		msg.Set(field, protoreflect.ValueOfMessage(theirs.ProtoReflect()))
		// The caller may send the message again, or write here with its meta.
		defer msg.Set(field, protoreflect.ValueOfMessage(ours.ProtoReflect()))
		return next(ctx, req)
	}
}

// Dial connects to the host, preferring the direct address and falling back to the relay, and checks the token
// with a Hello so a dead route fails here rather than on the first real call.
func Dial(ctx context.Context, r Route, token string) (*Client, error) {
	var firstErr error
	try := func(direct bool) (*Client, error) {
		c, err := New(r, token, direct)
		if err != nil {
			return nil, err
		}
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		hello, err := c.Mesh.Hello(hctx, connect.NewRequest(&v1.HelloRequest{Client: "mesh", ProtocolVersion: 0}))
		if err != nil {
			c.HTTP.CloseIdleConnections()
			return nil, err
		}
		c.Hello = hello.Msg
		if at := hello.Msg.GetServerTime(); at != nil {
			c.ahead = time.Until(at.AsTime())
		}
		if r.OnHello != nil {
			r.OnHello(hello.Msg)
		}
		return c, nil
	}
	if r.DirectURL != "" {
		c, err := try(true)
		if err == nil {
			return c, nil
		}
		firstErr = err
		// A refusal over a working route (bad token, wrong host) is the answer: the relay would say the same, so
		// fall back only when the direct route itself failed.
		if !routeFailure(ctx, err) {
			return nil, err
		}
	}
	if r.RelayTCP != "" && r.RelayClientToken != "" {
		c, err := try(false)
		if err == nil {
			return c, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = errors.New("host link has no route")
	}
	return nil, firstErr
}

// transportFailure reports whether err is a route that failed rather than a host that answered and refused.
func transportFailure(err error) bool {
	var ce *connect.Error
	return errors.As(err, &ce) && (ce.Code() == connect.CodeUnavailable || ce.Code() == connect.CodeDeadlineExceeded)
}

// routeFailure reports whether a failed direct attempt should be retried over the relay: the route itself failed,
// and the caller's own context is still alive (its deadline is the answer, not the route's).
func routeFailure(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	return transportFailure(err)
}

// unavailable reports a route that refused or could not be reached. A deadline after the request went out is not
// one: the other daemon may have applied it, so a retry over the relay would fail on its already-used token.
func unavailable(err error) bool {
	var ce *connect.Error
	return errors.As(err, &ce) && ce.Code() == connect.CodeUnavailable
}

// noAnswer reports a call that got no answer from the host: refused, unreachable, or cut before its reply.
func noAnswer(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return true
	}
	switch ce.Code() {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeUnknown, connect.CodeCanceled:
		return true
	}
	return false
}

// Redeem exchanges a pairing link's one-time token for the other host's device token, over the route the link
// carried (no token is needed for it). redeemID is this host's secret for this link (RedeemID): with it, a call
// whose reply was lost is retried over the relay, and the host answers the retry with a fresh token for the same
// device. Without it (none given), only a route that refused outright is tried again. selfID and selfName are this
// daemon's own, sent for a host link so the minter can bind later calls to the pairing (empty for a device link).
func Redeem(ctx context.Context, r Route, pairingToken, redeemID, selfID, selfName string) (*Agent, error) {
	req := &v1.RedeemPairingRequest{Token: pairingToken, RedeemId: redeemID, DaemonId: selfID, HostName: selfName}
	c, err := New(r, "", true)
	if err == nil {
		defer func() { c.HTTP.CloseIdleConnections() }()
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		resp, rerr := c.Pairing.RedeemPairing(hctx, connect.NewRequest(req))
		cancel()
		if rerr == nil {
			return &Agent{Client: c, DeviceToken: resp.Msg.DeviceToken, HostID: resp.Msg.HostId, HostName: resp.Msg.HostName,
				CertFingerprint: resp.Msg.CertFingerprint, Class: resp.Msg.Class}, nil
		}
		if !unavailable(rerr) && (redeemID == "" || !noAnswer(ctx, rerr)) {
			// Not retried: without a redeem id the request may have reached the host even with no reply, and a
			// second redeem would burn the one-time token on a HOST token this client never received.
			return nil, rerr
		}
		err = rerr
	}
	if r.RelayTCP == "" || r.RelayClientToken == "" {
		return nil, err
	}
	rc, rerr := New(r, "", false)
	if rerr != nil {
		return nil, rerr
	}
	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	resp, rerr := rc.Pairing.RedeemPairing(hctx, connect.NewRequest(req))
	cancel()
	rc.HTTP.CloseIdleConnections()
	if rerr != nil {
		// The host answered the relay's try with a refusal: the direct try's error says more (an Unknown there can be
		// the host's own refusal, not a lost reply), unless that try never got an answer at all.
		var first *connect.Error
		if err != nil && !noAnswer(ctx, rerr) && errors.As(err, &first) && first.Code() == connect.CodeUnknown {
			return nil, err
		}
		return nil, rerr
	}
	return &Agent{Client: rc, DeviceToken: resp.Msg.DeviceToken, HostID: resp.Msg.HostId, HostName: resp.Msg.HostName,
		CertFingerprint: resp.Msg.CertFingerprint, Class: resp.Msg.Class}, nil
}

// RedeemID is the redeem id a client sends with a pairing link: hex(HMAC-SHA256(key, "agentmesh-redeem-v1\0" +
// token)). The key is the client's own secret, so the id is the same on every retry of one link from that client and
// nobody else, holding the link alone, can make it. The desktop and Android apps compute it the same way.
func RedeemID(key []byte, pairingToken string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("agentmesh-redeem-v1\x00" + pairingToken))
	return hex.EncodeToString(m.Sum(nil))
}

// Agent is what a redeemed host link gives us: the other daemon's identity and the device token to act as it.
type Agent struct {
	Client          *Client
	DeviceToken     string
	HostID          string
	HostName        string
	CertFingerprint string
	Class           v1.ActorClass
}

func bearer(token string) connect.Interceptor { return bearerToken(token) }

// bearerToken sends the token with every call, a stream's too (a streamed call without it is refused as unauthenticated).
type bearerToken string

func (t bearerToken) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if t != "" {
			req.Header().Set("Authorization", "Bearer "+string(t))
		}
		return next(ctx, req)
	}
}

func (t bearerToken) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		conn := next(ctx, spec)
		if t != "" {
			conn.RequestHeader().Set("Authorization", "Bearer "+string(t))
		}
		return conn
	}
}

func (t bearerToken) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

// Hello dials the host and returns what it says about itself. It is the cheapest way to check a route and a token;
// it does not compare protocol versions (the request carries ProtocolVersion 0 and the reply is not checked).
func Hello(ctx context.Context, r Route, token string) (*v1.HelloResponse, error) {
	c, err := Dial(ctx, r, token)
	if err != nil {
		return nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	return c.Hello, nil
}
