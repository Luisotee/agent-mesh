package opencode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
)

// OpenCode 2 has no `opencode models --verbose`: `opencode models` prints the ids only, and the prices, variants,
// limits and release dates are on the server's `GET /api/model`, which fills in a few seconds after the server starts
// (the catalog is fetched at start: an empty list means "not yet"). The listing is made the way V1's was, as a probe
// that can never open a login, with a private server on a free loopback port and a random password that lives for one
// request and is killed when the list is read.

const (
	listingV2Timeout = 60 * time.Second
	listingV2Poll    = 500 * time.Millisecond
	listingV2Settle  = 3 * time.Second // the same model ids for this long before the listing is kept
)

type v2Model struct {
	ID           string `json:"id"`
	ModelID      string `json:"modelID"`
	ProviderID   string `json:"providerID"`
	Family       string `json:"family"`
	Status       string `json:"status"`
	Enabled      *bool  `json:"enabled"`
	Capabilities struct {
		Tools *bool    `json:"tools"`
		Input []string `json:"input"`
	} `json:"capabilities"`
	Variants []struct {
		ID string `json:"id"`
	} `json:"variants"`
	Time struct {
		Released int64 `json:"released"`
	} `json:"time"`
	Cost []struct {
		Input  *float64   `json:"input"`
		Output *float64   `json:"output"`
		Cache  ModelCache `json:"cache"`
	} `json:"cost"`
	Limit ModelLimits `json:"limit"`
}

// ParseModelsV2 reads the body of `GET /api/model` into the listing the adapter keeps for both lines: keyed
// `provider/model`, a model's first cost entry as its price (an empty cost list leaves the price unknown), its variant
// ids as `Variants`, its release time as a date (what the newest-first order of the free models goes by). A model the
// server says is not enabled is left out.
func ParseModelsV2(body []byte) (map[string]ModelInfo, error) {
	var doc struct {
		Data []v2Model `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	out := make(map[string]ModelInfo, len(doc.Data))
	for _, m := range doc.Data {
		if m.ProviderID == "" || m.ModelID == "" || (m.Enabled != nil && !*m.Enabled) {
			continue
		}
		info := ModelInfo{ID: m.ModelID, ProviderID: m.ProviderID, Status: m.Status, Family: m.Family, Limit: m.Limit}
		if m.Time.Released > 0 {
			info.ReleaseDate = time.UnixMilli(m.Time.Released).UTC().Format("2006-01-02")
		}
		if len(m.Cost) > 0 {
			info.Cost = ModelCost{Input: m.Cost[0].Input, Output: m.Cost[0].Output, Cache: m.Cost[0].Cache}
		}
		if m.Capabilities.Tools != nil {
			tools := *m.Capabilities.Tools
			info.Capabilities.ToolCall = &tools
		}
		if m.Capabilities.Input != nil {
			img := slices.Contains(m.Capabilities.Input, "image")
			info.Capabilities.Input = &ModelInputCaps{Image: &img}
		}
		if len(m.Variants) > 0 {
			info.Variants = make(map[string]any, len(m.Variants))
			for _, v := range m.Variants {
				info.Variants[v.ID] = map[string]any{}
			}
		}
		out[m.ProviderID+"/"+m.ModelID] = info
	}
	return out, nil
}

// freeLoopbackPort asks the kernel for a free TCP port on 127.0.0.1 (closed again at once: the server is started on
// it straight away).
func freeLoopbackPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func randomPassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// listModelsV2 runs `opencode serve` on a private port as a probe and reads `GET /api/model` once the catalog is in.
// The port is asked for and closed before the server is started on it, so a local process can take it in between and
// be handed the password with the first request: each attempt waits for a listener on the port, checks that its
// holder is the probe's own process (waitPortOwned), and takes another port and password when it isn't. The bool is
// whether the model ids settled; a body kept only at the timeout is returned but must not be cached.
func (a *Adapter) listModelsV2(ctx context.Context, bin string, env map[string]string) (map[string]ModelInfo, bool, error) {
	// The location the catalog is read for: a folder that exists (the user's home, else the root), never a repo.
	cwd := env["HOME"]
	if cwd == "" {
		cwd = a.userHome()
	}
	if st, serr := os.Stat(cwd); serr != nil || !st.IsDir() {
		cwd = "/"
	}
	var last error
	for attempt := 0; attempt < portAttempts; attempt++ {
		port, err := freeLoopbackPort()
		if err != nil {
			return nil, false, err
		}
		password, err := randomPassword()
		if err != nil {
			return nil, false, err
		}
		pe := map[string]string{}
		for k, v := range env {
			pe[k] = v
		}
		pe["OPENCODE_PASSWORD"] = password
		pe["OPENCODE_DISABLE_AUTOUPDATE"] = "1"
		base := "http://127.0.0.1:" + strconv.Itoa(port)
		var body []byte
		settled := false
		use := func(ctx context.Context, pid int) error {
			if err := waitPortOwned(ctx, port, pid); err != nil {
				return err
			}
			client := &http.Client{Timeout: 5 * time.Second}
			deadline := time.NewTimer(listingV2Timeout - 5*time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(listingV2Poll)
			defer tick.Stop()
			q := url.Values{"location[directory]": {cwd}}
			var (
				lastBody []byte
				lastSig  string
				stableAt time.Time
			)
			for {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/model?"+q.Encode(), nil)
				if err != nil {
					return err
				}
				req.SetBasicAuth("opencode", password)
				if resp, err := client.Do(req); err == nil {
					b, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
					resp.Body.Close()
					if rerr == nil && resp.StatusCode == http.StatusOK {
						// The server first answers with its generic catalog and a moment later replaces it with the
						// account's own list: keep a body only once the same set of model ids has stayed put.
						if models, perr := ParseModelsV2(b); perr == nil && len(models) > 0 {
							ids := make([]string, 0, len(models))
							for id := range models {
								ids = append(ids, id)
							}
							sort.Strings(ids)
							sig := strings.Join(ids, "\n")
							now := time.Now()
							if sig != lastSig {
								lastSig, stableAt = sig, now
							}
							lastBody = b
							if now.Sub(stableAt) >= listingV2Settle {
								body = b
								settled = true
								return nil
							}
						}
					}
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-deadline.C:
					if lastBody != nil {
						body = lastBody
						return nil
					}
					return errors.New("OpenCode 2 listed no model in time")
				case <-tick.C:
				}
			}
		}
		_, err = probe.Run(ctx, probe.Spec{Bin: bin, Args: []string{"serve", "--hostname", "127.0.0.1", "--port", strconv.Itoa(port)},
			Env: mapToEnv(pe), Dir: a.ProbeDir, Cwd: cwd, Timeout: listingV2Timeout, Use: use})
		if errors.Is(err, errPortForeign) {
			last = err
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("listing OpenCode 2 models: %w", err)
		}
		m, perr := ParseModelsV2(body)
		return m, settled, perr
	}
	return nil, false, fmt.Errorf("listing OpenCode 2 models: %w after %d tries", last, portAttempts)
}

// portAttempts is how many ports listModelsV2 tries when one is taken by another process.
const portAttempts = 5
