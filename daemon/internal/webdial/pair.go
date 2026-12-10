package webdial

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/tlsutil/pin"
)

// ReadDrop waits up to wait seconds (0: not at all) for the drop of code on the relay and opens it: the pairing link,
// or "" when none came. A drop is read once: the relay forgets it as it hands it out.
func ReadDrop(ctx context.Context, relayURL, code string, wait int) (string, error) {
	code, err := pairing.NormalizeCode(code)
	if err != nil {
		return "", err
	}
	id, err := pairing.DropID(code)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(strings.TrimSpace(relayURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !relaySchemeOK(u) || u.Host == "" {
		return "", fmt.Errorf("bad relay URL %q: want https (plain http only on this machine)", relayURL)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/pair/" + id
	u.RawQuery = "wait=" + strconv.Itoa(wait)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("can't reach the relay at %s: it is down, the address is wrong, or it doesn't let this page in (mesh-relay --web-origin): %w", u.Host, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent:
		return "", nil
	default:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		// A proxy or CDN in front of the relay answers with an error page: its markup is no use on the sign-in page.
		if text := strings.TrimSpace(string(b)); text != "" && !strings.HasPrefix(text, "<") {
			return "", fmt.Errorf("the relay answered %s: %s", resp.Status, text)
		}
		return "", fmt.Errorf("the relay answered %s", resp.Status)
	}
	sealed, err := io.ReadAll(io.LimitReader(resp.Body, pairing.MaxSealed+1))
	if err != nil {
		return "", err
	}
	return pairing.Open(code, sealed)
}

// Redeemed is what a browser keeps of a sign-in.
type Redeemed struct {
	Host
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	Class      string `json:"class"`
}

// Redeem signs in with a pairing link: it redeems the link's one-time token through the link's relay, over TLS
// pinned to the link's fingerprint, and checks that the host that answered is the one the link names.
func Redeem(ctx context.Context, link, deviceName string) (*Redeemed, error) {
	p, err := pairing.ParseURI(link)
	if err != nil {
		return nil, err
	}
	if p.ForHost {
		return nil, errors.New("this is a host link, not a sign-in for a browser")
	}
	if p.RelayURL == "" || p.RelayClientToken == "" {
		return nil, errors.New("this link names no relay: a browser reaches a host only through its relay")
	}
	h := Host{HostID: p.HostID, HostName: p.HostName, Fingerprint: p.CertFingerprint, RelayURL: p.RelayURL, RelayToken: p.RelayClientToken}
	var rid [16]byte
	_, _ = rand.Read(rid[:])
	body, err := json.Marshal(map[string]string{"token": p.Token, "deviceName": deviceName, "redeemId": hex.EncodeToString(rid[:])})
	if err != nil {
		return nil, err
	}
	var out struct {
		DeviceID        string `json:"deviceId"`
		DeviceName      string `json:"deviceName"`
		Class           string `json:"class"`
		DeviceToken     string `json:"deviceToken"`
		HostID          string `json:"hostId"`
		HostName        string `json:"hostName"`
		CertFingerprint string `json:"certFingerprint"`
		Message         string `json:"message"`
	}
	// A reply lost on the way is retried with the same redeem id, which the host answers again (twice more at most).
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, BaseURL+"/agentmesh.v1.PairingService/RedeemPairing", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := Client(h).Do(req)
		if err != nil {
			if errors.Is(err, ErrRefused) || attempt == 2 || ctx.Err() != nil {
				return nil, err
			}
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, fmt.Errorf("the host's answer (%s) is not JSON", resp.Status)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%w: the host refused the sign-in: %s", ErrRefused, out.Message)
		}
		break
	}
	if out.HostID != p.HostID {
		return nil, fmt.Errorf("%w: the host that answered is %q, not the link's %q", ErrRefused, out.HostID, p.HostID)
	}
	if got, err := pin.ParseFingerprint(out.CertFingerprint); err != nil || pin.FormatFingerprintBytes(got) != p.CertFingerprint {
		return nil, fmt.Errorf("%w: the host's certificate is not the link's", ErrRefused)
	}
	if out.DeviceToken == "" {
		return nil, errors.New("the host gave no device token")
	}
	h.DeviceToken = out.DeviceToken
	if out.HostName != "" {
		h.HostName = out.HostName
	}
	return &Redeemed{Host: h, DeviceID: out.DeviceID, DeviceName: out.DeviceName, Class: out.Class}, nil
}
